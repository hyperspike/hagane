package main

// hagane enterprise create makes an enterprise, as the schema owner: the
// first step of a new install, before its identity providers (idp add
// --enterprise) and owners (enterprise-owner). Only the demo's fixture made
// one before. Running it again for an enterprise that exists changes
// nothing and says so, so an installer (forge-operator's Job) can repeat it.
//
//	hagane enterprise create <slug> [--name <name>]

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const enterpriseUsage = "usage: hagane enterprise create <slug> [--name <name>]"

// enterpriseSlug is a slug: lowercase letters, digits and inner hyphens.
var enterpriseSlug = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

func enterpriseCmd(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 2 || args[0] != "create" || strings.HasPrefix(args[1], "-") {
		return errors.New(enterpriseUsage)
	}
	slug := args[1]
	fs := flag.NewFlagSet("enterprise create", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("name", "", "its name, shown to people (default: the slug)")
	if err := fs.Parse(args[2:]); err != nil || fs.NArg() != 0 {
		return errors.New(enterpriseUsage)
	}
	if !enterpriseSlug.MatchString(slug) {
		return errors.New("the slug must be lowercase letters, digits and inner hyphens, at most 40")
	}
	if *name == "" {
		*name = slug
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
	made, id, err := createEnterprise(ctx, pool, slug, *name)
	if err != nil {
		return err
	}
	if made {
		_, _ = fmt.Fprintf(out, "Created the enterprise %s (%s).\n", slug, id)
	} else {
		_, _ = fmt.Fprintf(out, "The enterprise %s exists (%s); nothing changed.\n", slug, id)
	}
	return nil
}

// createEnterprise makes slug's enterprise unless it exists, and says
// whether it did, with its id.
func createEnterprise(ctx context.Context, pool *pgxpool.Pool, slug, name string) (made bool, id string, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO enterprises (id, slug, name) VALUES (gen_random_uuid(), $1, $2)
			ON CONFLICT (lower(slug)) DO NOTHING RETURNING id::text`, slug, name).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return tx.QueryRow(ctx, `SELECT id::text FROM enterprises WHERE lower(slug) = lower($1)`, slug).Scan(&id)
		}
		if err != nil {
			return err
		}
		made = true
		_, err = tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, event, operation, actor_login, actor_kind, resource, detail)
			VALUES ($1::uuid, 'enterprise.created', 'enterprise.created', 'hagane enterprise create', 'cli', 'enterprise:' || $1::text,
				jsonb_build_object('slug', $2::text, 'name', $3::text))`, id, slug, name)
		return err
	})
	return made, id, err
}
