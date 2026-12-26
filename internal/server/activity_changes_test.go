package server_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/webhook"
)

// changeLine is a repo or member item, in short.
func changeLine(it client.ActivityItem) string {
	s, where := it.Subject, "-"
	if it.Repository != nil {
		where = it.Repository.FullName
	}
	out := fmt.Sprintf("%s %s %s", it.Actor.Login, it.Type, where)
	if s.Name != nil {
		out += " " + *s.Name
	}
	if s.Member != nil {
		out += " @" + s.Member.Login
	}
	if s.Role != nil {
		out += " " + *s.Role
	}
	if s.Team != nil {
		out += " team:" + s.Team.Slug
	}
	if s.From != nil {
		out += " from:" + *s.From
	}
	return out
}

func changes(t *testing.T, what string, p *client.ActivityPage, code int, wantLines ...string) {
	t.Helper()
	if p == nil {
		t.Fatalf("%s: status %d", what, code)
	}
	var got []string
	for _, it := range p.Items {
		got = append(got, changeLine(it))
	}
	if !slices.Equal(got, wantLines) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, wantLines)
	}
}

// TestActivityChanges: each change to a repo or to who is in an org, a
// team or a repo makes one event, a no-op none, and each is shown to those
// who could look the same thing up.
func TestActivityChanges(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, dave, carol := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenDave), h.as(fixture.TokenCarol)
	newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Bob)
	feed := func(c *client.ClientWithResponses, org, types string) (*client.ActivityPage, int) {
		t.Helper()
		r, err := c.ListOrgActivityWithResponse(ctx, org, &client.ListOrgActivityParams{Limit: ptr(100), Types: &types})
		if err != nil {
			t.Fatal(err)
		}
		return r.JSON200, r.StatusCode()
	}
	step := func() { h.srv.Advance(time.Minute) }

	// --- repos ---
	key := &client.CreateOrgRepositoryParams{IdempotencyKey: ptr(client.IdempotencyKeyParam("feed-tool"))}
	for range 2 { // the second is a replay: no event
		r, err := alice.CreateOrgRepositoryWithResponse(ctx, "acme", key, client.CreateRepository{Name: "tool", Visibility: ptr(client.Public)})
		want(t, "create", r, err, 201)
	}
	step()
	patch := func(repo string, b client.UpdateRepository) {
		t.Helper()
		g, err := alice.GetRepositoryWithResponse(ctx, "acme", repo)
		want(t, "get "+repo, g, err, 200)
		tag := g.HTTPResponse.Header.Get("ETag")
		r, err := alice.UpdateRepositoryWithResponse(ctx, "acme", repo, &client.UpdateRepositoryParams{IfMatch: &tag}, b)
		want(t, "patch "+repo, r, err, 200)
		step()
	}
	patch("tool", client.UpdateRepository{Name: ptr("tools")})
	patch("tools", client.UpdateRepository{Name: ptr("tools"), Description: ptr("Tools.")}) // the feed has no such event
	patch("tools", client.UpdateRepository{Archived: ptr(true)})
	patch("tools", client.UpdateRepository{Archived: ptr(false)})
	fk, err := bob.CreateForkWithResponse(ctx, "acme", "widgets", nil, client.CreateFork{Organization: ptr("beta")})
	want(t, "fork", fk, err, 202)
	step()
	repoLines := []string{
		"alice repo.unarchived acme/tools tools",
		"alice repo.archived acme/tools tools",
		"alice repo.renamed acme/tools tools from:tool",
		"alice repo.created acme/tools tool",
	}
	p, code := feed(dave, "acme", "repos")
	changes(t, "repos, as dave", p, code, repoLines...)
	p, code = feed(carol, "acme", "repos")
	changes(t, "repos, as carol of another enterprise", p, code, repoLines...)
	p, code = feed(bob, "beta", "repos")
	changes(t, "the fork, as bob", p, code, "bob repo.forked beta/widgets widgets from:acme/widgets")
	// Someone who sees the fork and not its source isn't told the source.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE repos SET visibility = 'public' WHERE id = $1`, fk.JSON202.Id); err != nil {
		t.Fatal(err)
	}
	p, code = feed(dave, "beta", "repos")
	changes(t, "the fork, as dave", p, code, "bob repo.forked beta/widgets widgets")

	// Made private, its whole history goes from those who can't see it.
	patch("tools", client.UpdateRepository{Visibility: ptr(client.Private)})
	p, code = feed(alice, "acme", "repos")
	changes(t, "private, as alice", p, code, append([]string{"alice repo.visibility_changed acme/tools tools from:public"}, repoLines...)...)
	if v := val(p.Items[0].Subject.Visibility); v != client.Private {
		t.Errorf("visibility %q", v)
	}
	p, code = feed(carol, "acme", "repos")
	changes(t, "private, as carol", p, code)

	// Given to an org alice isn't in: accepted there, by bob.
	tr, err := alice.TransferRepositoryWithResponse(ctx, "acme", "tools", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "offer", tr, err, 202)
	ac, err := bob.AcceptRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id, client.AcceptTransfer{})
	want(t, "accept", ac, err, 200)
	step()
	p, code = feed(bob, "beta", "repos")
	changes(t, "transferred, as bob", p, code, "bob repo.transferred beta/tools tools from:acme",
		"bob repo.forked beta/widgets widgets from:acme/widgets")

	// --- a repo's collaborators ---
	setCollab := func(repo, login, role string) {
		t.Helper()
		r, err := alice.SetCollaboratorWithResponse(ctx, "acme", repo, login, client.SetCollaborator{Role: role})
		want(t, "collaborator", r, err, 200)
		step()
	}
	setCollab("site", "bob", "read")
	setCollab("site", "bob", "read") // no change
	setCollab("site", "bob", "write")
	for range 2 { // the second removes no one
		r, err := alice.RemoveCollaboratorWithResponse(ctx, "acme", "site", "bob")
		want(t, "remove collaborator", r, err, 204)
		step()
	}
	collabLines := []string{
		"alice member.removed acme/site @bob",
		"alice member.role_changed acme/site @bob write from:read",
		"alice member.added acme/site @bob read",
	}
	p, code = feed(alice, "acme", "members")
	changes(t, "collaborators, as alice", p, code, collabLines...)
	// site is public, but who works on it is not: that takes
	// repo.collaborators.read, as listing them does.
	p, code = feed(dave, "acme", "members")
	changes(t, "collaborators, as dave", p, code)

	// --- the org and its teams ---
	tm, err := alice.CreateTeamWithResponse(ctx, "acme", client.CreateTeam{Name: "Core"})
	want(t, "team", tm, err, 201)
	for range 2 {
		r, err := alice.AddTeamMemberWithResponse(ctx, "acme", "core", "dave", client.SetTeamMember{})
		want(t, "team member", r, err, 204)
		step()
	}
	for range 2 {
		r, err := alice.RemoveTeamMemberWithResponse(ctx, "acme", "core", "dave")
		want(t, "remove team member", r, err, 204)
		step()
	}
	for _, role := range []string{"member", "owner", "member"} { // dave is a member already
		r, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{Role: &role})
		want(t, "org role", r, err, 200)
		step()
	}
	orgLines := []string{
		"alice member.role_changed - @dave member from:owner",
		"alice member.role_changed - @dave owner from:member",
		"alice team_member.removed - @dave team:core",
		"alice team_member.added - @dave member team:core",
	}
	p, code = feed(dave, "acme", "members")
	changes(t, "org, as dave (a member)", p, code, orgLines...)
	if it := p.Items[0]; it.Repository != nil || it.Org == nil || it.Org.Login != "acme" {
		t.Errorf("an org's own item: %+v", it)
	}
	p, code = feed(alice, "acme", "members")
	changes(t, "org, as alice", p, code, append(slices.Clone(orgLines), collabLines...)...)
	p, code = feed(carol, "acme", "members")
	changes(t, "org, as carol of another enterprise", p, code)
	// A credential for repos alone reads none of it, though bob could.
	p, code = feed(h.as(fixture.TokenBobReadOnly), "acme", "members")
	changes(t, "org, with a repo:read token", p, code)
	// alice's own feed, and the dashboard, have them too.
	u, err := bob.ListUserActivityWithResponse(ctx, "alice", &client.ListUserActivityParams{Types: ptr("members"), Org: ptr("acme")})
	want(t, "alice's feed", u, err, 200)
	changes(t, "alice's feed, as bob", u.JSON200, 200, orgLines...)
	m, err := dave.ListMyActivityWithResponse(ctx, &client.ListMyActivityParams{Types: ptr("members")})
	want(t, "dashboard", m, err, 200)
	changes(t, "dave's dashboard", m.JSON200, 200, orgLines...)

	// dave, an owner again, leaves: their own last act, written though
	// they've lost the org.
	ow, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{Role: ptr("owner")})
	want(t, "dave owns", ow, err, 200)
	step()
	lv, err := dave.RemoveOrgMemberWithResponse(ctx, "acme", "dave")
	want(t, "dave leaves", lv, err, 204)
	step()
	ad, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{})
	want(t, "dave is added again", ad, err, 200)
	p, code = feed(bob, "acme", "members")
	changes(t, "left and added", p, code, append([]string{"alice member.added - @dave member", "dave member.removed - @dave",
		"alice member.role_changed - @dave owner from:member"}, orgLines...)...)

	// A deleted team's items go with it.
	dt, err := alice.DeleteTeamWithResponse(ctx, "acme", "core")
	want(t, "delete team", dt, err, 204)
	p, code = feed(bob, "acme", "members")
	changes(t, "without the team", p, code, "alice member.added - @dave member", "dave member.removed - @dave",
		"alice member.role_changed - @dave owner from:member", orgLines[0], orgLines[1])
}

// TestChangeEventGuard: hagane_change_event, which skips the outbox's insert
// policy, takes only its own types, about an org the caller is of, or their
// own leaving; and picks what reads the event.
func TestChangeEventGuard(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	beta := newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Bob).String()
	gone := newOrg(t, h, "gone", fixture.EnterpriseAcme, fixture.Dave).String()
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE orgs SET deleted_at = now() WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	acme, widgets, site := fixture.OrgAcme, ptr(fixture.RepoWidgets), ptr(fixture.RepoSite)
	member := func(id string) string { return `{"member": {"id": "` + id + `"}}` }
	for _, c := range []struct {
		what, as, typ, org string
		repo               *string
		payload, perm      string // perm "" is refused
	}{
		{"a repo's change", fixture.Dave, "repo.renamed", acme, site, `{}`, "repo.metadata.read"},
		{"a collaborator", fixture.Dave, "member.added", acme, widgets, member(fixture.Bob), "repo.collaborators.read"},
		{"an org member", fixture.Dave, "member.added", acme, nil, member(fixture.Bob), "org.members.read"},
		{"a team member", fixture.Dave, "team_member.added", acme, nil, member(fixture.Bob), "org.teams.read"},
		{"their human's org", fixture.AgentBob, "member.added", beta, nil, member(fixture.Dave), "org.members.read"},
		{"their own leaving", fixture.Dave, "member.removed", beta, nil, member(fixture.Dave), "org.members.read"},
		{"their agent taking them out", fixture.AgentBob, "member.removed", beta, nil, member(fixture.Bob), "org.members.read"},
		{"another's leaving", fixture.Dave, "member.removed", beta, nil, member(fixture.Bob), ""},
		{"no one's leaving", fixture.Dave, "member.removed", beta, nil, `{}`, ""},
		{"their own joining", fixture.Dave, "member.added", beta, nil, member(fixture.Dave), ""},
		{"an org they aren't in", fixture.Dave, "member.added", beta, nil, member(fixture.Bob), ""},
		{"a public repo of another enterprise", fixture.Carol, "repo.renamed", acme, site, `{}`, ""},
		{"a deleted org", fixture.Dave, "member.added", gone, nil, member(fixture.Bob), ""},
		{"a repo not in the org", fixture.Bob, "repo.renamed", beta, site, `{}`, ""},
		{"a repo event with no repo", fixture.Dave, "repo.renamed", acme, nil, `{}`, ""},
		{"a team event with a repo", fixture.Dave, "team_member.added", acme, site, member(fixture.Bob), ""},
		{"another type", fixture.Dave, "issue.opened", acme, site, `{}`, ""},
		{"a type that only looks like one", fixture.Dave, "teamXmember.added", acme, nil, member(fixture.Bob), ""},
	} {
		tx, err := h.srv.DB.App.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('hagane.principal_id', $1, true)`, c.as); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, `SELECT hagane_change_event($1, $2, $3, $4::jsonb, now())`, c.typ, c.org, c.repo, c.payload)
		if (err == nil) != (c.perm != "") || err != nil && !strings.Contains(err.Error(), "hagane_change_event") {
			t.Errorf("%s: %v, want perm %q", c.what, err, c.perm)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var perm, actor string
		if err := h.srv.DB.Super.QueryRow(ctx, `SELECT perm, actor_id::text FROM events ORDER BY at DESC, seq DESC LIMIT 1`).Scan(&perm, &actor); err != nil {
			t.Fatal(err)
		}
		if perm != c.perm || actor != c.as {
			t.Errorf("%s: perm %q by %s, want %q by %s", c.what, perm, actor, c.perm, c.as)
		}
	}
}

// TestChangeWebhooks: an org's own event goes to the org's hooks, naming
// the org and no repo; a repo's change to both.
func TestChangeWebhooks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice := h.as(fixture.TokenAlice)
	rcv := newReceiver(t)
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, Now: func() time.Time { return fixture.Now }})
	all := []string{"member.*", "team_member.*", "repo.*"}
	rh, err := alice.CreateRepoWebhookWithResponse(ctx, "acme", "site", client.CreateWebhook{Url: rcv.URL + "/repo", Events: all})
	want(t, "repo hook", rh, err, 201)
	oh, err := alice.CreateOrgWebhookWithResponse(ctx, "acme", client.CreateWebhook{Url: rcv.URL + "/org", Events: all})
	want(t, "org hook", oh, err, 201)

	r1, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{Role: ptr("owner")})
	want(t, "org role", r1, err, 200)
	r2, err := alice.SetCollaboratorWithResponse(ctx, "acme", "site", "bob", client.SetCollaborator{Role: "read"})
	want(t, "collaborator", r2, err, 200)
	if n, err := w.Tick(ctx); err != nil || n != 3 {
		t.Fatalf("tick: %d %v", n, err)
	}
	type event struct {
		Type       string
		Repository *struct {
			FullName string `json:"full_name"`
		}
		Org     *struct{ Login string }
		Payload struct {
			Member     struct{ Login string }
			Role, From string
		}
	}
	got := func(path string) []event {
		var out []event
		for _, r := range rcv.take(path) {
			var e event
			if err := json.Unmarshal(r.body, &e); err != nil {
				t.Fatal(err)
			}
			out = append(out, e)
		}
		slices.SortFunc(out, func(a, b event) int { return strings.Compare(a.Type, b.Type) })
		return out
	}
	repo, org := got("/repo"), got("/org")
	if len(repo) != 1 || repo[0].Type != "member.added" || repo[0].Repository == nil || repo[0].Repository.FullName != "acme/site" || repo[0].Org != nil {
		t.Errorf("the repo hook got %+v", repo)
	}
	if len(org) != 2 || org[1].Type != "member.role_changed" || org[1].Repository != nil || org[1].Org == nil || org[1].Org.Login != "acme" ||
		org[1].Payload.Member.Login != "dave" || org[1].Payload.Role != "owner" || org[1].Payload.From != "member" {
		t.Errorf("the org hook got %+v", org)
	}
	// Created by someone who can no longer read the org's members, it gets
	// none of these.
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE webhooks SET created_by = $1`, fixture.Carol); err != nil {
		t.Fatal(err)
	}
	r3, err := alice.SetOrgMemberWithResponse(ctx, "acme", "dave", client.SetOrgMember{})
	want(t, "org role back", r3, err, 200)
	if n, err := w.Tick(ctx); err != nil || n != 0 {
		t.Fatalf("carol's hooks: %d %v", n, err)
	}
}
