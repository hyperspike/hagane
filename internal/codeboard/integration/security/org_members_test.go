package security

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

// Organization membership (migration 00048, docs/decisions/portal-admin.md
// "Organizations and people").

// refusedAsApp runs sql as p in a transaction that is rolled back and
// fails the test unless the statement errors or, for an UPDATE, DELETE or
// SELECT, touches no row.
func (w *world) refusedAsApp(name string, p memory.Principal, sql string, args ...any) {
	w.t.Helper()
	err := w.asApp(p, func(tx pgx.Tx) error {
		tag, err := tx.Exec(context.Background(), sql, args...)
		if err == nil && tag.RowsAffected() == 0 && !strings.HasPrefix(strings.TrimSpace(sql), "INSERT") {
			return errors.New("no rows")
		}
		return err
	})
	if err == nil {
		w.t.Errorf("%s: succeeded", name)
	}
}

// TestGrantsRequireOrgMembership: a principal with no membership in an
// organization cannot be granted a role there, through the service or by a
// direct insert as the app role, and a pending member's grants give no
// access until the membership is claimed.
func TestGrantsRequireOrgMembership(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	stranger := w.principal("Stranger", "human")
	if err := w.svc.GrantMember(ctx, w.owner, "acme/platform", stranger.ID, memory.RoleReader, false); !errors.Is(err, memory.ErrNotOrgMember) {
		t.Fatalf("grant to a non-member: %v", err)
	}
	w.refusedAsApp("insert a grant for a non-member", w.owner,
		`INSERT INTO scope_members (org_id, scope_id, principal_id, role, cascade, granted_by)
		 VALUES ($1, $2, $3, 'reader', false, $4)`,
		w.scopes["acme"].OrgID, w.scopes["acme/platform"].ID, stranger.ID, w.owner.ID)
	// A member of globex is not a member of acme.
	if err := w.svc.GrantMember(ctx, w.owner, "acme/platform", w.globexOwner.ID, memory.RoleReader, false); !errors.Is(err, memory.ErrNotOrgMember) {
		t.Fatalf("grant to another organization's member: %v", err)
	}

	// Pending: pre-created, grants held but inactive.
	if _, err := w.db.Admin.Exec(ctx, `INSERT INTO org_members (org_id, principal_id, status, source) VALUES ($1, $2, 'pending', 'manual')`,
		w.scopes["acme"].OrgID, stranger.ID); err != nil {
		t.Fatal(err)
	}
	w.grant("acme/platform", stranger, memory.RoleReader, false)
	if _, err := w.svc.VisibleScopes(ctx, stranger, "acme/platform"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("a pending member has access: %v", err)
	}
	// Only a claim activates a pending member, not an administrator.
	w.refusedAsApp("owner activates a pending member", w.owner,
		"UPDATE org_members SET status = 'active' WHERE org_id = $1 AND principal_id = $2", w.scopes["acme"].OrgID, stranger.ID)
}

// TestSuspensionIsPerOrganization: suspending a member removes their access
// in that organization on the next transaction and keeps it elsewhere;
// lifting the suspension restores the same grants.
func TestSuspensionIsPerOrganization(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	dana := w.member("Dana", "acme/platform/payments", memory.RoleWriter, false)
	w.grant("globex/vault", dana, memory.RoleReader, false)
	acme := w.scopes["acme"].OrgID

	setStatus := func(status string) {
		t.Helper()
		if err := w.asAppCommit(w.owner, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, "UPDATE org_members SET status = $3, updated_at = now() WHERE org_id = $1 AND principal_id = $2",
				acme, dana.ID, status)
			if err == nil && tag.RowsAffected() != 1 {
				err = errors.New("no row updated")
			}
			return err
		}); err != nil {
			t.Fatalf("owner sets %s: %v", status, err)
		}
	}
	setStatus("suspended")
	if _, err := w.svc.Get(ctx, dana, w.mem["acme/platform/payments"].ID, ""); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("a suspended member still reads the organization: %v", err)
	}
	if _, err := w.svc.Get(ctx, w.in("globex", dana), w.mem["globex/vault"].ID, ""); err != nil {
		t.Fatalf("suspension in acme removed access in globex: %v", err)
	}
	setStatus("active")
	if _, err := w.svc.Get(ctx, dana, w.mem["acme/platform/payments"].ID, ""); err != nil {
		t.Fatalf("lifting the suspension did not restore the grant: %v", err)
	}
	if _, err := w.svc.Create(ctx, dana, memory.CreateInput{Scope: "acme/platform/payments", Kind: "fact", Title: "t", Content: "c"}); err != nil {
		t.Fatalf("the restored grant lost its role: %v", err)
	}
}

// TestOrgMembersAreTenantData: members read only their own organization's
// list; only a cascading maintainer of the root writes it; nobody but the
// operator changes the owner's row.
func TestOrgMembersAreTenantData(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	acme := w.scopes["acme"].OrgID
	count := func(p memory.Principal, org uuid.UUID) int {
		t.Helper()
		var n int
		if err := w.asApp(p, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, "SELECT count(*) FROM org_members WHERE org_id = $1", org).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(w.globexOwner, acme); n != 0 {
		t.Errorf("a globex member read %d acme memberships", n)
	}
	if n := count(w.paymentsReader, acme); n < 10 {
		t.Errorf("an acme member read only %d acme memberships", n)
	}
	if n := count(w.nobody, acme); n != 0 {
		t.Errorf("a non-member read %d acme memberships", n)
	}

	for _, p := range []memory.Principal{w.teamMaintainer, w.paymentsMaint, w.dataCascade, w.globexOwner} {
		w.refusedAsApp(p.DisplayName+" adds a member", p,
			"INSERT INTO org_members (org_id, principal_id, status, source, added_by) VALUES ($1, $2, 'active', 'manual', $3)",
			acme, w.nobody.ID, p.ID)
		w.refusedAsApp(p.DisplayName+" suspends a member", p,
			"UPDATE org_members SET status = 'suspended' WHERE org_id = $1 AND principal_id = $2", acme, w.paymentsReader.ID)
		w.refusedAsApp(p.DisplayName+" removes a member", p,
			"DELETE FROM org_members WHERE org_id = $1 AND principal_id = $2", acme, w.nobody.ID)
	}
	// The root's cascading maintainer may add a member, recorded as the adder.
	if err := w.asApp(w.owner, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO org_members (org_id, principal_id, status, source, added_by) VALUES ($1, $2, 'active', 'manual', $3)",
			acme, w.nobody.ID, w.owner.ID)
		return err
	}); err != nil {
		t.Errorf("owner adds a member: %v", err)
	}
	w.refusedAsApp("add a member attributed to someone else", w.owner,
		"INSERT INTO org_members (org_id, principal_id, status, source, added_by) VALUES ($1, $2, 'active', 'manual', $3)",
		acme, w.nobody.ID, w.paymentsReader.ID)
	w.refusedAsApp("add a member as IdP-sourced", w.owner,
		"INSERT INTO org_members (org_id, principal_id, status, source, added_by) VALUES ($1, $2, 'active', 'idp', $3)",
		acme, w.nobody.ID, w.owner.ID)

	// The owner's own row is the operator's alone.
	w.refusedAsApp("owner suspends itself", w.owner,
		"UPDATE org_members SET status = 'suspended' WHERE org_id = $1 AND principal_id = $2", acme, w.owner.ID)
	w.refusedAsApp("owner removes itself", w.owner,
		"DELETE FROM org_members WHERE org_id = $1 AND principal_id = $2", acme, w.owner.ID)
	// A member's grants keep them in the organization: removal deletes the
	// grants first, in the same transaction.
	w.refusedAsApp("remove a member who still holds grants", w.owner,
		"DELETE FROM org_members WHERE org_id = $1 AND principal_id = $2", acme, w.paymentsReader.ID)
}

// TestHandlesBelongToTheOrganization: the same handle can exist in two
// organizations; a released handle is refused in its organization only; an
// agent handle does not resolve where its person is not a member.
func TestHandlesBelongToTheOrganization(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := signals.New(w.db.App)
	dana := w.member("Dana", "acme/platform/payments", memory.RoleWriter, false)
	w.grant("globex/vault", dana, memory.RoleWriter, false)
	inAcme := w.register(dana, "laptop", "acme/platform/payments")
	inGlobex := w.register(w.in("globex", dana), "desk", "globex/vault")
	if !strings.HasPrefix(inAcme.handle, "@dana/") || !strings.HasPrefix(inGlobex.handle, "@dana/") {
		t.Fatalf("handles: %s, %s", inAcme.handle, inGlobex.handle)
	}
	// One agent works in one organization.
	if _, err := agentsRegister(w, dana, "both", "acme/platform/payments", "globex/vault"); err == nil {
		t.Error("an agent registered in two organizations")
	}

	// A payments writer's agent is not addressable from globex, where the
	// person is not a member.
	writerAgent := w.register(w.paymentsWriter, "laptop", "acme/platform/payments")
	globex := w.register(w.globexOwner, "g", "globex/vault")
	if _, err := svc.Send(ctx, w.as(w.globexOwner, globex), signals.SendInput{Scope: "globex/vault", To: writerAgent.handle, Subject: "x"}); !errors.Is(err, signals.ErrNoRecipient) {
		t.Errorf("a handle resolved in an organization where its person is not a member: %v", err)
	}
	if _, err := svc.Send(ctx, w.as(w.globexOwner, globex), signals.SendInput{Scope: "globex/vault", To: inGlobex.handle, Subject: "x"}); err != nil {
		t.Errorf("a member's agent did not resolve in globex: %v", err)
	}

	// Releasing dana's handle in acme leaves globex alone.
	acme, gx := w.scopes["acme"].OrgID, w.scopes["globex"].OrgID
	if _, err := w.db.Admin.Exec(ctx, "UPDATE org_members SET handle = 'dana-renamed' WHERE org_id = $1 AND principal_id = $2", acme, dana.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Admin.Exec(ctx, "UPDATE org_members SET handle = 'dana' WHERE org_id = $1 AND principal_id = $2", acme, w.billingWriter.ID); err == nil {
		t.Error("a released handle was reissued in its organization")
	}
	if _, err := svc.Send(ctx, w.as(w.globexOwner, globex), signals.SendInput{Scope: "globex/vault", To: "@dana", Subject: "y"}); err != nil {
		t.Errorf("a release in acme affected globex: %v", err)
	}
	other := w.principal("Other Dana", "human")
	w.grant("globex/vault", other, memory.RoleReader, false)
	if _, err := w.db.Admin.Exec(ctx, "UPDATE org_members SET handle = 'dana-renamed' WHERE org_id = $1 AND principal_id = $2", gx, other.ID); err != nil {
		t.Errorf("a handle taken in acme was refused in globex: %v", err)
	}
}

func agentsRegister(w *world, p memory.Principal, name string, scopes ...string) (agents.Registration, error) {
	return agents.New(w.db.App).Register(context.Background(), p, agents.RegisterInput{Name: name, Scopes: scopes})
}
