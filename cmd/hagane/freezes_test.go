package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

// TestFreezesCmd: the operator lists acme's freezes (bob, frozen by a
// finding; one of his tokens; bob in one org) and thaws them one by one:
// each thaw is audited as security.unfrozen, the finding that froze bob is
// resolved, and thawing what isn't frozen changes nothing.
func TestFreezesCmd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	var finding, token uuid.UUID
	if err := d.Super.QueryRow(ctx, `INSERT INTO security_findings (enterprise_id, rule_id, severity, group_key, mode, principal_id,
		first_at, last_at) VALUES ($1, 'repo-fan-out', 'high', 'principal:' || $2::text, 'enforce', $2::uuid, $3, $3) RETURNING id`,
		fixture.EnterpriseAcme, fixture.Bob, at).Scan(&finding); err != nil {
		t.Fatal(err)
	}
	if err := d.Super.QueryRow(ctx, `SELECT id FROM credentials WHERE secret_hash = $1`, fixture.Hash(fixture.TokenBob)).Scan(&token); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		q    string
		args []any
	}{
		{`UPDATE principals SET frozen_at = $2, frozen_finding = $3, frozen_reason = 'repo-fan-out' WHERE id = $1`, []any{fixture.Bob, at, finding}},
		{`UPDATE credentials SET frozen_at = $2, frozen_reason = 'odd' WHERE id = $1`, []any{token, at}},
		{`INSERT INTO org_freezes (enterprise_id, org_id, principal_id, frozen_at, frozen_by, reason) VALUES ($1, $2, $3, $4, $5, 'in acme')`,
			[]any{fixture.EnterpriseAcme, fixture.OrgAcme, fixture.Bob, at, fixture.Alice}},
	} {
		if _, err := d.Super.Exec(ctx, x.q, x.args...); err != nil {
			t.Fatalf("%s: %v", x.q, err)
		}
	}
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runFreezes(ctx, d.Super, args, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}

	var listed []store.Freeze
	for line := range strings.Lines(run("list", "acme", "--json")) {
		var f store.Freeze
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			t.Fatal(err)
		}
		listed = append(listed, f)
	}
	whats := map[string]store.Freeze{}
	for _, f := range listed {
		whats[f.What+"@"+f.Org] = f
	}
	if len(listed) != 3 || whats["principal@"].FindingID == nil || *whats["principal@"].FindingID != finding ||
		whats["token@"].CredentialID == nil || *whats["token@"].CredentialID != token || whats["principal@acme"].FrozenBy != "alice" {
		t.Fatalf("listed %+v", listed)
	}
	if out := run("list", "acme"); !strings.Contains(out, "LOGIN") || strings.Count(out, "bob") != 3 {
		t.Fatalf("the table:\n%s", out)
	}

	if out := run("thaw", "acme", "bob", "--credential", token.String()); !strings.Contains(out, "thawed") {
		t.Fatal(out)
	}
	if out := run("thaw", "acme", "bob", "--credential", token.String()); !strings.Contains(out, "not frozen") {
		t.Fatalf("twice: %s", out)
	}
	if out := run("thaw", "acme", "bob", "--note", "a mirror job"); !strings.Contains(out, "thawed") {
		t.Fatal(out)
	}
	if out := run("list", "acme"); !strings.Contains(out, "no freezes") {
		t.Fatalf("after: %s", out) // the org's freeze went with the principal's, as an owner's thaw
	}
	var state, note string
	if err := d.Super.QueryRow(ctx, `SELECT state, note FROM security_findings WHERE id = $1`, finding).Scan(&state, &note); err != nil ||
		state != "resolved" || note != "a mirror job" {
		t.Fatalf("the finding: %q %q %v", state, note, err)
	}
	var audits, withFinding int
	if err := d.Super.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE detail->>'finding_id' = $1::text) FROM audit_log
		WHERE event = 'security.unfrozen' AND operation = 'cli' AND actor_kind = 'operator'`, finding).Scan(&audits, &withFinding); err != nil ||
		audits != 2 || withFinding != 1 {
		t.Fatalf("%d audit records, %d naming the finding (%v)", audits, withFinding, err)
	}

	for _, bad := range [][]string{{"thaw", "acme"}, {"thaw", "acme", "nobody"}, {"thaw", "nope", "bob"}, {"list", "nope"},
		{"thaw", "acme", "bob", "--credential", "x"}, {"thaw", "acme", "bob", "--org", "nope"}, {"frobnicate"}} {
		if err := runFreezes(ctx, d.Super, bad, &bytes.Buffer{}); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
}
