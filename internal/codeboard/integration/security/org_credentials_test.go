package security

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
)

// Credentials belong to one organization (migration 00049,
// docs/decisions/portal-admin.md "Credentials belong to one organization").

// twoOrgMember is a writer on acme/platform/payments and on globex/vault,
// returned acting in acme.
func (w *world) twoOrgMember(name string) memory.Principal {
	w.t.Helper()
	p := w.member(name, "acme/platform/payments", memory.RoleWriter, false)
	w.grant("globex/vault", p, memory.RoleWriter, false)
	return p
}

// TestCredentialActsInOneOrganization: a person in two organizations reaches
// only the organization the credential is bound to, through the services,
// over MCP and as raw SQL; a request that names no organization reaches
// nothing; and naming an organization one does not belong to reaches
// nothing either.
func TestCredentialActsInOneOrganization(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	dana := w.twoOrgMember("Dana")
	acmeMem, globexMem := w.mem["acme/platform/payments"].ID, w.mem["globex/vault"].ID

	if _, err := w.svc.Get(ctx, dana, acmeMem, ""); err != nil {
		t.Fatalf("acme credential reads acme: %v", err)
	}
	if _, err := w.svc.Get(ctx, dana, globexMem, ""); !is(err, memory.ErrNotFound) {
		t.Errorf("acme credential read globex: %v", err)
	}
	inGlobex := w.in("globex", dana)
	if _, err := w.svc.Get(ctx, inGlobex, globexMem, ""); err != nil {
		t.Fatalf("globex credential reads globex: %v", err)
	}
	if _, err := w.svc.Get(ctx, inGlobex, acmeMem, ""); !is(err, memory.ErrNotFound) {
		t.Errorf("globex credential read acme: %v", err)
	}
	if _, err := w.svc.Create(ctx, dana, memory.CreateInput{Scope: "globex/vault", Kind: "fact", Title: "t", Content: "c"}); err == nil {
		t.Error("acme credential wrote in globex")
	}

	unbound := dana
	unbound.OrgID = uuid.Nil
	if _, err := w.svc.Get(ctx, unbound, acmeMem, ""); !is(err, memory.ErrNotFound) {
		t.Errorf("a request with an auth method but no organization read acme: %v", err)
	}
	// Naming an organization the caller does not belong to reaches nothing.
	outsider := w.in("globex", w.paymentsReader)
	if _, err := w.svc.Get(ctx, outsider, globexMem, ""); !is(err, memory.ErrNotFound) {
		t.Errorf("a non-member acting in globex read it: %v", err)
	}
	if _, err := w.svc.Get(ctx, outsider, acmeMem, ""); !is(err, memory.ErrNotFound) {
		t.Errorf("a globex-bound request read acme: %v", err)
	}

	// Raw SQL: scope_access, which every access predicate reads, shows only
	// the bound organization's rows.
	acme, globex := w.scopes["acme"].OrgID, w.scopes["globex"].OrgID
	for _, c := range []struct {
		name string
		p    memory.Principal
		org  uuid.UUID
		want bool
	}{{"acme-bound sees acme", dana, acme, true}, {"acme-bound sees globex", dana, globex, false},
		{"globex-bound sees acme", inGlobex, acme, false}, {"unbound sees acme", unbound, acme, false}} {
		n := w.count(c.p, "SELECT count(*) FROM scope_access WHERE org_id = $1", c.org)
		if (n > 0) != c.want {
			t.Errorf("%s: %d rows", c.name, n)
		}
	}
	// An attacker who sets another organization in the transaction gains
	// nothing there without a membership.
	if n := w.count(w.in("globex", w.paymentsReader), "SELECT count(*) FROM memories"); n != 0 {
		t.Errorf("a non-member naming globex read %d memories", n)
	}

	// Over MCP with a personal access token bound to acme.
	cs := connect(t, w.serve(), w.token(dana))
	if out, isErr := call(t, cs, "memory_get", map[string]any{"id": acmeMem.String()}); isErr {
		t.Fatalf("acme token memory_get in acme: %v", out)
	}
	if out, isErr := call(t, cs, "memory_get", map[string]any{"id": globexMem.String()}); !isErr || errCode(out) != "not_found" {
		t.Errorf("acme token read globex over MCP: %v", out)
	}
}

// TestTokenIssuanceNamesTheOrganization: a principal in several
// organizations must name one; it cannot name one it is not an active
// member of; and the token stops working while its owner is suspended in
// its organization, leaving their token for the other one working.
func TestTokenIssuanceNamesTheOrganization(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	pats := auth.NewPATs(w.db.Admin)
	dana := w.twoOrgMember("Dana")
	if _, err := pats.Issue(ctx, dana.ID, "t", 0); !errors.Is(err, auth.ErrOrgRequired) {
		t.Errorf("token for a two-organization principal without --org: %v", err)
	}
	if _, err := pats.IssueFor(ctx, w.paymentsReader.ID, "globex", "t", 0); !errors.Is(err, auth.ErrNoOrg) {
		t.Errorf("token in an organization the principal is not a member of: %v", err)
	}
	if _, err := pats.Issue(ctx, w.nobody.ID, "t", 0); !errors.Is(err, auth.ErrNoOrg) {
		t.Errorf("token for a principal in no organization: %v", err)
	}
	acmeTok, err := pats.IssueFor(ctx, dana.ID, "acme", "a", 0)
	if err != nil || acmeTok.OrgID != w.scopes["acme"].OrgID {
		t.Fatalf("acme token: %+v %v", acmeTok, err)
	}
	globexTok, err := pats.IssueFor(ctx, dana.ID, w.scopes["globex"].OrgID.String(), "g", 0)
	if err != nil {
		t.Fatal(err)
	}
	authn := auth.NewPATs(w.db.App)
	p, _, err := authn.Authenticate(ctx, acmeTok.Secret)
	if err != nil || p.OrgID != w.scopes["acme"].OrgID {
		t.Fatalf("acme token authenticates in acme: %+v %v", p, err)
	}

	if _, err := w.db.Admin.Exec(ctx, "UPDATE org_members SET status = 'suspended' WHERE org_id = $1 AND principal_id = $2",
		w.scopes["acme"].OrgID, dana.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := authn.Authenticate(ctx, acmeTok.Secret); !errors.Is(err, auth.ErrInvalidCredential) {
		t.Errorf("a token kept working while its owner was suspended in its organization: %v", err)
	}
	if p, _, err := authn.Authenticate(ctx, globexTok.Secret); err != nil || p.OrgID != w.scopes["globex"].OrgID {
		t.Errorf("suspension in acme stopped the globex token: %+v %v", p, err)
	}
	// A token row cannot lose its organization while live.
	if _, err := w.db.Admin.Exec(ctx, "UPDATE personal_access_tokens SET org_id = NULL WHERE id = $1", globexTok.ID); err == nil {
		t.Error("a live token was left without an organization")
	}
}

// TestAgentCredentialStaysInItsOrganization: an agent works in the
// organization it was registered in; its credential does not attach to the
// same person acting in another organization, and it cannot register
// presence there.
func TestAgentCredentialStaysInItsOrganization(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := agents.New(w.db.App)
	dana := w.twoOrgMember("Dana")
	a := w.register(dana, "laptop", "acme/platform/payments")
	if _, _, err := svc.Authenticate(ctx, dana, a.token, a.session); err != nil {
		t.Fatalf("agent in its organization: %v", err)
	}
	if _, _, err := svc.Authenticate(ctx, w.in("globex", dana), a.token, a.session); err == nil {
		t.Error("an acme agent's credential worked for its person acting in globex")
	}
	// Registering with a credential bound to acme in a globex scope fails.
	if _, err := agentsRegister(w, dana, "elsewhere", "globex/vault"); err == nil {
		t.Error("an acme-bound credential registered an agent in globex")
	}
	// As raw SQL: an agent row cannot be inserted for another organization,
	// while the same row in the bound organization can.
	if err := w.asApp(dana, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO agents (principal_id, org_id, name, credential_hash) VALUES ($1, $2, 'x', decode(repeat('00', 32), 'hex'))",
			dana.ID, w.scopes["acme"].OrgID)
		return err
	}); err != nil {
		t.Fatalf("control: insert an agent in the bound organization: %v", err)
	}
	w.refusedAsApp("insert an agent in another organization", dana,
		"INSERT INTO agents (principal_id, org_id, name, credential_hash) VALUES ($1, $2, 'x', decode(repeat('00', 32), 'hex'))",
		dana.ID, w.scopes["globex"].OrgID)
	if err := w.asApp(dana, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM agents WHERE id = $1", a.id).Scan(&n); err != nil || n != 1 {
			return errors.New("own agent not visible in its organization")
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	if n := w.count(w.in("globex", dana), "SELECT count(*) FROM agents WHERE id = $1", a.id); n != 0 {
		t.Error("an acme agent is visible to its person acting in globex")
	}
}

// TestPortalSessionSwitchesOrganization: a portal session acts in one
// organization at a time; switching is limited to the person's active
// memberships; bearer callers cannot switch.
func TestPortalSessionSwitchesOrganization(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	dana := w.twoOrgMember("Dana")
	b := w.browser(url, dana)
	s := b.loadSession()
	if s.Organization.Id != w.scopes["acme"].OrgID || len(s.Organizations) != 2 {
		t.Fatalf("session after an acme token sign-in: %+v", s)
	}
	b.scopePage("acme/platform/payments")
	wantAPIError(t, "globex while in acme", b.apiGet("/scope/memories?"+scopeQuery("globex/vault")), http.StatusNotFound, apigen.ErrorErrorNotFound)

	if r := b.api(http.MethodPost, "/session/organization", map[string]any{"organization": "globex"}); r.Status != http.StatusOK {
		t.Fatalf("switch to globex: %d %s", r.Status, r.Body)
	}
	b.scopePage("globex/vault")
	wantAPIError(t, "acme while in globex", b.apiGet("/scope/memories?"+scopeQuery("acme/platform/payments")), http.StatusNotFound, apigen.ErrorErrorNotFound)
	wantAPIError(t, "switch without CSRF", b.api(http.MethodPost, "/session/organization", map[string]any{"organization": "acme"}, "X-CSRF-Token", "-"),
		http.StatusForbidden, apigen.ErrorErrorCsrf)

	// A person in acme only cannot switch into globex.
	reader := w.browser(url, w.paymentsReader)
	wantAPIError(t, "switch into a foreign organization", reader.api(http.MethodPost, "/session/organization", map[string]any{"organization": "globex"}),
		http.StatusNotFound, apigen.ErrorErrorNotFound)
	// Suspended in globex: the session cannot switch there.
	if _, err := w.db.Admin.Exec(context.Background(), "UPDATE org_members SET status = 'suspended' WHERE org_id = $1 AND principal_id = $2",
		w.scopes["globex"].OrgID, dana.ID); err != nil {
		t.Fatal(err)
	}
	wantAPIError(t, "globex after suspension", b.apiGet("/scope/memories?"+scopeQuery("globex/vault")), http.StatusNotFound, apigen.ErrorErrorNotFound)
	wantAPIError(t, "switch into a suspended organization", b.api(http.MethodPost, "/session/organization", map[string]any{"organization": "globex"}),
		http.StatusNotFound, apigen.ErrorErrorNotFound)

	// Bearer callers act in their token's organization only.
	bearerAuth := []string{"Authorization", "Bearer " + w.token(dana)}
	bb := newPBrowserAt(t, url, pbase)
	wantAPIError(t, "bearer switches", bb.api(http.MethodPost, "/session/organization", map[string]any{"organization": "globex"}, bearerAuth...),
		http.StatusForbidden, apigen.ErrorErrorForbidden)
}
