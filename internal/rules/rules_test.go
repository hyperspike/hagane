package rules

import "testing"

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		p, n string
		ok   bool
	}{
		{"main", "main", true},
		{"main", "mainx", false},
		{"release/*", "release/1.0", true},
		{"release/*", "release/1.0/hotfix", false},
		{"release/**", "release/1.0/hotfix", true},
		{"**", "a/b/c", true},
		{"*", "a/b", false},
		{"feat-?", "feat-1", true},
		{"feat-?", "feat-/", false},
		{"**/x", "a/b/x", true},
		{"*-wip", "my-wip", true},
	} {
		if got := Match(c.p, c.n); got != c.ok {
			t.Errorf("Match(%q, %q) = %v", c.p, c.n, got)
		}
	}
}

func TestCheck(t *testing.T) {
	repo := Repo{Name: "Widgets", DefaultBranch: "main"}
	protect := Ruleset{ID: "1", Name: "protect", Level: "org", Target: "branch", Enforcement: "active",
		RefInclude: []string{"~DEFAULT_BRANCH", "release/*"}, RepoInclude: []string{"widg*"},
		Rules: []string{Deletion, NonFastForward}}
	trial := Ruleset{ID: "2", Name: "trial", Level: "repo", Target: "branch", Enforcement: "evaluate",
		RefInclude: []string{"~ALL"}, RefExclude: []string{"scratch/**"}, Rules: []string{Update}}
	agents := Ruleset{ID: "3", Name: "agents", Level: "enterprise", Target: "tag", Enforcement: "active",
		RefInclude: []string{"~ALL"}, RepoInclude: []string{"~ALL"}, Rules: []string{Agents}}
	sets := []Ruleset{protect, trial, agents}

	b, e := Check(sets, repo, "refs/heads/main", Delete, false)
	if len(b) != 1 || b[0].Rule != Deletion || len(e) != 0 {
		t.Fatalf("delete main: %+v %+v", b, e)
	}
	b, e = Check(sets, repo, "refs/heads/release/2", ForcePush, false)
	if len(b) != 1 || b[0].Rule != NonFastForward || len(e) != 1 || e[0].Rule != Update {
		t.Fatalf("force release/2: %+v %+v", b, e)
	}
	b, e = Check(sets, repo, "refs/heads/scratch/a/b", Write, false)
	if len(b) != 0 || len(e) != 0 {
		t.Fatalf("write scratch: %+v %+v", b, e)
	}
	b, _ = Check(sets, Repo{Name: "site", DefaultBranch: "main"}, "refs/heads/main", Delete, false)
	if len(b) != 0 {
		t.Fatalf("another repo: %+v", b)
	}
	b, _ = Check(sets, repo, "refs/tags/v1", Write, true)
	if len(b) != 1 || b[0].Rule != Agents {
		t.Fatalf("agent tags: %+v", b)
	}
	b, _ = Check(sets, repo, "refs/tags/v1", Write, false)
	if len(b) != 0 {
		t.Fatalf("human tags: %+v", b)
	}

	// A bypass actor is exempt from that ruleset alone; an agent never is.
	protect.Bypassed = true
	b, _ = Check([]Ruleset{protect, agents}, repo, "refs/heads/main", Delete, false)
	if len(b) != 0 {
		t.Fatalf("bypassed: %+v", b)
	}
	b, _ = Check([]Ruleset{protect}, repo, "refs/heads/main", Delete, true)
	if len(b) != 1 {
		t.Fatalf("agent bypassing: %+v", b)
	}
	if _, e = Check([]Ruleset{{Name: "x", Level: "repo", Target: "branch", Enforcement: "evaluate", Bypassed: true,
		RefInclude: []string{"~ALL"}, Rules: []string{Update}}}, repo, "refs/heads/x", Write, false); len(e) != 0 {
		t.Fatalf("evaluate, bypassed: %+v", e)
	}
	if b, _ := Check(sets, repo, "refs/notes/x", Delete, true); len(b) != 0 {
		t.Fatalf("other refs: %+v", b)
	}
}
