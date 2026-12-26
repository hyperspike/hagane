package authz_test

import (
	"context"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestRulesetsOverGit: a ruleset refuses a git push gitdb asks about, its
// bypass actors get through, and in evaluate mode it refuses nothing and
// audits what it would have refused.
func TestRulesetsOverGit(t *testing.T) {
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
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "dave", client.SetCollaborator{Role: "write"}); r.StatusCode() != 200 {
		t.Fatalf("dave writes: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	waitFor(t, "dave's write", func() bool {
		_, err := g.PushAs(t, dave, "acme/gadgets", "dave", map[string]string{"d": "1\n"})
		return err == nil
	})

	rs, _ := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "locked",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"locked/*"}},
			RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}},
		Rules: []client.RulesetRule{{Type: client.Update}}})
	if rs.StatusCode() != 201 {
		t.Fatalf("ruleset: %d %s", rs.StatusCode(), rs.Body)
	}
	pushLocked := func() error {
		_, err := g.PushAs(t, dave, "acme/gadgets", "locked/x", map[string]string{"l": "1\n"})
		return err
	}
	waitFor(t, "the ruleset over git", func() bool { return pushLocked() != nil })
	if _, err := g.PushAs(t, dave, "acme/gadgets", "dave", map[string]string{"d": "2\n"}); err != nil {
		t.Errorf("a ref the ruleset doesn't match: %v", err)
	}

	id := rs.JSON201.Id
	actors := []client.BypassActor{{Kind: client.BypassActorKindUser, Name: "dave"}}
	if r, _ := alice.UpdateOrgRulesetWithResponse(ctx, "acme", id, client.UpdateRuleset{BypassActors: &actors}); r.StatusCode() != 200 {
		t.Fatalf("bypass: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "dave bypassing", func() bool { return pushLocked() == nil })

	none := []client.BypassActor{}
	evaluate := client.RulesetEnforcementEvaluate
	if r, _ := alice.UpdateOrgRulesetWithResponse(ctx, "acme", id, client.UpdateRuleset{BypassActors: &none,
		Enforcement: &evaluate}); r.StatusCode() != 200 {
		t.Fatalf("evaluate: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "an evaluated push", func() bool {
		if err := pushLocked(); err != nil {
			return false
		}
		var n int
		_ = su.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE event = 'ruleset.evaluated' AND actor_login = 'dave'
			AND detail->>'ref' = 'refs/heads/locked/x'`).Scan(&n)
		return n > 0
	})
}

// TestCreationRuleOverGit: with gitdb running Hagane's policy hook, a
// creation rule refuses only new refs and an update rule only moving
// existing ones. Without the hook (TestRulesetsOverGit) either refuses
// both.
func TestCreationRuleOverGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newStackOpts(t, stackOptions{hook: true})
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
	if r, _ := alice.SetCollaboratorWithResponse(ctx, "acme", "gadgets", "dave", client.SetCollaborator{Role: "write"}); r.StatusCode() != 200 {
		t.Fatalf("dave writes: %d %s", r.StatusCode(), r.Body)
	}
	waitFor(t, "a watcher", func() bool { return st.prov.Watchers() > 0 })
	push := func(branch, content string) error {
		_, err := g.PushAs(t, dave, "acme/gadgets", branch, map[string]string{"f": content})
		return err
	}
	waitFor(t, "dave's write", func() bool { return push("release/1", "1\n") == nil })

	rs, _ := alice.CreateOrgRulesetWithResponse(ctx, "acme", client.CreateRuleset{Name: "releases",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"release/*"}},
			RepositoryName: &client.PatternCondition{Include: []string{"~ALL"}}},
		Rules: []client.RulesetRule{{Type: client.Creation}}})
	if rs.StatusCode() != 201 {
		t.Fatalf("ruleset: %d %s", rs.StatusCode(), rs.Body)
	}
	err := push("release/2", "1\n")
	if err == nil || !strings.Contains(err.Error(), "ruleset releases") {
		t.Fatalf("dave creates release/2: %v", err)
	}
	if err := push("release/1", "2\n"); err != nil {
		t.Errorf("dave updates release/1: %v", err)
	}

	upd := []client.RulesetRule{{Type: client.Update}}
	if r, _ := alice.UpdateOrgRulesetWithResponse(ctx, "acme", rs.JSON201.Id, client.UpdateRuleset{Rules: &upd}); r.StatusCode() != 200 {
		t.Fatalf("update rule: %d %s", r.StatusCode(), r.Body)
	}
	if err := push("release/1", "3\n"); err == nil {
		t.Error("dave updates release/1 under an update rule")
	}
	if err := push("release/2", "1\n"); err != nil {
		t.Errorf("dave creates release/2 under an update rule: %v", err)
	}
}
