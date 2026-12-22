package rpc

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
)

func TestCheckProblems(t *testing.T) {
	d := codegraph.GraphDiff{
		Rules: &codegraph.RulesDiff{Introduced: []codegraph.DiffViolation{{Rule: "forbid api -> db", Line: 2, Reason: "via svc",
			RuleViolation: codegraph.RuleViolation{Key: "forbid api > db|api>db", Path: []codegraph.CycleHop{{From: "api", To: "db", File: "api/a.go", Line: 4}}}}}},
		Hotspots: &codegraph.HotspotDiff{New: []codegraph.HotspotChange{{Hotspot: codegraph.Hotspot{Key: "svc::Run", File: "svc/s.go", Complexity: 14, Commits: 8}, Before: 6}},
			NewTotal: 1},
	}
	fd := &findings.Diff{Introduced: []findings.DiffFinding{
		{Key: "a", Tool: "gosec", RuleID: "G101", Severity: findings.LevelError, Category: findings.Security, Path: "a.go", StartLine: 3},
		{Key: "b", Tool: "vet", RuleID: "printf", Severity: findings.LevelWarn, Category: findings.Correctness, Path: "b.go"},
		{Key: "c", Tool: "vet", RuleID: "note", Severity: findings.LevelNote, Category: findings.Correctness, Path: "c.go"},
		{Key: "d", Tool: "lint", RuleID: "naming", Severity: findings.LevelError, Category: findings.Style, Path: "d.go"},
	}, NotCompared: []findings.NotCompared{{Tool: "semgrep", Reason: "no upload on main"}}}
	blocking := func(opts *codeboardv1.CheckRequest) map[string]bool {
		o, err := checkOptionsOf(opts)
		if err != nil {
			t.Fatal(err)
		}
		ps, _ := checkProblems(d, fd, o)
		m := map[string]bool{}
		for _, p := range ps {
			m[p.Key] = p.Blocking
		}
		return m
	}
	// Defaults: warning and up, security and correctness; hotspots listed only.
	want := map[string]bool{"forbid api > db|api>db": true, "a": true, "b": true, "c": false, "d": false, "svc::Run": false}
	if got := blocking(&codeboardv1.CheckRequest{}); !equal(got, want) {
		t.Errorf("defaults: %v", got)
	}
	want = map[string]bool{"forbid api > db|api>db": true, "a": true, "b": false, "c": false, "d": true, "svc::Run": true}
	if got := blocking(&codeboardv1.CheckRequest{MinLevel: "error", Categories: []string{"security", "style"}, HotspotsBlock: true}); !equal(got, want) {
		t.Errorf("error, security and style, hotspots: %v", got)
	}
	o, _ := checkOptionsOf(&codeboardv1.CheckRequest{})
	ps, notes := checkProblems(d, fd, o)
	if !ps[0].Blocking || ps[len(ps)-1].Blocking || ps[0].Path != "api/a.go" || len(notes) != 1 {
		t.Errorf("order or notes: %v %v", ps, notes)
	}
	if _, notes := checkProblems(codegraph.GraphDiff{}, nil, o); len(notes) != 1 {
		t.Errorf("no findings: %v", notes)
	}
	for _, bad := range []*codeboardv1.CheckRequest{{MinLevel: "fatal"}, {Categories: []string{"perf"}}} {
		if _, err := checkOptionsOf(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func equal(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}
