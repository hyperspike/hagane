package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/login/samlmeta"
	"github.com/hyperspike/hagane/internal/secrets"
)

var tenantID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// idpAdd is hagane idp add: an enterprise's OIDC identity provider, as the
// schema owner. --entra-tenant fills in what Entra needs (its tenant's own
// issuer, and oid as the subject) so it can't be set up open to other
// tenants; the store refuses that combination anyway.
func idpAdd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("idp add", flag.ContinueOnError)
	enterprise := fs.String("enterprise", "", "the enterprise's slug (required)")
	iss := fs.String("issuer", "", "the IdP's issuer URL (not with --entra-tenant)")
	entra := fs.String("entra-tenant", "", "an Entra ID tenant id: the issuer and subject claim follow")
	clientID := fs.String("client-id", "", "Hagane's client id at the IdP (required)")
	secretFile := fs.String("client-secret-file", "", "a file holding the client secret (kept out of shell history)")
	claim := fs.String("subject-claim", "sub", "the ID-token claim that is the person's subject (not with --entra-tenant)")
	autoProvision := fs.Bool("auto-provision", false, "create a user on an unknown subject's first sign-in")
	name := fs.String("name", "", `what the sign-in button says, such as "Acme SSO" (default: the slug)`)
	samlFile := fs.String("saml-metadata-file", "", "a SAML IdP's metadata XML: a SAML provider, whose issuer is its entity ID (not with --issuer, --entra-tenant, --client-id or --client-secret-file)")
	usage := errors.New("usage: hagane idp add <slug> --enterprise <slug> ((--entra-tenant <id> | --issuer <url> [--subject-claim <claim>]) --client-id <id> [--client-secret-file <file>] | --saml-metadata-file <file> [--subject-claim nameid|<attribute>]) [--name <name>] [--auto-provision]")
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage
	}
	slug := args[0]
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || *enterprise == "" || (*clientID == "" && *samlFile == "") {
		return usage
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	kind, tenant, metadata := "oidc", "", ""
	switch {
	case *samlFile != "" && (set["issuer"] || set["entra-tenant"] || set["client-id"] || set["client-secret-file"]):
		return errors.New("--saml-metadata-file sets the issuer (its entity ID), and a SAML provider has no client: leave out --issuer, --entra-tenant, --client-id and --client-secret-file")
	case *samlFile != "":
		b, err := os.ReadFile(*samlFile)
		if err != nil {
			return err
		}
		m, err := samlmeta.Parse(b)
		if err != nil {
			return err
		}
		kind, metadata, *iss = "saml", string(b), m.EntityID
		if !set["subject-claim"] {
			*claim = "nameid"
		}
	case *entra != "" && (set["issuer"] || set["subject-claim"]):
		return errors.New("--entra-tenant sets the issuer and subject claim; leave out --issuer and --subject-claim")
	case *entra != "":
		tenant = strings.ToLower(*entra)
		if !tenantID.MatchString(tenant) {
			return errors.New("--entra-tenant must be the tenant's id (a GUID), not common, organizations or a domain")
		}
		kind, *iss, *claim = "entra", "https://login.microsoftonline.com/"+tenant+"/v2.0", "oid"
	case *iss == "":
		return usage
	case strings.Contains(*iss, "login.microsoftonline.com"):
		return errors.New("for Entra ID use --entra-tenant, which pins the provider to your tenant")
	}
	secret := ""
	var seal secrets.Sealer
	if *secretFile != "" {
		b, err := os.ReadFile(*secretFile)
		if err != nil {
			return err
		}
		secret = strings.TrimSpace(string(b))
		if seal, err = secretStore(ctx); err != nil {
			return err
		}
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var id, ent string
		scopes := []string{"openid", "profile", "email"}
		if kind == "saml" {
			scopes = []string{}
		}
		err := tx.QueryRow(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id,
				auto_provision, subject_claim, kind, tenant_id, display_name, saml_metadata, scopes)
			SELECT e.id, $2, $3, $4, $5, $6, $7, nullif($8, ''), $9, $10, $11 FROM enterprises e WHERE lower(e.slug) = lower($1)
			RETURNING id::text, enterprise_id::text`,
			*enterprise, slug, *iss, *clientID, *autoProvision, *claim, kind, tenant, *name, metadata, scopes).Scan(&id, &ent)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no enterprise %q", *enterprise)
		}
		if err != nil {
			return err
		}
		if secret != "" {
			sealed, err := seal.Seal(ctx, secret, secrets.AAD("identity_providers", "client_secret", id))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE identity_providers SET client_secret = $2 WHERE id = $1`, id, sealed); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, event, operation, actor_login, actor_kind, resource, detail)
			VALUES ($1, 'idp.created', 'idp.created', 'hagane idp add', 'cli', 'idp:' || $2,
				jsonb_build_object('slug', $3::text, 'kind', $4::text, 'issuer', $5::text, 'subject_claim', $6::text, 'name', $7::text))`,
			ent, id, slug, kind, *iss, *claim, *name); err != nil {
			return err
		}
		base := baseURL(listenAddr())
		fmt.Printf("Added %s (%s, issuer %s, subject %s).\nSign-in: %s/login/%s\n", slug, kind, *iss, *claim, base, slug)
		if kind == "saml" {
			entity, acs := samlmeta.SPPaths(slug)
			fmt.Printf("At the IdP, add Hagane as a service provider from its metadata, %s%s:\nits entity ID is that URL, and its assertion consumer service (HTTP-POST) is %s%s\n",
				base, entity, base, acs)
			return nil
		}
		fmt.Printf("Redirect URI to register at the IdP: %s/login/%s/callback\n", base, slug)
		return nil
	})
}

// idpSecret is hagane idp secret: sets a provider's client secret, sealed
// in the secret store, as the schema owner (the API's
// updateEnterpriseIdentityProvider does the same for the enterprise's
// owners).
func idpSecret(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("idp secret", flag.ContinueOnError)
	secretFile := fs.String("client-secret-file", "", "a file holding the client secret (required)")
	usage := errors.New("usage: hagane idp secret <slug> --client-secret-file <file>")
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage
	}
	slug := args[0]
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || *secretFile == "" {
		return usage
	}
	b, err := os.ReadFile(*secretFile)
	if err != nil {
		return err
	}
	secret := strings.TrimSpace(string(b))
	if secret == "" {
		return errors.New("the client secret file is empty")
	}
	seal, err := secretStore(ctx)
	if err != nil {
		return err
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var id, ent string
		err := tx.QueryRow(ctx, `SELECT id::text, enterprise_id::text FROM identity_providers WHERE slug = $1 FOR UPDATE`,
			slug).Scan(&id, &ent)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no identity provider %q", slug)
		}
		if err != nil {
			return err
		}
		sealed, err := seal.Seal(ctx, secret, secrets.AAD("identity_providers", "client_secret", id))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE identity_providers SET client_secret = $2 WHERE id = $1`, id, sealed); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, event, operation, actor_login, actor_kind, resource, detail)
			VALUES ($1, 'idp.secret.updated', 'idp.secret.updated', 'hagane idp secret', 'cli', 'idp:' || $2,
				jsonb_build_object('slug', $3::text))`, ent, id, slug); err != nil {
			return err
		}
		fmt.Printf("Set %s's client secret.\n", slug)
		return nil
	})
}

// idpSet is hagane idp set: changes a provider, as the schema owner, as the
// API's updateEnterpriseIdentityProvider does. Only the flags given change.
// Its kind, issuer and subject claim stay: the identities linked to it are
// subjects at that issuer. A provider is disabled, never deleted.
func idpSet(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("idp set", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	clientID := fs.String("client-id", "", "Hagane's client id at the IdP")
	name := fs.String("name", "", "what the sign-in button says")
	autoProvision := fs.Bool("auto-provision", false, "create a user on an unknown subject's first sign-in")
	disabled := fs.Bool("disabled", false, "refuse sign-in through it (its identities are kept)")
	usage := errors.New("usage: hagane idp set <slug> [--client-id <id>] [--name <name>] [--auto-provision=true|false] [--disabled=true|false]")
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usage
	}
	slug := args[0]
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return usage
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if len(set) == 0 {
		return usage
	}
	if set["client-id"] && *clientID == "" {
		return errors.New("--client-id can't be empty")
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	ch := idpChange{set: set, clientID: *clientID, name: *name, autoProvision: *autoProvision, disabled: *disabled}
	if err := ch.apply(ctx, pool, slug); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Changed %s.\n", slug)
	return nil
}

// idpChange is what idp set changes: the flags in set.
type idpChange struct {
	set                     map[string]bool
	clientID, name          string
	autoProvision, disabled bool
}

func (c idpChange) apply(ctx context.Context, pool *pgxpool.Pool, slug string) error {
	set := c.set
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var id, ent, kind string
		err := tx.QueryRow(ctx, `SELECT id::text, enterprise_id::text, kind FROM identity_providers WHERE slug = $1 FOR UPDATE`,
			slug).Scan(&id, &ent, &kind)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no identity provider %q", slug)
		}
		if err != nil {
			return err
		}
		if set["client-id"] && kind == "saml" {
			return errors.New("a SAML provider has no client id")
		}
		// NULL leaves a column as it is.
		opt := func(name string, v any) any {
			if set[name] {
				return v
			}
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE identity_providers SET
				client_id = coalesce($2, client_id), display_name = coalesce($3, display_name),
				auto_provision = coalesce($4, auto_provision),
				disabled_at = CASE WHEN $5::boolean IS NULL THEN disabled_at WHEN $5 THEN coalesce(disabled_at, now()) END
			WHERE id = $1`, id, opt("client-id", c.clientID), opt("name", c.name), opt("auto-provision", c.autoProvision),
			opt("disabled", c.disabled)); err != nil {
			return err
		}
		detail := map[string]any{"slug": slug}
		for k := range set {
			detail[k] = map[string]any{"client-id": c.clientID, "name": c.name, "auto-provision": c.autoProvision, "disabled": c.disabled}[k]
		}
		if _, err := tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, event, operation, actor_login, actor_kind, resource, detail)
			VALUES ($1, 'idp.updated', 'idp.updated', 'hagane idp set', 'cli', 'idp:' || $2, $3)`, ent, id, detail); err != nil {
			return err
		}
		return nil
	})
}
