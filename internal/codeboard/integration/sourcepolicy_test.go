package integration

import (
	"context"
	"errors"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

// TestSourcePolicy: a scope's mode inherits from the nearest setting,
// else the deployment default; the organization's ceiling and the
// deployment's cap it; only maintainers of the scope itself change it, and
// every change is audited.
func TestSourcePolicy(t *testing.T) {
	tr := newTree(t)
	ctx := context.Background()
	full := sourcepolicy.Deployment{Default: sourcepolicy.Full, Max: sourcepolicy.Full}
	src := sourcepolicy.New(tr.pool, full)
	paymentsMaint := tr.member(t, "Payments maintainer", "acme/platform/payments", memory.RoleMaintainer, false)
	teamMaint := tr.member(t, "Team maintainer", "acme/platform", memory.RoleMaintainer, false)
	paymentsWriter := tr.member(t, "Payments writer", "acme/platform/payments", memory.RoleWriter, false)
	reader := tr.member(t, "Payments reader", "acme/platform/payments", memory.RoleReader, false)

	want := func(p memory.Principal, scope, mode, setAt, limitedBy string) sourcepolicy.Policy {
		t.Helper()
		pol, err := src.Effective(ctx, p, scope)
		if err != nil || pol.Mode != mode || pol.SetAt != setAt || pol.LimitedBy != limitedBy {
			t.Fatalf("%s: %+v, %v; want mode %s set at %q limited by %q", scope, pol, err, mode, setAt, limitedBy)
		}
		return pol
	}
	// New organizations follow the deployment default.
	pol := want(reader, "acme/platform/payments", "full", "", "")
	if !pol.SourceReadable {
		t.Error("a reader of the scope itself should be able to read its source")
	}
	// An ancestor is readable only as inherited: its source is not.
	if pol := want(reader, "acme/platform", "full", "", ""); pol.SourceReadable {
		t.Error("inherited reading reached an ancestor's source")
	}

	// The team sets index; payments inherits it, then opts out itself.
	if _, err := src.SetMode(ctx, teamMaint, "acme/platform", "index"); err != nil {
		t.Fatal(err)
	}
	pol = want(reader, "acme/platform/payments", "index", "acme/platform", "")
	if pol.SourceReadable {
		t.Error("source readable in index mode")
	}
	if _, err := src.SetMode(ctx, paymentsMaint, "acme/platform/payments", "off"); err != nil {
		t.Fatal(err)
	}
	want(reader, "acme/platform/payments", "off", "acme/platform/payments", "")
	if _, err := src.SetMode(ctx, paymentsMaint, "acme/platform/payments", "inherit"); err != nil {
		t.Fatal(err)
	}
	want(reader, "acme/platform/payments", "index", "acme/platform", "")

	// The organization's ceiling caps every scope below it.
	if _, err := src.SetMode(ctx, teamMaint, "acme/platform", "full"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.SetCeiling(ctx, tr.owner, "acme", "off"); err != nil {
		t.Fatal(err)
	}
	pol = want(reader, "acme/platform/payments", "off", "acme/platform", "organization")
	if pol.Setting != "full" || pol.OrgCeiling != "off" {
		t.Fatalf("ceiling: %+v", pol)
	}
	if _, err := src.SetCeiling(ctx, tr.owner, "acme", "inherit"); err != nil {
		t.Fatal(err)
	}
	want(reader, "acme/platform/payments", "full", "acme/platform", "")

	// The deployment caps everything.
	capped := sourcepolicy.New(tr.pool, sourcepolicy.Deployment{Default: sourcepolicy.Full, Max: sourcepolicy.Index})
	if pol, err := capped.Effective(ctx, reader, "acme/platform/payments"); err != nil || pol.Mode != "index" || pol.LimitedBy != "deployment" {
		t.Fatalf("deployment cap: %+v, %v", pol, err)
	}

	// Who may change what.
	var invalid *memory.ValidationError
	for name, err := range map[string]error{
		"writer sets a mode":                  func() error { _, err := src.SetMode(ctx, paymentsWriter, "acme/platform/payments", "off"); return err }(),
		"child maintainer sets a parent mode": func() error { _, err := src.SetMode(ctx, paymentsMaint, "acme/platform", "off"); return err }(),
		"team maintainer sets the ceiling":    func() error { _, err := src.SetCeiling(ctx, teamMaint, "acme", "off"); return err }(),
	} {
		if !errors.Is(err, memory.ErrForbidden) && !errors.Is(err, memory.ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := src.SetCeiling(ctx, teamMaint, "acme/platform", "off"); !errors.As(err, &invalid) {
		t.Errorf("ceiling below the root: %v", err)
	}
	if _, err := src.SetMode(ctx, paymentsMaint, "acme/platform/payments", "everything"); !errors.As(err, &invalid) {
		t.Errorf("bad mode: %v", err)
	}
	if _, err := sourcepolicy.ParseDeployment("sometimes", ""); err == nil {
		t.Error("bad deployment default accepted")
	}

	// Changes are audited with the mode before and after.
	var n int
	if err := tr.db.Admin.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE action IN ('source.mode', 'source.ceiling')
		AND details ? 'before' AND details ? 'after'`).Scan(&n); err != nil || n != 6 {
		t.Fatalf("audit events: %d, %v", n, err)
	}
}
