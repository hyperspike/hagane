package rules

import (
	"slices"
	"strings"
	"testing"
)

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
		RefInclude: []string{"~ALL"}, RefExclude: []string{"scratch/**"}, Rules: []string{UpdateRule}}
	agents := Ruleset{ID: "3", Name: "agents", Level: "enterprise", Target: "tag", Enforcement: "active",
		RefInclude: []string{"~ALL"}, RepoInclude: []string{"~ALL"}, Rules: []string{Agents}}
	sets := []Ruleset{protect, trial, agents}

	b, e := Check(sets, repo, "refs/heads/main", Delete, false)
	if len(b) != 1 || b[0].Rule != Deletion || len(e) != 0 {
		t.Fatalf("delete main: %+v %+v", b, e)
	}
	b, e = Check(sets, repo, "refs/heads/release/2", ForcePush, false)
	if len(b) != 1 || b[0].Rule != NonFastForward || len(e) != 0 {
		t.Fatalf("force release/2: %+v %+v", b, e)
	}
	b, e = Check(sets, repo, "refs/heads/release/2", Update, false)
	if len(b) != 0 || len(e) != 1 || e[0].Rule != UpdateRule {
		t.Fatalf("update release/2: %+v %+v", b, e)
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
		RefInclude: []string{"~ALL"}, Rules: []string{UpdateRule}}}, repo, "refs/heads/x", Write, false); len(e) != 0 {
		t.Fatalf("evaluate, bypassed: %+v", e)
	}
	// Creation and update are told apart, unless gitdb can't tell (Write),
	// when both refuse; Touch leaves them to the policy hook.
	locked := Ruleset{Name: "locked", Level: "repo", Target: "branch", Enforcement: "active",
		RefInclude: []string{"release/*"}, Rules: []string{Creation}}
	for _, c := range []struct {
		op   Op
		want int
	}{{Create, 1}, {Update, 0}, {Write, 1}, {Touch, 0}, {Delete, 0}} {
		if b, _ := Check([]Ruleset{locked}, repo, "refs/heads/release/9", c.op, false); len(b) != c.want {
			t.Errorf("creation rule, %s: %+v", c.op, b)
		}
	}
	if b, _ := Check([]Ruleset{agents}, repo, "refs/tags/v2", Touch, true); len(b) != 1 {
		t.Errorf("agents rule, touch: %+v", b)
	}
	if b, _ := Check(sets, repo, "refs/notes/x", Delete, true); len(b) != 0 {
		t.Fatalf("other refs: %+v", b)
	}
}

func TestPullRequestRule(t *testing.T) {
	pr := &PullRequestParams{RequiredApprovals: 1}
	sets := []Ruleset{{ID: "1", Name: "review", Level: "repo", Target: "branch", Enforcement: "active",
		RefInclude: []string{"~DEFAULT_BRANCH"}, Rules: []string{PullRequest}, PullRequest: pr}}
	repo := Repo{Name: "widgets", DefaultBranch: "main"}
	for op, refused := range map[Op]bool{Create: false, Update: true, Write: true, ForcePush: true, Delete: false, Merge: false} {
		if b, _ := Check(sets, repo, "refs/heads/main", op, false); (len(b) > 0) != refused {
			t.Errorf("%s: refused %v, want %v", op, len(b) > 0, refused)
		}
	}
	if b, _ := Check(sets, repo, "refs/heads/dev", Update, false); len(b) > 0 {
		t.Error("refused a branch the rule doesn't match")
	}
	if got := PullRequests(sets, repo, "refs/heads/main"); len(got) != 1 || got[0].Params.RequiredApprovals != 1 {
		t.Errorf("PullRequests %+v", got)
	}
	upd := []Ruleset{{ID: "2", Name: "frozen", Level: "repo", Target: "branch", Enforcement: "active",
		RefInclude: []string{"main"}, Rules: []string{UpdateRule}}}
	if b, _ := Check(upd, repo, "refs/heads/main", Merge, false); len(b) == 0 {
		t.Error("the update rule let a merge through")
	}
	// Stored rules: strings, and pull_request with parameters, both ways.
	raw := EncodeRules([]string{Deletion, PullRequest, RequiredStatusChecks}, Params{
		PullRequest: &PullRequestParams{RequiredApprovals: 2, CodeOwners: true}, StatusChecks: &StatusCheckParams{Contexts: []string{"ci"}, Strict: true}})
	types, ps := ParseRules(raw)
	p, c := ps.PullRequest, ps.StatusChecks
	if !slices.Equal(types, []string{Deletion, PullRequest, RequiredStatusChecks}) || p == nil || p.RequiredApprovals != 2 || !p.CodeOwners ||
		c == nil || !slices.Equal(c.Contexts, []string{"ci"}) || !c.Strict {
		t.Errorf("round trip %s: %v %+v %+v", raw, types, p, c)
	}
	// require_last_push_approval: round trip, and most restrictive wins.
	if _, ps := ParseRules(EncodeRules([]string{PullRequest}, Params{PullRequest: &PullRequestParams{LastPush: true}})); ps.PullRequest == nil ||
		!ps.PullRequest.LastPush {
		t.Errorf("last push round trip: %+v", ps.PullRequest)
	}
	if m := (PullRequestParams{RequiredApprovals: 2}).Merge(PullRequestParams{LastPush: true}); !m.LastPush || m.RequiredApprovals != 2 {
		t.Errorf("merge kept the less restrictive: %+v", m)
	}
	if m := (PullRequestParams{LastPush: true}).Merge(PullRequestParams{}); !m.LastPush {
		t.Errorf("merge dropped last push: %+v", m)
	}
	if types, ps := ParseRules([]byte(`["update","agents"]`)); !slices.Equal(types, []string{UpdateRule, Agents}) || ps.PullRequest != nil || ps.StatusChecks != nil {
		t.Errorf("legacy: %v %+v", types, ps)
	}
	// Required checks refuse no ref change: they block merges.
	chk := []Ruleset{{ID: "3", Name: "ci", Level: "repo", Target: "branch", Enforcement: "active", RefInclude: []string{"main"},
		Rules: []string{RequiredStatusChecks}, StatusChecks: &StatusCheckParams{Contexts: []string{"ci"}}}}
	for _, op := range []Op{Create, Update, Write, ForcePush, Delete, Merge} {
		if b, _ := Check(chk, repo, "refs/heads/main", op, false); len(b) > 0 {
			t.Errorf("required_status_checks refused %s", op)
		}
	}
	if got := PullRequests(chk, repo, "refs/heads/main"); len(got) != 1 || got[0].Checks == nil || got[0].Rule != RequiredStatusChecks {
		t.Errorf("PullRequests %+v", got)
	}
}

func TestCommitHits(t *testing.T) {
	repo := Repo{Name: "widgets", DefaultBranch: "main"}
	sets := []Ruleset{
		{ID: "1", Name: "linear", Level: "repo", Target: "branch", Enforcement: "active", RefInclude: []string{"main"},
			Rules: []string{RequiredLinearHistory}},
		{ID: "2", Name: "try", Level: "org", Target: "branch", Enforcement: "evaluate", RefInclude: []string{"~ALL"}, RepoInclude: []string{"~ALL"},
			Rules: []string{RequiredLinearHistory, Deletion}},
	}
	b, e := CommitHits(sets, repo, "refs/heads/main", false)
	if len(b) != 1 || b[0].RulesetID != "1" || len(e) != 1 || e[0].RulesetID != "2" {
		t.Fatalf("main: %+v %+v", b, e)
	}
	if b, e := CommitHits(sets, repo, "refs/heads/dev", false); len(b) != 0 || len(e) != 1 {
		t.Fatalf("dev: %+v %+v", b, e)
	}
	// It refuses no ref change by itself.
	for _, op := range []Op{Create, Update, Write, ForcePush, Merge} {
		if b, _ := Check(sets[:1], repo, "refs/heads/main", op, false); len(b) > 0 {
			t.Errorf("refused %s", op)
		}
	}
	sets[0].Bypassed = true
	if _, ok := LinearHistory(sets, repo, "refs/heads/main", false); ok {
		t.Error("a bypass actor's merge is held to it")
	}
	if _, ok := LinearHistory(sets, repo, "refs/heads/main", true); !ok {
		t.Error("an agent isn't a bypass actor")
	}
}

func TestAgentBranch(t *testing.T) {
	for _, c := range []struct {
		ref         string
		op          Op
		kind, login string
		refused     bool
	}{
		{"refs/heads/agent/a/1", Create, "agent", "a", false},
		{"refs/heads/agent/A/1", Update, "agent", "a", false},
		{"refs/heads/agent/a", Write, "agent", "a", false},
		{"refs/heads/agent/a/1", Create, "agent", "b", true},
		{"refs/heads/agent/a/1", Update, "user", "a", true},
		{"refs/heads/agent/a/1", ForcePush, "", "", true},
		{"refs/heads/agent/a/1", Delete, "user", "bob", false},
		{"refs/heads/agents/a", Create, "user", "bob", false},
		{"refs/heads/main", Create, "agent", "b", false},
	} {
		if got := AgentBranch(c.ref, c.op, c.kind, c.login, true) != ""; got != c.refused {
			t.Errorf("%s %s by %s %s: refused %v", c.op, c.ref, c.kind, c.login, got)
		}
	}
	if AgentBranch("refs/heads/agent/a/1", Create, "user", "bob", false) != "" {
		t.Error("a branch named agent/... that no task has is refused")
	}
}

func TestRequiredEvidenceRule(t *testing.T) {
	t.Parallel()
	ev := &EvidenceParams{Evidence: []EvidenceRequirement{{Name: "Agent review", Signed: true,
		Writers: []EvidenceWriter{{Kind: WriterAgent, Name: "reviewer"}}}}}
	sets := []Ruleset{
		{ID: "1", Name: "evidence", Level: "repo", Target: "branch", Enforcement: "active", RefInclude: []string{"main"},
			Rules: []string{RequiredEvidence}, Evidence: ev},
		{ID: "2", Name: "trying", Level: "org", Target: "branch", Enforcement: "evaluate", RefInclude: []string{"~ALL"},
			RepoInclude: []string{"~ALL"}, Rules: []string{RequiredEvidence}, Evidence: ev, Bypassed: true},
	}
	repo := Repo{Name: "widgets", DefaultBranch: "main"}
	// It refuses no ref change: it blocks merges.
	for _, op := range []Op{Create, Update, Write, ForcePush, Delete, Merge} {
		if b, _ := Check(sets, repo, "refs/heads/main", op, false); len(b) > 0 {
			t.Errorf("required_evidence refused %s", op)
		}
	}
	got := EvidenceRules(sets, repo, "refs/heads/main")
	if len(got) != 2 || got[0].Evaluate || got[0].Bypassed || !got[1].Evaluate || !got[1].Bypassed || got[0].Rule != RequiredEvidence {
		t.Fatalf("EvidenceRules %+v", got)
	}
	if got := EvidenceRules(sets, repo, "refs/heads/dev"); len(got) != 1 || got[0].RulesetID != "2" {
		t.Errorf("on dev: %+v", got)
	}
	// Stored, both ways.
	types, ps := ParseRules(EncodeRules([]string{RequiredEvidence}, Params{Evidence: ev}))
	if !slices.Equal(types, []string{RequiredEvidence}) || ps.Evidence == nil || len(ps.Evidence.Evidence) != 1 ||
		ps.Evidence.Evidence[0].Name != "Agent review" || !ps.Evidence.Evidence[0].Signed ||
		!slices.Equal(ps.Evidence.Evidence[0].Writers, []EvidenceWriter{{Kind: WriterAgent, Name: "reviewer"}}) {
		t.Errorf("round trip: %v %+v", types, ps.Evidence)
	}
	// One ruleset's two rules naming a piece twice: one piece, either's
	// writers, signed if either says so.
	m := EvidenceParams{Evidence: []EvidenceRequirement{{Name: "Test evidence", Writers: []EvidenceWriter{{Kind: WriterTeam, Name: "qa"}}}}}.
		Merge(EvidenceParams{Evidence: []EvidenceRequirement{
			{Name: "test EVIDENCE", Signed: true, Writers: []EvidenceWriter{{Kind: WriterTeam, Name: "QA"}, {Kind: WriterBot, Name: "ci"}}},
			{Name: "Plan", Writers: []EvidenceWriter{{Kind: WriterUser, Name: "alice"}}}}})
	if len(m.Evidence) != 2 || !m.Evidence[0].Signed || len(m.Evidence[0].Writers) != 2 || m.Evidence[1].Name != "Plan" {
		t.Errorf("merge: %+v", m)
	}
}

// TestStatusCheckSource (#28): a context in the shape of an Actions job's
// is Actions' unless set otherwise, and merging keeps Actions' if either
// rule has it.
func TestStatusCheckSource(t *testing.T) {
	t.Parallel()
	for c, want := range map[string]string{
		"CI / test (pull_request)": SourceActions, "CI / test (1.24) (push)": SourceActions, "ci": SourceAny,
		"ci/build": SourceAny, "CI / test": SourceAny, "buildkite/pipeline (pr)": SourceAny,
		"CI / " + strings.Repeat("x", 250): SourceActions, // cut at 255, losing its event
	} {
		if got := DefaultSource(c); got != want {
			t.Errorf("%q: %s, want %s", c, got, want)
		}
	}
	const job = "CI / test (push)"
	anyJob := StatusCheckParams{Contexts: []string{job, "ci"}, Sources: map[string]string{job: SourceAny}}
	if anyJob.Source(job) != SourceAny || anyJob.Source("ci") != SourceAny {
		t.Fatalf("set sources: %s, %s", anyJob.Source(job), anyJob.Source("ci"))
	}
	if m := anyJob.Merge(StatusCheckParams{Contexts: []string{job}}); m.Source(job) != SourceActions {
		t.Fatalf("merged with a default: %s", m.Source(job))
	}
	if anyJob.Source(job) != SourceAny {
		t.Fatal("Merge changed its receiver's sources")
	}
	if m := (StatusCheckParams{Contexts: []string{"ci"}}).Merge(anyJob); m.Source(job) != SourceAny {
		t.Fatalf("a context merged in kept its source: %s", m.Source(job))
	}
	_, ps := ParseRules(EncodeRules([]string{RequiredStatusChecks}, Params{StatusChecks: &anyJob}))
	if ps.StatusChecks == nil || ps.StatusChecks.Source(job) != SourceAny {
		t.Fatalf("stored %+v", ps.StatusChecks)
	}
}
