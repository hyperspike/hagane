package authz_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestTeamsOverGit: a team's repo role reaches gitdb as soon as it is
// given, and leaving the team (by hand, or from its IdP group) takes it
// away at once, through Watch rather than the cache's TTL.
func TestTeamsOverGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStack(t)
	g, su := st.g, st.db.Super

	dave := g.CreateUser(t, "dave", "acme", "read")
	if _, err := su.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, g.PrincipalID(t, "dave"), fixture.Dave); err != nil {
		t.Fatal(err)
	}
	alice := st.client(t, fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	if _, err := g.LsRemote(t, dave, "acme/gadgets"); err == nil {
		t.Fatal("dave reads before any team")
	}
	reads := func() bool { _, err := g.LsRemote(t, dave, "acme/gadgets"); return err == nil }

	if r, _ := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Gadgets"}); r.StatusCode() != 201 {
		t.Fatalf("create team: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.SetTeamRepositoryWithResponse(ctx, "acme", "gadgets", "gadgets", client.SetTeamRepository{Role: "write"}); r.StatusCode() != 200 {
		t.Fatalf("grant: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.AddTeamMemberWithResponse(ctx, "acme", "gadgets", "dave", client.SetTeamMember{}); r.StatusCode() != 204 {
		t.Fatalf("add dave: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "dave's team grant", reads)
	if _, err := g.PushAs(t, dave, "acme/gadgets", "dave", map[string]string{"d": "1\n"}); err != nil {
		t.Errorf("dave pushes with the team's write: %v", err)
	}

	if r, _ := alice.RemoveTeamMemberWithResponse(ctx, "acme", "gadgets", "dave"); r.StatusCode() != 204 {
		t.Fatalf("remove dave: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "dave's removal", func() bool { return !reads() })

	// The same through an IdP group, as SCIM changes it.
	var group string
	if err := su.QueryRow(ctx, `WITH p AS (INSERT INTO identity_providers (enterprise_id, slug, issuer, client_id)
		VALUES ($1, 'corp', 'https://idp.example', 'hagane') RETURNING id)
		INSERT INTO idp_groups (enterprise_id, provider_id, display_name, created_at, updated_at)
		SELECT $1, p.id, 'gadgets', now(), now() FROM p RETURNING id::text`, fixture.EnterpriseAcme).Scan(&group); err != nil {
		t.Fatal(err)
	}
	if r, _ := alice.LinkTeamIdpGroupWithResponse(ctx, "acme", "gadgets", client.LinkIdpGroup{GroupId: uuid.MustParse(group)}); r.StatusCode() != 200 {
		t.Fatalf("link: %d %s", r.StatusCode(), r.Body)
	}
	if _, err := su.Exec(ctx, `INSERT INTO idp_group_members (group_id, principal_id) VALUES ($1, $2)`, group, fixture.Dave); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "dave in the group", reads)
	if _, err := su.Exec(ctx, `DELETE FROM idp_group_members WHERE group_id = $1`, group); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "dave out of the group", func() bool { return !reads() })

	// Nested: dave on a child of a team with read; moving the child out
	// takes it away, through Watch.
	for _, c := range []client.CreateTeam{{Name: "Platform"}, {Name: "Child", Parent: ptr("platform")}} {
		if r, _ := alice.CreateTeamWithResponse(ctx, "acme", c); r.StatusCode() != 201 {
			t.Fatalf("create %s: %d %s", c.Name, r.StatusCode(), r.Body)
		}
	}
	if r, _ := alice.SetTeamRepositoryWithResponse(ctx, "acme", "platform", "gadgets", client.SetTeamRepository{Role: "read"}); r.StatusCode() != 200 {
		t.Fatalf("grant platform: %d %s", r.StatusCode(), r.Body)
	}
	if r, _ := alice.AddTeamMemberWithResponse(ctx, "acme", "child", "dave", client.SetTeamMember{}); r.StatusCode() != 204 {
		t.Fatalf("add dave to child: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "dave through the parent", reads)
	if r, _ := alice.UpdateTeamWithResponse(ctx, "acme", "child", client.UpdateTeam{Parent: ptr("")}); r.StatusCode() != 200 {
		t.Fatalf("move child: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "dave, the child moved out", func() bool { return !reads() })
}
