package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

func TestListAuthenticatedUserOrgs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	super := h.srv.DB.Super
	labs, gone := uuid.NewString(), uuid.NewString()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO orgs (id, enterprise_id, login, name, gitdb_org) VALUES ($1, $2, 'labs', 'Labs', 'labs'), ($3, $2, 'gone', 'Gone', 'gone')`,
			[]any{labs, fixture.EnterpriseAcme, gone}},
		{`UPDATE orgs SET deleted_at = now() WHERE id = $1`, []any{gone}},
		{`INSERT INTO org_members (org_id, principal_id, role_id) SELECT o, $3, r.id FROM unnest(ARRAY[$1, $2]::uuid[]) o, roles r
			WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'member'`, []any{labs, gone, fixture.Alice}},
	} {
		if _, err := super.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	logins := func(p *client.OrganizationPage) string {
		var s []string
		for _, o := range p.Items {
			s = append(s, o.Login)
		}
		return strings.Join(s, ",")
	}

	alice := h.as(fixture.TokenAlice)
	r, err := alice.ListAuthenticatedUserOrgsWithResponse(ctx, nil)
	want(t, "alice", r, err, 200)
	if logins(r.JSON200) != "acme,labs" {
		t.Fatalf("alice: %s", r.Body)
	}
	acme, lab := r.JSON200.Items[0], r.JSON200.Items[1]
	if !slices.Contains(acme.ViewerPermissions, "org.repos.create") || slices.Contains(lab.ViewerPermissions, "org.profile.write") ||
		!slices.Contains(lab.ViewerPermissions, "org.members.read") {
		t.Fatalf("permissions: acme %v, labs %v", acme.ViewerPermissions, lab.ViewerPermissions)
	}
	for _, p := range acme.ViewerPermissions {
		if !strings.HasPrefix(p, "org.") {
			t.Errorf("not an org permission: %s", p)
		}
	}

	lim := 1
	p1, err := alice.ListAuthenticatedUserOrgsWithResponse(ctx, &client.ListAuthenticatedUserOrgsParams{Limit: &lim})
	want(t, "page 1", p1, err, 200)
	p2, err := alice.ListAuthenticatedUserOrgsWithResponse(ctx, &client.ListAuthenticatedUserOrgsParams{Limit: &lim, Cursor: p1.JSON200.NextCursor})
	want(t, "page 2", p2, err, 200)
	if logins(p1.JSON200) != "acme" || logins(p2.JSON200) != "labs" || p2.JSON200.NextCursor != nil {
		t.Fatalf("pages: %s | %s", p1.Body, p2.Body)
	}

	for who, c := range map[string]struct{ token, want string }{
		"dave, an acme member": {fixture.TokenDave, "acme"},
		"carol, elsewhere":     {fixture.TokenCarol, ""},
	} {
		r, err := h.as(c.token).ListAuthenticatedUserOrgsWithResponse(ctx, nil)
		want(t, who, r, err, 200)
		if logins(r.JSON200) != c.want {
			t.Errorf("%s: %s", who, r.Body)
		}
	}
	a, err := h.as(fixture.TokenAgentBob).ListAuthenticatedUserOrgsWithResponse(ctx, nil)
	want(t, "agent-bob", a, err, 200)
	b, _ := h.as(fixture.TokenBob).ListAuthenticatedUserOrgsWithResponse(ctx, nil)
	if logins(a.JSON200) != logins(b.JSON200) {
		t.Errorf("an agent has its human's orgs: %s vs %s", a.Body, b.Body)
	}
	n, err := h.as("").ListAuthenticatedUserOrgsWithResponse(ctx, nil)
	want(t, "anonymous", n, err, 401)
}
