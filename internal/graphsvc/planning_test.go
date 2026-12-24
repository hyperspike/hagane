package graphsvc

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/server"
)

// TestPlanningApart: nothing extracted takes the planning file's place,
// defines its keys, or points into it.
func TestPlanningApart(t *testing.T) {
	files := []codegraph.File{
		{Path: codegraph.PlanningPath, Nodes: []codegraph.Node{{Key: "issue:1", Kind: "issue"}}},
		{Path: "issue:5", Nodes: []codegraph.Node{{Key: "issue:5", Kind: "file"}}},
		{Path: "a.go", Nodes: []codegraph.Node{{Key: "a.go", Kind: "file"}},
			Edges: []codegraph.Edge{{Src: "a.go", Dst: "project:acme/1", Kind: "references"}, {Src: "a.go", Dst: "b.go", Kind: "imports"}}},
	}
	out := codegraph.PlanningApart(files)
	if len(out) != 1 || out[0].Path != "a.go" || len(out[0].Edges) != 1 || out[0].Edges[0].Dst != "b.go" {
		t.Fatalf("apart: %+v", out)
	}
	if len(files[2].Edges) != 2 {
		t.Fatal("the input changed")
	}
}

// TestPatchLines: the new side's lines a diff adds, and where it removes.
func TestPatchLines(t *testing.T) {
	patch := "@@ -1,4 +1,5 @@\n package lib\n \n-func Run() {}\n+func Run() {\n+\tTidy()\n+}\n@@ -10,2 +11,1 @@\n x\n-y\n"
	if got := patchLines(patch, 100); !slices.Equal(got, []int{3, 4, 5, 12}) {
		t.Fatalf("lines %v", got)
	}
	if got := patchLines(patch, 2); len(got) != 2 {
		t.Fatalf("limit: %v", got)
	}
}

// TestPlanningFile: issues, projects and iterations become nodes; links in
// the repo become edges, others attributes; resolved_by falls as a change
// spreads; a project not listed is left out.
func TestPlanningFile(t *testing.T) {
	pl := &server.GraphPlanning{Owner: "acme", Repo: "widgets",
		Projects: []server.PlanningProject{{ID: "p1", Owner: "acme", Number: 1, Title: "Roadmap", Public: true}},
		Issues: []server.PlanningIssue{
			{Number: 1, Title: "Epic", State: "open", BlockedBy: []server.PlanningRef{{Number: 3, State: "open"}, {Ref: "acme/site#9", State: "open"}},
				Related: []server.PlanningRef{{Number: 2}}},
			{Number: 2, Title: "Fix", State: "closed", Parent: &server.PlanningRef{Number: 1},
				Related: []server.PlanningRef{{Number: 1}},
				Projects: []server.PlanningItem{{ProjectID: "p1", Status: "Done",
					Iterations: []server.PlanningIteration{{ID: "it1", Field: "Sprint", Title: "Sprint 1"}}},
					{ProjectID: "gone"}}},
			{Number: 3, Title: "Choice", State: "open", Blocking: []server.PlanningRef{{Number: 1, State: "open"}}},
		}}
	rs := map[int64][]*change{2: {
		{paths: []string{"lib/lib.go"}, lines: map[string][]int{"lib/lib.go": {4}}},
		{paths: []string{"lib/lib.go", "lib/a.go", "lib/b.go", "lib/c.go", "lib/d.go"}},
	}}
	f := planningFile(pl, rs, func(p string, l int) string {
		if p == "lib/lib.go" && l == 4 {
			return "lib::Run"
		}
		return ""
	}, func(p string) bool { return p != "lib/d.go" })
	keys := map[string]codegraph.Node{}
	for _, n := range f.Nodes {
		keys[n.Key] = n
	}
	for _, k := range []string{"issue:1", "issue:2", "issue:3", "project:acme/1", "iteration:acme/1/it1"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("no node %s", k)
		}
	}
	if len(f.Nodes) != 5 {
		t.Errorf("nodes %d", len(f.Nodes))
	}
	if keys["issue:1"].Attrs["blocked"] != true || keys["project:acme/1"].Attrs["project_id"] != "p1" {
		t.Errorf("attrs %+v %+v", keys["issue:1"].Attrs, keys["project:acme/1"].Attrs)
	}
	if bb, _ := keys["issue:1"].Attrs["blocked_by"].([]server.PlanningRef); len(bb) != 1 || bb[0].Ref != "acme/site#9" {
		t.Errorf("blocked_by %+v", keys["issue:1"].Attrs["blocked_by"])
	}
	edges := map[string]int{}
	for _, e := range f.Edges {
		edges[e.Src+" "+e.Kind+" "+e.Dst] = e.Confidence
	}
	for e, c := range map[string]int{
		"issue:2 child_of issue:1": 100, "issue:3 blocks issue:1": 100, "issue:1 relates_to issue:2": 100,
		"issue:2 in_project project:acme/1": 100, "issue:2 in_iteration iteration:acme/1/it1": 100,
		"issue:2 resolved_by lib/lib.go": 90, "issue:2 resolved_by lib::Run": 90, "issue:2 resolved_by lib/a.go": 70,
	} {
		if got, ok := edges[e]; !ok || got != c {
			t.Errorf("edge %s: %d %v", e, got, ok)
		}
	}
	if len(edges) != 10 {
		t.Errorf("edges %v", edges)
	}
}

// TestKeepResolved: an issue whose merges weren't read keeps the code it
// had, without doubling what it has now; others don't.
func TestKeepResolved(t *testing.T) {
	r := func(n int64, dst string) codegraph.Edge {
		return codegraph.Edge{Src: codegraph.IssueKey(n), Dst: dst, Kind: codegraph.ResolvedByKind, Provenance: "inferred", Confidence: 50}
	}
	f := codegraph.File{Path: codegraph.PlanningPath, Edges: []codegraph.Edge{r(1, "a.go"), r(2, "b.go")}}
	prev := map[string][]codegraph.Edge{
		codegraph.IssueKey(1): {r(1, "a.go"), r(1, "c.go")},
		codegraph.IssueKey(2): {r(2, "d.go")},
	}
	keepResolved(&f, prev, map[int64]bool{1: true})
	var got []string
	for _, e := range f.Edges {
		got = append(got, e.Src+">"+e.Dst)
	}
	if want := []string{"issue:1>a.go", "issue:2>b.go", "issue:1>c.go"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
