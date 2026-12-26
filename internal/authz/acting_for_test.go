package authz_test

import (
	"context"
	"testing"
	"time"

	gitv1 "github.com/hyperspike/gitdb/api/gen/gitdb/git/v1"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestActingFor: Hagane's gitdb calls act for the signed-in user, so gitdb
// records the service account and the user it acted for. An agent's calls
// act for its human. Repo creation and branch renames are the service
// account's alone, as is anything done by a user gitdb doesn't have yet.
func TestActingFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStack(t)
	g := st.g

	// alice and bob are in gitdb; dave isn't synced yet.
	ids := map[string]int64{}
	for login, id := range map[string]string{"alice": fixture.Alice, "bob": fixture.Bob} {
		g.CreateUser(t, login, "acme", "read")
		ids[login] = g.PrincipalID(t, login)
		if _, err := st.db.Super.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2`, ids[login], id); err != nil {
			t.Fatal(err)
		}
	}

	alice := st.client(t, fixture.TokenAlice)
	c, _ := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	if _, err := st.db.Super.Exec(ctx, `INSERT INTO repo_grants (repo_id, principal_id, role_id)
		SELECT r.id, p.id, rl.id FROM repos r, roles rl, unnest($1::uuid[]) AS p(id)
		WHERE r.name = 'gadgets' AND rl.enterprise_id IS NULL AND rl.level = 'repo' AND rl.name = 'write'`,
		[]string{fixture.Bob, fixture.Dave, fixture.AgentBob}); err != nil {
		t.Fatal(err)
	}

	branch := func(token, name string) {
		t.Helper()
		r, err := st.client(t, token).CreateBranchWithResponse(ctx, "acme", "gadgets",
			client.CreateBranchJSONRequestBody{Name: name, From: "main"})
		if err != nil || r.StatusCode() != 201 {
			t.Fatalf("create branch %s: %v %d %s", name, err, r.StatusCode(), r.Body)
		}
	}
	branch(fixture.TokenAlice, "alice")
	branch(fixture.TokenBob, "bob")
	branch(fixture.TokenAgentBob, "agent")
	branch(fixture.TokenDave, "dave")
	// Renaming the default branch is, to gitdb, deleting it: no user may.
	// Hagane authorized the rename, so it renames as the service account.
	r, err := alice.RenameBranchWithResponse(ctx, "acme", "gadgets", "main", nil, client.RenameBranchJSONRequestBody{NewName: "trunk"})
	if err != nil || r.StatusCode() != 200 {
		t.Fatalf("rename the default branch: %v %d %s", err, r.StatusCode(), r.Body)
	}
	// A read acting for bob goes through Hagane's AuthzProvider as bob.
	if tr, err := st.client(t, fixture.TokenBob).GetTreeWithResponse(ctx, "acme", "gadgets", nil); err != nil || tr.StatusCode() != 200 {
		t.Fatalf("bob reads: %v %d %s", err, tr.StatusCode(), tr.Body)
	}

	// Who gitdb recorded for each branch's creation (or, for the rename,
	// trunk's), and for HEAD moving to trunk.
	want := map[string]int64{"refs/heads/main": 0, "refs/heads/alice": ids["alice"], "refs/heads/bob": ids["bob"],
		"refs/heads/agent": ids["bob"], "refs/heads/dave": 0, "refs/heads/trunk": 0, "HEAD refs/heads/trunk": 0}
	got := map[string]int64{}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stream, err := g.Client(t, g.ForgeToken).Event.StreamRefUpdates(sctx, &gitv1.StreamRefUpdatesRequest{
		Scope: &gitv1.StreamRefUpdatesRequest_Org{Org: "acme"}})
	if err != nil {
		t.Fatal(err)
	}
	have := func() bool {
		for ref := range want {
			if _, ok := got[ref]; !ok {
				return false
			}
		}
		return true
	}
	for !have() {
		m, err := stream.Recv()
		if err != nil {
			t.Fatalf("events: %v (have %v)", err, got)
		}
		for _, e := range m.GetEvents() {
			if e.GetPrincipalId() != g.ForgeID {
				t.Errorf("an event by principal %d, not the service account", e.GetPrincipalId())
			}
			if h := e.GetHead(); h != "" {
				got["HEAD "+h] = e.GetActingForPrincipalId()
			}
			for _, u := range e.GetUpdates() {
				if _, seen := got[u.GetName()]; u.GetOldTarget() == "" && !seen {
					got[u.GetName()] = e.GetActingForPrincipalId()
				}
			}
		}
	}
	for ref, who := range want {
		if got[ref] != who {
			t.Errorf("%s: acting for %d, want %d", ref, got[ref], who)
		}
	}
}
