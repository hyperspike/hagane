package main

import (
	"context"
	"testing"

	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// TestEnterpriseCreate: a new install's enterprise is made once, audited,
// and making it again changes nothing; idp set changes only what it's
// given, and disables rather than deletes.
func TestEnterpriseCreate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := pgtest.Shared(t).NewDB(t)
	made, id, err := createEnterprise(ctx, d.Super, "initech", "Initech")
	if err != nil || !made || id == "" {
		t.Fatalf("first: %v %q %v", made, id, err)
	}
	made, again, err := createEnterprise(ctx, d.Super, "Initech", "Other name")
	if err != nil || made || again != id {
		t.Fatalf("again: %v %q %v", made, again, err)
	}
	var name string
	var audits int
	if err := d.Super.QueryRow(ctx, `SELECT name, (SELECT count(*) FROM audit_log WHERE event = 'enterprise.created' AND enterprise_id = $1)
		FROM enterprises WHERE id = $1`, id).Scan(&name, &audits); err != nil || name != "Initech" || audits != 1 {
		t.Fatalf("%q %d %v", name, audits, err)
	}

	if _, err := d.Super.Exec(ctx, `INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id, subject_claim, kind, display_name, scopes)
		VALUES ($1, 'sso', 'https://idp.example', 'one', 'sub', 'oidc', 'SSO', '{openid}')`, id); err != nil {
		t.Fatal(err)
	}
	ch := idpChange{set: map[string]bool{"client-id": true, "disabled": true}, clientID: "two", name: "ignored", disabled: true}
	if err := ch.apply(ctx, d.Super, "sso"); err != nil {
		t.Fatal(err)
	}
	var client, display string
	var disabled bool
	if err := d.Super.QueryRow(ctx, `SELECT client_id, display_name, disabled_at IS NOT NULL FROM identity_providers WHERE slug = 'sso'`).
		Scan(&client, &display, &disabled); err != nil || client != "two" || display != "SSO" || !disabled {
		t.Fatalf("after set: %q %q %v %v", client, display, disabled, err)
	}
	if err := (idpChange{set: map[string]bool{"disabled": true}}).apply(ctx, d.Super, "sso"); err != nil {
		t.Fatal(err)
	}
	if err := d.Super.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM identity_providers WHERE slug = 'sso'`).Scan(&disabled); err != nil || disabled {
		t.Fatalf("enabled again: %v %v", disabled, err)
	}
	if err := (idpChange{set: map[string]bool{"name": true}, name: "x"}).apply(ctx, d.Super, "nope"); err == nil {
		t.Error("no such provider: no error")
	}
	if err := enterpriseCmd(ctx, []string{"create", "Bad_Slug"}, nil); err == nil {
		t.Error("a bad slug was accepted")
	}
}
