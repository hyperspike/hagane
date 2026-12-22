package codegraph

import (
	"fmt"
	"slices"
	"testing"
)

// diffGraphs: the base has api -> svc -> db and svc -> old; the head drops
// svc -> old (and the old module), adds api -> db directly and a new
// module cache imported by svc, and keeps test code importing db.
func diffGraphs() (base, head ModuleGraph) {
	base = ModuleGraph{
		Modules: []string{"api", "svc", "db", "old"},
		Units:   map[string]string{"api/a.go": "api", "svc/s.go": "svc", "db/d.go": "db", "old/o.go": "old"},
		Edges: []ModuleEdge{
			{From: "api", To: "svc", File: "api/a.go", Line: 3},
			{From: "svc", To: "db", File: "svc/s.go", Line: 4},
			{From: "svc", To: "old", File: "svc/s.go", Line: 5},
		},
	}
	head = ModuleGraph{
		Modules: []string{"api", "svc", "db", "cache"},
		Units:   map[string]string{"api/a.go": "api", "svc/s.go": "svc", "db/d.go": "db", "cache/c.go": "cache"},
		Edges: []ModuleEdge{
			{From: "api", To: "svc", File: "api/a.go", Line: 3},
			{From: "api", To: "db", File: "api/a.go", Line: 9},
			{From: "api", To: "db", File: "api/a.go", Line: 4}, // the first line stands for the pair
			{From: "svc", To: "db", File: "svc/s.go", Line: 4},
			{From: "svc", To: "cache", File: "svc/s.go", Line: 6},
			{From: "svc", To: "dep:go:example.com/redis", File: "svc/s.go", Line: 7},
			{From: "db", To: "api", File: "db/d_test.go", Line: 2, Test: true}, // tests are left out
		},
	}
	return base, head
}

func parseRules(t *testing.T, lines ...string) []Rule {
	t.Helper()
	var out []Rule
	for i, l := range lines {
		r, ok := ParseRule(i+1, l)
		if !ok {
			t.Fatalf("%q did not parse", l)
		}
		out = append(out, r)
	}
	return out
}

func TestDiffModuleGraphs(t *testing.T) {
	base, head := diffGraphs()
	changed := []FileDiff{
		{File: "api/a.go", Added: 2, Changed: 1},
		{File: "old/o.go", Removed: 4},
		{File: "cache/c.go", Added: 3},
		{File: "README.md", Changed: 1}, // not a module
	}
	rules := parseRules(t,
		"forbid direct api -> db  # go through svc",
		"forbid svc -> old",
	)
	d := DiffModuleGraphs(base, head, changed, rules, 0)

	status := map[string]string{}
	for _, m := range d.Modules {
		status[m.Key] = m.Status
	}
	want := map[string]string{"api": DiffChanged, "old": DiffRemoved, "cache": DiffAdded, "svc": DiffUnchanged,
		"db": DiffUnchanged, "dep:go:example.com/redis": DiffAdded}
	if fmt.Sprint(status) != fmt.Sprint(want) {
		t.Errorf("modules = %v, want %v", status, want)
	}
	for _, m := range d.Modules {
		if m.Key == "api" && (m.Added != 2 || m.Changed != 1) {
			t.Errorf("api counts %+v", m)
		}
		if m.External != (m.Key == "dep:go:example.com/redis") {
			t.Errorf("%s external = %v", m.Key, m.External)
		}
	}
	if d.Counts.OtherFiles != 1 || d.Counts.ModulesAdded != 2 || d.Counts.ModulesRemoved != 1 || d.Counts.ModulesChanged != 1 {
		t.Errorf("counts %+v", d.Counts)
	}

	deps := map[string]DiffDependency{}
	for _, x := range d.Dependencies {
		deps[x.From+">"+x.To] = x
	}
	if got := deps["api>db"]; got.Status != DiffAdded || got.Line != 4 || !slices.Equal(got.Breaks, []string{rules[0].Text}) {
		t.Errorf("api>db = %+v: want added at line 4, breaking the first rule", got)
	}
	if got := deps["svc>old"]; got.Status != DiffRemoved || !slices.Equal(got.Fixes, []string{rules[1].Text}) {
		t.Errorf("svc>old = %+v: want removed, fixing the second rule", got)
	}
	if _, ok := deps["db>api"]; ok {
		t.Error("an import from test code is drawn")
	}
	if _, ok := deps["api>svc"]; ok {
		t.Error("an unchanged dependency on no rule chain is drawn")
	}
	if d.Counts.DependenciesAdded != 3 || d.Counts.DependenciesRemoved != 1 {
		t.Errorf("dependency counts %+v", d.Counts)
	}
	if len(d.Introduced) != 1 || d.Introduced[0].Rule != rules[0].Text || d.Introduced[0].Reason != "go through svc" {
		t.Errorf("introduced %+v", d.Introduced)
	}
	if len(d.Fixed) != 1 || d.Fixed[0].From != "svc" || d.Fixed[0].To != "old" {
		t.Errorf("fixed %+v", d.Fixed)
	}
	if !slices.IsSortedFunc(d.Modules, func(a, b DiffModule) int { return cmpString(a.Key, b.Key) }) {
		t.Error("modules are not sorted")
	}
}

// A violation that exists on both branches is neither introduced nor
// fixed, and a transitive one the change completes draws its whole chain.
func TestDiffModuleGraphsRuleChains(t *testing.T) {
	base, head := diffGraphs()
	d := DiffModuleGraphs(base, head, nil, parseRules(t, "forbid api -> db", "forbid svc -> cache"), 0)
	if len(d.Introduced) != 1 || d.Introduced[0].To != "cache" {
		t.Fatalf("introduced %+v: want only svc -> cache (api reached db on both)", d.Introduced)
	}
	if len(d.Fixed) != 0 {
		t.Errorf("fixed %+v", d.Fixed)
	}

	// forbid api -> cache: new through api -> svc (unchanged) -> cache.
	d = DiffModuleGraphs(base, head, nil, parseRules(t, "forbid api -> cache"), 0)
	var chain []string
	for _, x := range d.Dependencies {
		if len(x.Breaks) > 0 {
			chain = append(chain, x.From+">"+x.To+":"+x.Status)
		}
	}
	if want := []string{"api>svc:unchanged", "svc>cache:added"}; !slices.Equal(chain, want) {
		t.Errorf("chain %v, want %v", chain, want)
	}
}

func TestDiffModuleGraphsTruncates(t *testing.T) {
	var base, head ModuleGraph
	head.Units = map[string]string{}
	for i := range 100 {
		m := fmt.Sprintf("pkg%03d", i)
		head.Modules = append(head.Modules, m)
		head.Edges = append(head.Edges, ModuleEdge{From: "root", To: m, File: "root/r.go", Line: i + 1})
	}
	head.Edges = append(head.Edges, ModuleEdge{From: "pkg050", To: "dep:go:x", File: "p.go", Line: 1})
	rules := parseRules(t, "forbid pkg050 -> dep:go:*")
	d := DiffModuleGraphs(base, head, nil, rules, 10)
	if !d.Truncated || len(d.Modules) != 10 {
		t.Fatalf("got %d modules, truncated %v", len(d.Modules), d.Truncated)
	}
	if d.Counts.ModulesAdded != 102 {
		t.Errorf("counts must be complete: %+v", d.Counts)
	}
	keys := map[string]bool{}
	for _, m := range d.Modules {
		keys[m.Key] = true
	}
	if !keys["pkg050"] || !keys["dep:go:x"] {
		t.Errorf("a rule's chain must survive truncation: %v", keys)
	}
	for _, x := range d.Dependencies {
		if !keys[x.From] || !keys[x.To] {
			t.Errorf("dependency %s > %s has a dropped end", x.From, x.To)
		}
	}
	if again := DiffModuleGraphs(base, head, nil, rules, 10); fmt.Sprint(again) != fmt.Sprint(d) {
		t.Error("the diff is not deterministic")
	}
}

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func TestFileDiffs(t *testing.T) {
	base := []File{
		{Path: "a.go", Nodes: []Node{{Key: "a.go", Kind: "file"}, {Key: "p::F", Kind: "function", Signature: "func F()"}, {Key: "p::G", Kind: "function"}}},
		{Path: "gone.go", Nodes: []Node{{Key: "gone.go", Kind: "file"}}},
	}
	head := []File{
		{Path: "a.go", Nodes: []Node{{Key: "a.go", Kind: "file"}, {Key: "p::F", Kind: "function", Signature: "func F(n int)"}}},
		{Path: "b.go", Nodes: []Node{{Key: "b.go", Kind: "file"}, {Key: "p::G", Kind: "function"}}}, // moved under the same key: no change, as on the server
	}
	got := fmt.Sprint(FileDiffs(base, head))
	if want := "[{a.go 0 0 1} {b.go 1 0 0} {gone.go 0 1 0}]"; got != want {
		t.Errorf("FileDiffs = %s, want %s", got, want)
	}
}
