package codegraph

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestParseRule(t *testing.T) {
	for _, tc := range []struct {
		line string
		want Rule
		skip bool
	}{
		{line: "", skip: true},
		{line: "   # only a comment", skip: true},
		{line: "forbid a/** -> b   # the engine has no transport",
			want: Rule{Kind: RuleForbid, From: []string{"a/**"}, To: []string{"b"}, Reason: "the engine has no transport"}},
		{line: "forbid direct a -> b c", want: Rule{Kind: RuleForbidDirect, From: []string{"a"}, To: []string{"b", "c"}}},
		{line: "allow dep:go:x/* <- a b", want: Rule{Kind: RuleAllow, From: []string{"a", "b"}, To: []string{"dep:go:x/*"}}},
		{line: "acyclic internal/** with tests", want: Rule{Kind: RuleAcyclic, From: []string{"internal/**"}, WithTests: true}},
		// A # inside a pattern is not a comment.
		{line: "forbid a#b -> c", want: Rule{Kind: RuleForbid, From: []string{"a#b"}, To: []string{"c"}}},
		{line: "forbid a b", want: Rule{Error: "forbid needs"}},
		{line: "forbid a -> b -> c", want: Rule{Error: "forbid needs"}},
		{line: "allow a", want: Rule{Error: "allow needs"}},
		{line: "acyclic", want: Rule{Error: "acyclic needs"}},
		{line: "require a", want: Rule{Error: "unknown rule kind"}},
		{line: "forbid a** -> b", want: Rule{Error: "whole path segment"}},
		{line: "forbid [a -> b", want: Rule{Error: "syntax error"}},
	} {
		got, ok := ParseRule(3, tc.line)
		if ok == tc.skip {
			t.Errorf("%q: ok = %v", tc.line, ok)
			continue
		}
		if tc.skip {
			continue
		}
		if tc.want.Error != "" {
			if !strings.Contains(got.Error, tc.want.Error) {
				t.Errorf("%q: error %q, want it to contain %q", tc.line, got.Error, tc.want.Error)
			}
			continue
		}
		if got.Error != "" || got.Line != 3 || got.Kind != tc.want.Kind || !slices.Equal(got.From, tc.want.From) ||
			!slices.Equal(got.To, tc.want.To) || got.WithTests != tc.want.WithTests || got.Reason != tc.want.Reason {
			t.Errorf("%q: got %+v, want %+v", tc.line, got, tc.want)
		}
	}
}

func TestMatchModule(t *testing.T) {
	for _, tc := range []struct {
		pattern, key string
		want         bool
	}{
		{"internal/**", "internal/memory", true},
		{"internal/**", "internal/a/b", true},
		{"internal/**", "cmd/x", false},
		{"internal/*", "internal/a/b", false},
		{"**/db", "internal/postgres/db", true},
		{"dep:go:github.com/modelcontextprotocol/*", "dep:go:github.com/modelcontextprotocol/go-sdk", true},
		{"dep:go:github.com/modelcontextprotocol/*", "dep:go:github.com/other/go-sdk", false},
		{"web/src/*.ts", "web/src/app.ts", true},
	} {
		if got := MatchModule(tc.pattern, tc.key); got != tc.want {
			t.Errorf("MatchModule(%q, %q) = %v", tc.pattern, tc.key, got)
		}
	}
}

// ruleGraph: api -> svc -> db; cmd -> db; svc <-> util; test code in api
// imports db directly.
func ruleGraph() ModuleGraph {
	return ModuleGraph{Modules: []string{"lonely"}, Edges: []ModuleEdge{
		{From: "api", To: "svc", File: "api/a.go", Line: 3},
		{From: "svc", To: "db", File: "svc/s.go", Line: 4},
		{From: "svc", To: "db", File: "svc/a.go", Line: 9}, // the first file stands for the pair
		{From: "cmd", To: "db", File: "cmd/main.go", Line: 5},
		{From: "svc", To: "util", File: "svc/s.go", Line: 5},
		{From: "util", To: "svc", File: "util/u.go", Line: 2},
		{From: "api", To: "db", File: "api/a_test.go", Line: 7, Test: true},
		{From: "svc", To: "dep:go:example.com/orm", File: "svc/s.go", Line: 6},
	}}
}

func check(t *testing.T, line string, baseline map[string]bool) RuleResult {
	t.Helper()
	r, ok := ParseRule(1, line)
	if !ok {
		t.Fatalf("%q did not parse", line)
	}
	return CheckRules([]Rule{r}, ruleGraph(), baseline, 0)[0]
}

func TestCheckRules(t *testing.T) {
	t.Run("forbid transitive", func(t *testing.T) {
		res := check(t, "forbid api -> db", nil)
		if res.Status != RuleViolated || res.Total != 1 {
			t.Fatalf("got %+v", res)
		}
		v := res.Violations[0]
		if v.From != "api" || v.To != "db" || len(v.Path) != 2 || v.Path[1].File != "svc/a.go" || v.Path[1].Line != 9 {
			t.Errorf("violation %+v: want api -> svc -> db through svc/a.go:9", v)
		}
	})
	t.Run("forbid direct", func(t *testing.T) {
		if res := check(t, "forbid direct api -> db", nil); res.Status != RuleHolds {
			t.Errorf("only test code imports db directly; got %+v", res)
		}
		if res := check(t, "forbid direct api -> db with tests", nil); res.Status != RuleViolated {
			t.Errorf("with tests, api/a_test.go imports db; got %+v", res)
		}
	})
	t.Run("forbid holds", func(t *testing.T) {
		if res := check(t, "forbid db -> api", nil); res.Status != RuleHolds || len(res.Violations) != 0 {
			t.Errorf("got %+v", res)
		}
	})
	t.Run("forbid dependency", func(t *testing.T) {
		res := check(t, "forbid api -> dep:go:example.com/*", nil)
		if res.Status != RuleViolated || res.Violations[0].To != "dep:go:example.com/orm" {
			t.Errorf("got %+v", res)
		}
	})
	t.Run("allow", func(t *testing.T) {
		res := check(t, "allow db <- svc", nil)
		if res.Status != RuleViolated || res.Total != 1 || res.Violations[0].From != "cmd" {
			t.Errorf("only cmd imports db besides svc; got %+v", res)
		}
	})
	t.Run("acyclic", func(t *testing.T) {
		res := check(t, "acyclic *", nil)
		if res.Status != RuleViolated || res.Total != 1 || !slices.Equal(res.Violations[0].Members, []string{"svc", "util"}) {
			t.Errorf("got %+v", res)
		}
		if res := check(t, "acyclic api db", nil); res.Status != RuleHolds {
			t.Errorf("no cycle among api and db; got %+v", res)
		}
	})
	t.Run("unmatched pattern is invalid", func(t *testing.T) {
		res := check(t, "forbid apii -> db", nil)
		if res.Status != RuleInvalid || !strings.Contains(res.Error, `"apii" matches no module`) {
			t.Errorf("got %+v", res)
		}
		// A module without imports still counts as existing.
		if res := check(t, "forbid lonely -> db", nil); res.Status != RuleHolds {
			t.Errorf("got %+v", res)
		}
	})
	t.Run("parse error is invalid", func(t *testing.T) {
		if res := check(t, "nonsense here", nil); res.Status != RuleInvalid {
			t.Errorf("got %+v", res)
		}
	})
}

func TestRuleBaseline(t *testing.T) {
	rules := ParseRules("allow db <- svc # only the service layer\nforbid api -> db\n")
	old := ruleGraph()
	old.Edges = slices.DeleteFunc(old.Edges, func(e ModuleEdge) bool { return e.From == "api" })
	base := ViolationKeys(rules, old)
	if len(base) != 1 {
		t.Fatalf("baseline keys %v: want cmd -> db only", base)
	}
	res := CheckRules(rules, ruleGraph(), base, 0)
	sum := Summarize(res)
	if sum.Violated != 2 || sum.New != 1 || !sum.Failing() {
		t.Fatalf("summary %+v: want two violated rules, one new violation", sum)
	}
	if !res[0].Violations[0].InBaseline || res[0].New != 0 {
		t.Errorf("cmd -> db is in the baseline: %+v", res[0])
	}
	if res[1].New != 1 || res[1].Violations[0].InBaseline {
		t.Errorf("api -> db is new: %+v", res[1])
	}
	// The rule's identity ignores its line and reason.
	moved := ParseRules("\n\nallow db <- svc # reworded\n")
	if moved[0].ID() != rules[0].ID() {
		t.Errorf("ID changed with line and reason: %q vs %q", moved[0].ID(), rules[0].ID())
	}
	if s := Summarize(CheckRules(rules[:1], ruleGraph(), base, 0)); s.Failing() {
		t.Errorf("only baseline violations should not fail: %+v", s)
	}
	if s := Summarize(CheckRules(ParseRules("bogus"), ruleGraph(), base, 0)); !s.Failing() {
		t.Errorf("an invalid rule should fail: %+v", s)
	}
}

func TestCheckRulesLimitKeepsNewFirst(t *testing.T) {
	rules := ParseRules("allow db <- svc\n") // cmd -> db violates
	g := ruleGraph()
	g.Edges = append(g.Edges, ModuleEdge{From: "api", To: "db", File: "api/b.go", Line: 1})
	base := map[string]bool{rules[0].ID() + "|api>db": true}
	res := CheckRules(rules, g, base, 1)[0]
	if res.Total != 2 || len(res.Violations) != 1 || res.Violations[0].From != "cmd" || res.New != 1 {
		t.Errorf("got %+v: want the new cmd -> db listed first", res)
	}
}

func TestModuleGraphFromFiles(t *testing.T) {
	files := []File{
		{Path: "go.mod", Language: "gomod", Nodes: []Node{{Key: "go.mod", Kind: "file"}, {Key: "go.mod::m", Kind: "module", Attrs: map[string]any{"manifest": true}}},
			Edges: []Edge{{Src: "go.mod::m", Dst: "dep:go:x", Kind: "imports"}}},
		{Path: "a/a.go", Language: "go", Nodes: []Node{{Key: "a/a.go", Kind: "file"}, {Key: "a", Kind: "package"}},
			Edges: []Edge{{Src: "a", Dst: "a/a.go", Kind: "contains"}, {Src: "a/a.go", Dst: "b", Kind: "imports", Line: 3}}},
		{Path: "a/a_test.go", Language: "go", Nodes: []Node{{Key: "a/a_test.go", Kind: "file", Attrs: map[string]any{"test": true}}},
			Edges: []Edge{{Src: "a/a_test.go", Dst: "c", Kind: "imports", Line: 4}}},
		{Path: "b/b.go", Language: "go", Nodes: []Node{{Key: "b/b.go", Kind: "file"}, {Key: "b", Kind: "package"}},
			Edges: []Edge{{Src: "b", Dst: "b/b.go", Kind: "contains"}}},
	}
	g := ModuleGraphFromFiles(files)
	if !slices.Equal(g.Modules, []string{"a", "b"}) {
		t.Errorf("modules %v", g.Modules)
	}
	want := []ModuleEdge{{From: "a", To: "b", File: "a/a.go", Line: 3}, {From: "a/a_test.go", To: "c", File: "a/a_test.go", Line: 4, Test: true}}
	if !slices.Equal(g.Edges, want) {
		t.Errorf("edges %+v, want %+v (go.mod's declaration left out)", g.Edges, want)
	}
}

func TestRulesFromFiles(t *testing.T) {
	files := []File{{Path: RulesPath, Nodes: []Node{
		{Key: RulesPath, Kind: "file"},
		{Key: RulesPath + "::L10", Kind: RuleKind, StartLine: 10, Signature: "acyclic x # ten"},
		{Key: RulesPath + "::L2", Kind: RuleKind, StartLine: 2, Signature: "forbid a -> b"},
	}}}
	rs := RulesFromFiles(files)
	if len(rs) != 2 || rs[0].Line != 2 || rs[1].Line != 10 || rs[1].Reason != "ten" {
		t.Errorf("got %+v", rs)
	}
}

func TestComponents(t *testing.T) {
	const decl = "component web api\ncomponent core svc util\ncomponent store db\n"
	run := func(text string) []RuleResult {
		t.Helper()
		return CheckRules(ParseRules(text), ruleGraph(), nil, 0)
	}
	t.Run("declared and allowed", func(t *testing.T) {
		// depends before the components it names still counts.
		for _, r := range run("depends core -> store\n" + decl + "depends web -> core\n") {
			if r.Status != RuleHolds {
				t.Errorf("line %d %q: %+v", r.Line, r.Text, r)
			}
		}
	})
	t.Run("drift", func(t *testing.T) {
		rs := run(decl + "depends web -> core\n")
		core := rs[1]
		if core.Status != RuleViolated || core.Total != 1 {
			t.Fatalf("core: %+v", core)
		}
		v := core.Violations[0]
		if v.From != "svc" || v.To != "db" || v.Path[0].File != "svc/a.go" || !strings.Contains(v.Why, "depends core -> store") {
			t.Errorf("violation %+v", v)
		}
		if rs[0].Status != RuleHolds {
			t.Errorf("web's test import of db is left out: %+v", rs[0])
		}
	})
	t.Run("with tests", func(t *testing.T) {
		rs := run("component web api with tests\ncomponent core svc util\ncomponent store db\ndepends web -> core\ndepends core -> store\n")
		if rs[0].Status != RuleViolated || rs[0].Violations[0].To != "db" {
			t.Errorf("web: %+v", rs[0])
		}
	})
	t.Run("module claimed twice", func(t *testing.T) {
		rs := run(decl + "component edge api cmd\ndepends web -> core\ndepends core -> store\n")
		edge := rs[3]
		// api is web's; cmd is edge's, and edge may not import store.
		if edge.Status != RuleViolated || edge.Total != 2 || edge.Violations[0].From != "api" || !strings.Contains(edge.Violations[0].Why, "component web") {
			t.Errorf("edge: %+v", edge)
		}
	})
	t.Run("invalid", func(t *testing.T) {
		rs := run(decl + "component web cmd\ndepends web -> nowhere\ncomponent x\ncomponent a/b c\ndepends a b -> c\ndepends a -> b with tests\n")
		for i, want := range []string{"already declared on line 1", `no component "nowhere"`, "needs a name", "component name", "depends needs", "no 'with tests'"} {
			if r := rs[3+i]; r.Status != RuleInvalid || !strings.Contains(r.Error, want) {
				t.Errorf("line %d %q: %+v, want error containing %q", r.Line, r.Text, r, want)
			}
		}
	})
	t.Run("unmapped", func(t *testing.T) {
		// cmd imports db, which store holds; lonely imports nothing.
		if got := Unmapped(ParseRules(decl), ruleGraph()); !slices.Equal(got, []string{"cmd"}) {
			t.Errorf("unmapped %v", got)
		}
		if got := Unmapped(ParseRules("forbid api -> db\n"), ruleGraph()); got != nil {
			t.Errorf("no components, unmapped %v", got)
		}
	})
	t.Run("keys survive moves", func(t *testing.T) {
		a := ViolationKeys(ParseRules(decl), ruleGraph())
		b := ViolationKeys(ParseRules("\n# moved\n"+decl), ruleGraph())
		if len(a) == 0 || !maps.Equal(a, b) {
			t.Errorf("keys %v vs %v", a, b)
		}
	})
}

// RulesForModule lists the rules naming a module, with only the
// violations that involve it.
func TestRulesForModule(t *testing.T) {
	rules := ParseRules("forbid api -> db\nacyclic *\nforbid cmd -> api\nforbid nope -> \nallow db <- svc\n")
	g := ruleGraph()
	g.Units = map[string]string{"api/a.go": "api"}
	summarize := func(rs []NodeRule) []string {
		var out []string
		for _, r := range rs {
			out = append(out, fmt.Sprintf("%s %s %d", r.Text, r.Status, r.Involving))
		}
		return out
	}
	for _, c := range []struct {
		key  string
		want []string
	}{
		// api: both forbid rules name it; acyclic * matches it, but api is
		// in no cycle.
		{"api", []string{"forbid api -> db violated 1", "acyclic * violated 0", "forbid cmd -> api holds 0"}},
		// An allow rule names only svc and db, but cmd breaks it.
		{"cmd", []string{"acyclic * violated 0", "forbid cmd -> api holds 0", "allow db <- svc violated 1"}},
		// A file stands for its package.
		{"api/a.go", []string{"forbid api -> db violated 1", "acyclic * violated 0", "forbid cmd -> api holds 0"}},
		// util is in the svc-util cycle.
		{"util", []string{"acyclic * violated 1"}},
		// svc is a hop on api's chain to db, in the cycle, and the module
		// the allow rule allows.
		{"svc", []string{"forbid api -> db violated 1", "acyclic * violated 1", "allow db <- svc violated 0"}},
	} {
		if got := summarize(RulesForModule(rules, g, c.key)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.key, got, c.want)
		}
	}
}
