package server_test

import (
	"crypto/sha256"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signals"
)

// TestPushAndProbeRules: what the rules slice 3 left out read is
// recorded, and raises their findings. Bob's push adds widgets' first
// workflow (workflow-first-write) and moves a release tag off main
// (release-tag-moved); the policy hook refuses his push of a live token
// (leaked-token-push, about that token); and he is told "not found" for
// repos and a user (enumeration, tuned down to 3).
func TestPushAndProbeRules(t *testing.T) {
	t.Parallel()
	h := newSignalsHarness(t)
	srv, git := h.srv.Server, h.srv.Git
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	W := fixture.RepoWidgets
	for _, q := range []string{`UPDATE principals SET gitdb_id = 42 WHERE id = '` + fixture.Bob + `'`,
		`UPDATE repos SET gitdb_id = 7 WHERE id = '` + W + `'`} {
		if _, err := h.srv.DB.Super.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO gitdb_cursors VALUES ('signals.detect', $1, now())`,
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)+"/0"); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	drain := func() {
		t.Helper()
		if err := srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if err := srv.FlushSignals(ctx); err != nil {
			t.Fatal(err)
		}
	}
	drain() // from now on

	mode := client.SecurityRuleNotify
	u, err := alice.UpdateEnterpriseSecurityRuleWithResponse(ctx, "acme", "enumeration", nil,
		client.UpdateSecurityRule{Mode: &mode, Thresholds: &[]int{3}})
	want(t, "tune enumeration", u, err, 200)

	// A workflow, and a tag moved from main's commit to one main hasn't.
	released := git.Tip(W, "main")
	git.TagAs(W, "v1.0", released, 42)
	git.PushAs(W, "main", "CI", map[string]string{".github/workflows/ci.yml": "on: push\njobs: {}\n", "README.md": "hi\n"}, 42)
	git.PushAs(W, "main", "Docs", map[string]string{"docs/x.md": "x\n"}, 42) // no workflow: nothing
	side := git.PushAs(W, "feature/x", "Elsewhere", map[string]string{"x.go": "package x\n"}, 42)
	git.TagAs(W, "v1.0", side, 42)
	drain()

	// The hook's refusal of a live token.
	hash := sha256.Sum256([]byte(fixture.TokenBob))
	var bobTok uuid.UUID
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT id FROM credentials WHERE secret_hash = $1`, hash[:]).Scan(&bobTok); err != nil {
		t.Fatal(err)
	}
	if err := srv.RecordLeakedTokens(ctx, server.LeakedPush{Repo: 7, Pusher: 42, Ref: "refs/heads/main",
		Tokens: []server.LeakedToken{{Hash: hash, Path: ".env", Line: 2, Redacted: "hguser_…-bob"}, {Hash: sha256.Sum256([]byte("dead")), Path: "x"}}}); err != nil {
		t.Fatal(err)
	}

	// Probes: two hidden repos and a user who isn't there.
	for _, name := range []string{"nope-1", "nope-2"} {
		r, err := bob.GetRepositoryWithResponse(ctx, "acme", name)
		want(t, "a repo there isn't", r, err, 404)
	}
	r, err := bob.GetUserWithResponse(ctx, "nobody-here")
	want(t, "a user there isn't", r, err, 404)
	if err := srv.FlushSignals(ctx); err != nil {
		t.Fatal(err)
	}

	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	l, err := alice.ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", nil)
	want(t, "findings", l, err, 200)
	got := map[string]client.SecurityFinding{}
	for _, f := range l.JSON200.Items {
		if _, dup := got[f.Rule]; dup {
			t.Fatalf("two %s findings: %+v", f.Rule, l.JSON200.Items)
		}
		got[f.Rule] = f
	}
	ids := slices.Sorted(func(yield func(string) bool) {
		for k := range got {
			if !yield(k) {
				return
			}
		}
	})
	if !slices.Equal(ids, []string{"enumeration", "leaked-token-push", "release-tag-moved", "workflow-first-write"}) {
		t.Fatalf("findings %v: %+v", ids, l.JSON200.Items)
	}
	wf := got["workflow-first-write"]
	if wf.Actor != "bob" || wf.Org != "acme" || wf.Mode != "notify" || wf.Evidence.Summary["value"] != "acme/widgets" ||
		wf.Evidence.Summary["path"] != ".github/workflows/ci.yml" || wf.Evidence.Summary["via"] != "git" {
		t.Fatalf("workflow-first-write %+v", wf)
	}
	tag := got["release-tag-moved"]
	if tag.Actor != "bob" || tag.Evidence.Summary["ref"] != "refs/tags/v1.0" || tag.Evidence.Summary["before"] != released ||
		tag.Evidence.Summary["after"] != side {
		t.Fatalf("release-tag-moved %+v", tag)
	}
	leak := got["leaked-token-push"]
	if leak.Actor != "bob" || leak.CredentialId != bobTok.String() || leak.Mode != "notify" || leak.Response != "notified" ||
		leak.Evidence.Summary["path"] != ".env" || leak.Evidence.Summary["token"] != "hguser_…-bob" || leak.Count != 1 ||
		leak.RuleName == nil || *leak.RuleName != "Token pushed" {
		t.Fatalf("leaked-token-push %+v", leak)
	}
	enum := got["enumeration"]
	values, _ := enum.Evidence.Summary["values"].([]any)
	if enum.Actor != "bob" || enum.Count != 3 || !slices.Contains(values, any("user:nobody-here")) || !slices.Contains(values, any("repo:acme/nope-1")) {
		t.Fatalf("enumeration %+v", enum)
	}

	// The second workflow push of bob's in widgets is no first.
	git.PushAs(W, "main", "CI 2", map[string]string{".github/workflows/ci.yml": "on: [push]\njobs: {}\n"}, 42)
	drain()
	sigs, err := h.srv.Signals.List(ctx, signals.Query{EnterpriseID: uuid.MustParse(fixture.EnterpriseAcme), Classes: []string{signals.WorkflowChanged}})
	if err != nil || len(sigs) != 2 {
		t.Fatalf("workflow signals %d %v", len(sigs), err)
	}
	if err := srv.DetectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	l, err = alice.ListEnterpriseSecurityFindingsWithResponse(ctx, "acme", &client.ListEnterpriseSecurityFindingsParams{Rule: ptr("workflow-first-write")})
	want(t, "findings again", l, err, 200)
	if len(l.JSON200.Items) != 1 {
		t.Fatalf("workflow-first-write again: %+v", l.JSON200.Items)
	}

	// The rules list the new built-ins in notify, workflow-spray by blob.
	rl, err := alice.ListEnterpriseSecurityRulesWithResponse(ctx, "acme")
	want(t, "rules", rl, err, 200)
	seen := 0
	for _, r := range rl.JSON200.Items {
		switch r.Id {
		case "workflow-first-write", "workflow-spray", "release-tag-moved", "release-tag-burst", "leaked-token-push", "enumeration":
			seen++
			if r.Mode != client.SecurityRuleNotify {
				t.Errorf("%s in %s", r.Id, r.Mode)
			}
			if r.Id == "workflow-spray" && (len(r.Limits) != 1 || r.Limits[0].By == nil || *r.Limits[0].By != "blob" || r.RecommendedMode != client.SecurityRuleEnforce) {
				t.Errorf("workflow-spray %+v", r)
			}
		}
	}
	if seen != 6 {
		t.Fatalf("new built-ins listed: %d", seen)
	}
}
