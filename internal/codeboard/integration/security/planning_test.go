package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// keySink collects an export's node and edge keys.
type keySink struct {
	Nodes, Edges []string
}

func (k *keySink) Begin(codegraph.Graph) error { return nil }
func (k *keySink) Node(n codegraph.NodeView) error {
	k.Nodes = append(k.Nodes, n.Key+" "+n.Name)
	return nil
}
func (k *keySink) Edge(e codegraph.EdgeView) error {
	k.Edges = append(k.Edges, e.Src+" "+e.Kind+" "+e.Dst)
	return nil
}
func (k *keySink) End(bool) error { return nil }

// TestPlanningPrivateProjects: a repo's graph holds a public project and a
// private one of its org (planning.md §6). A reader of the repo who can't
// read the private project sees none of its nodes, edges, names or counts,
// by any read; one who can sees it.
func TestPlanningPrivateProjects(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	cg := codegraph.NewService(w.db.App)
	repo := w.scopes["acme/platform/payments"]
	public, private := uuid.New(), uuid.New()
	pub, priv := codegraph.ProjectKey("acme", 1), codegraph.ProjectKey("acme", 2)
	iter := codegraph.IterationKey("acme", 2, "it1")
	code := codegraph.File{Path: "lib/a.go", Language: "go", Nodes: []codegraph.Node{
		{Key: "lib/a.go", Kind: "file", Name: "a.go"},
		{Key: "lib/a.go::Pay", Kind: "function", Name: "Pay", StartLine: 3, EndLine: 9},
		{Key: "lib/a.go::Refund", Kind: "function", Name: "Refund", StartLine: 11, EndLine: 12},
	}, Edges: []codegraph.Edge{
		{Src: "lib/a.go", Dst: "lib/a.go::Pay", Kind: "contains", Provenance: "extracted", Confidence: 100},
		{Src: "lib/a.go::Pay", Dst: "lib/a.go::Refund", Kind: "calls", Provenance: "extracted", Confidence: 100},
	}}
	projects := []map[string]any{
		{"project_id": public.String(), "project": "acme/1", "title": "Roadmap", "status": "Todo"},
		{"project_id": private.String(), "project": "acme/2", "title": "Secret plan", "status": "Hush",
			"iterations": []map[string]any{{"field": "Sprint", "title": "Covert sprint"}}},
	}
	planning := codegraph.File{Path: codegraph.PlanningPath, Nodes: []codegraph.Node{
		{Key: codegraph.IssueKey(1), Kind: codegraph.IssueKind, Name: "Payments epic",
			Attrs: map[string]any{"number": 1, "state": "open", "projects": projects}},
		{Key: codegraph.IssueKey(2), Kind: codegraph.IssueKind, Name: "Fix Pay",
			Attrs: map[string]any{"number": 2, "state": "closed"}},
		{Key: codegraph.IssueKey(3), Kind: codegraph.IssueKind, Name: "Blocker",
			Attrs: map[string]any{"number": 3, "state": "open"}},
		{Key: pub, Kind: codegraph.ProjectKind, Name: "Roadmap", Attrs: map[string]any{"project_id": public.String()}},
		{Key: priv, Kind: codegraph.ProjectKind, Name: "Secret plan", Attrs: map[string]any{"project_id": private.String()}},
		{Key: iter, Kind: codegraph.IterationKind, Name: "Covert sprint", Attrs: map[string]any{"project_id": private.String()}},
	}, Edges: []codegraph.Edge{
		{Src: codegraph.IssueKey(2), Dst: codegraph.IssueKey(1), Kind: codegraph.ChildOfKind, Provenance: "extracted", Confidence: 100},
		{Src: codegraph.IssueKey(3), Dst: codegraph.IssueKey(1), Kind: codegraph.BlocksKind, Provenance: "extracted", Confidence: 100},
		{Src: codegraph.IssueKey(2), Dst: "lib/a.go::Pay", Kind: codegraph.ResolvedByKind, Provenance: "inferred", Confidence: 90},
		{Src: codegraph.IssueKey(2), Dst: "lib/a.go", Kind: codegraph.ResolvedByKind, Provenance: "inferred", Confidence: 90},
		{Src: codegraph.IssueKey(1), Dst: pub, Kind: codegraph.InProjectKind, Provenance: "extracted", Confidence: 100},
		{Src: codegraph.IssueKey(1), Dst: priv, Kind: codegraph.InProjectKind, Provenance: "extracted", Confidence: 100},
		{Src: codegraph.IssueKey(1), Dst: iter, Kind: codegraph.InIterationKind, Provenance: "extracted", Confidence: 100},
	}}
	if _, err := cg.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{RepoID: repo.ID, OrgID: repo.OrgID, Repo: "payments",
		Ref: "main", Commit: strings.Repeat("c", 40), Full: true, Extractor: "test/1", Files: []codegraph.File{code}}); err != nil {
		t.Fatal(err)
	}
	// The planning file arrives on its own, at the graph's head.
	if pw, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "main", &planning); err != nil || !pw.Written {
		t.Fatalf("write planning: %+v %v", pw, err)
	}
	ref := codegraph.GraphRef{RepoID: repo.ID, Ref: "main"}
	reader := w.paymentsReader
	reader.Grants.ReadProjects, reader.Grants.PlanningRepos = []uuid.UUID{public}, []uuid.UUID{repo.ID}
	insider := w.paymentsReader
	insider.Grants.ReadProjects, insider.Grants.PlanningRepos = []uuid.UUID{public, private}, []uuid.UUID{repo.ID}
	// A reader of the code who doesn't read the issues reads none of it.
	codeOnly := w.paymentsReader
	codeOnly.Grants.ReadProjects = []uuid.UUID{public, private}

	secret := []string{"Secret", "Covert", "Hush", priv, iter, "acme/2", private.String()}
	leaks := func(what, s string) {
		t.Helper()
		for _, x := range secret {
			if strings.Contains(s, x) {
				t.Errorf("%s shows %q: %s", what, x, s)
			}
		}
	}
	show := func(v any) string { b, _ := json.Marshal(v); return string(b) }

	// Rows, as raw SQL would see them.
	if n := w.count(reader, `SELECT count(*) FROM code_nodes WHERE file_path = '.hagane/planning' AND kind IN ('project', 'iteration')`); n != 1 {
		t.Errorf("reader reads %d project and iteration nodes, want the public project's", n)
	}
	if n := w.count(reader, `SELECT count(*) FROM code_edges WHERE kind IN ('in_project', 'in_iteration')`); n != 1 {
		t.Errorf("reader reads %d in_project and in_iteration edges, want 1", n)
	}
	if n := w.count(insider, `SELECT count(*) FROM code_nodes WHERE file_path = '.hagane/planning' AND kind IN ('project', 'iteration')`); n != 3 {
		t.Errorf("insider reads %d project and iteration nodes, want 3", n)
	}
	noProjects := w.paymentsReader
	noProjects.Grants.PlanningRepos = []uuid.UUID{repo.ID}
	if n := w.count(noProjects, `SELECT count(*) FROM code_nodes WHERE kind IN ('project', 'iteration')`); n != 0 {
		t.Errorf("a reader with no projects reads %d project nodes", n)
	}
	if n := w.count(codeOnly, `SELECT count(*) FROM code_nodes WHERE file_path = '.hagane/planning'`); n != 0 {
		t.Errorf("a reader of the code alone reads %d planning nodes", n)
	}
	if n := w.count(codeOnly, `SELECT count(*) FROM code_edges WHERE origin_path = '.hagane/planning'`); n != 0 {
		t.Errorf("a reader of the code alone reads %d planning edges", n)
	}
	if _, _, ts, err := cg.IssuesTouching(ctx, codeOnly, ref, "lib/a.go::Pay", "all", 20); err != nil || len(ts) != 0 {
		t.Errorf("a reader of the code alone: touching %v %v", err, ts)
	}
	if _, _, ns, err := cg.Neighbors(ctx, codeOnly, ref, "lib/a.go::Pay", "any", nil, 50); err != nil || strings.Contains(show(ns), "issue:") {
		t.Errorf("a reader of the code alone: neighbours %v %s", err, show(ns))
	}

	// Every read that returns nodes.
	if _, ns, err := cg.FindNodes(ctx, reader, ref, "Secret", nil, "", 50); err != nil || len(ns) != 0 {
		t.Errorf("find: %v %v", err, ns)
	}
	if _, ns, err := cg.FindNodes(ctx, reader, ref, "plan", []string{"project", "iteration"}, "", 50); err != nil {
		t.Errorf("find by kind: %v", err)
	} else {
		leaks("find by kind", show(ns))
	}
	if _, ns, err := cg.FuzzyFindNodes(ctx, reader, ref, "Secret plan", nil, "", 50); err == nil {
		leaks("fuzzy find", show(ns))
	}
	// The insider reads it all.
	if _, ns, err := cg.FindNodes(ctx, insider, ref, "Secret", nil, "", 50); err != nil || len(ns) != 1 {
		t.Errorf("insider find: %v %v", err, ns)
	}
	if _, _, ns, err := cg.Neighbors(ctx, insider, ref, codegraph.IssueKey(1), "out", nil, 50); err != nil ||
		!strings.Contains(show(ns), "Secret plan") || !strings.Contains(show(ns), "Covert sprint") {
		t.Errorf("insider neighbours: %v %s", err, show(ns))
	}
	if _, _, err := cg.Node(ctx, reader, ref, priv, 50); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("node of the private project: %v", err)
	}
	if _, _, err := cg.Node(ctx, reader, ref, iter, 50); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("node of its iteration: %v", err)
	}
	_, d, err := cg.Node(ctx, reader, ref, codegraph.IssueKey(1), 50)
	if err != nil {
		t.Fatal(err)
	}
	leaks("node", show(d))
	if !strings.Contains(show(d), "Roadmap") {
		t.Errorf("node hides the public project: %s", show(d))
	}
	_, _, ns, err := cg.Neighbors(ctx, reader, ref, codegraph.IssueKey(1), "any", nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	leaks("neighbours", show(ns))
	for _, dir := range []string{"out", "in", "any"} {
		for _, kinds := range [][]string{nil, {codegraph.InProjectKind, codegraph.InIterationKind}} {
			_, sg, err := cg.Traverse(ctx, reader, ref, codegraph.IssueKey(2), 4, dir, kinds, 50)
			if err != nil {
				t.Fatal(err)
			}
			leaks("traverse "+dir, show(sg))
			_, sg, err = cg.Traverse(ctx, insider, ref, codegraph.IssueKey(2), 4, dir, kinds, 50)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(show(sg), "Secret") {
				t.Errorf("a traversal follows in_project: %s", show(sg))
			}
		}
	}
	if _, _, err := cg.ShortestPath(ctx, reader, ref, codegraph.IssueKey(1), priv, 6, nil, false); err == nil {
		t.Error("a path to the private project")
	}
	_, path, err := cg.ShortestPath(ctx, reader, ref, codegraph.IssueKey(2), pub, 6, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	leaks("path", show(path))
	_, qr, err := cg.Query(ctx, reader, ref, codegraph.QueryInput{Query: "Secret plan Covert sprint epic", Budget: 4000, Depth: 4})
	if err != nil {
		t.Fatal(err)
	}
	leaks("query", qr.Text)
	for _, synthetic := range []bool{false, true} {
		var sink keySink
		if _, err := cg.Export(ctx, reader, ref, codegraph.ExportOptions{Synthetic: synthetic}, &sink); err != nil {
			t.Fatal(err)
		}
		leaks("export", show(sink))
		if !synthetic && slices.ContainsFunc(sink.Nodes, func(n string) bool { return strings.HasPrefix(n, "issue:") }) {
			t.Errorf("an export without synthetic nodes has issues: %v", sink.Nodes)
		}
	}
	// Counts are the code's alone, whoever asks.
	_, rs, err := cg.GraphStats(ctx, reader, ref)
	if err != nil {
		t.Fatal(err)
	}
	_, is, err := cg.GraphStats(ctx, insider, ref)
	if err != nil {
		t.Fatal(err)
	}
	if show(rs) != show(is) || rs.Nodes["project"] != 0 || rs.Nodes["issue"] != 0 || rs.Files != 1 {
		t.Errorf("stats: reader %s, insider %s", show(rs), show(is))
	}
	_, rep, err := cg.GraphReport(ctx, reader, ref)
	if err != nil {
		t.Fatal(err)
	}
	leaks("report", rep.Markdown(codegraph.Graph{Repo: "payments", Ref: "main"}))
	if rep.Stats.Nodes["project"] != 0 || rep.Stats.Nodes["issue"] != 0 {
		t.Errorf("report counts planning: %v", rep.Stats.Nodes)
	}

	// The planning reads: the private project is not in the issue's
	// attributes for the reader, and is for the insider.
	_, root, touch, err := cg.IssuesTouching(ctx, reader, ref, "lib/a.go::Pay", "all", 20)
	if err != nil {
		t.Fatal(err)
	}
	if root.Key != "lib/a.go::Pay" || len(touch) != 2 || touch[0].Issue.Number != 2 || touch[1].Issue.Number != 1 || touch[1].Via != 2 {
		t.Fatalf("touching: %s", show(touch))
	}
	leaks("touching", show(touch))
	if len(touch[1].Issue.Projects) != 1 || touch[1].Issue.Projects[0].Project != "acme/1" {
		t.Errorf("touching hides the public project: %s", show(touch[1].Issue))
	}
	if len(touch[1].Blocker) != 1 || touch[1].Blocker[0].Number != 3 {
		t.Errorf("blockers: %s", show(touch[1]))
	}
	_, _, touch, err = cg.IssuesTouching(ctx, insider, ref, "lib/a.go", "open", 20)
	if err != nil || len(touch) != 1 || len(touch[0].Issue.Projects) != 2 {
		t.Errorf("insider touching: %v %s", err, show(touch))
	}
	_, code1, err := cg.IssueCode(ctx, reader, ref, 1, 20)
	if err != nil || len(code1.Code) != 2 || code1.Code[0].Via != 2 {
		t.Errorf("code of: %v %s", err, show(code1))
	}
	leaks("code of", show(code1))
	_, near, err := cg.BlockedNear(ctx, reader, ref, []string{"lib/a.go"}, 20)
	if err != nil || len(near) != 1 || near[0].Issue.Number != 1 {
		t.Errorf("blocked near: %v %s", err, show(near))
	}
	leaks("blocked near", show(near))
	if _, _, err := cg.IssueCode(ctx, reader, ref, 9, 20); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("code of a missing issue: %v", err)
	}

	// Another repo's reader reads none of it.
	if n := w.count(w.billingWriter, `SELECT count(*) FROM code_nodes WHERE file_path = '.hagane/planning'`); n != 0 {
		t.Errorf("billing reads %d of payments' planning nodes", n)
	}
}

// TestPlanningWrites: the planning file is written apart from the code. A
// rewrite writes only what changed and nothing at all when nothing did,
// with no commit, state version or change log; an ingest, full or not,
// leaves it be and can't write it; and a graph other than the default
// branch's loses it.
func TestPlanningWrites(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	cg := codegraph.NewService(w.db.App)
	repo := w.scopes["acme/platform/payments"]
	code := codegraph.File{Path: "lib/a.go", Language: "go", Nodes: []codegraph.Node{
		{Key: "lib/a.go", Kind: "file", Name: "a.go"},
		{Key: "lib/a.go::Pay", Kind: "function", Name: "Pay", StartLine: 3, EndLine: 9},
	}}
	ingest := func(ref, commit, base string, full bool, files ...codegraph.File) error {
		_, err := cg.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{RepoID: repo.ID, OrgID: repo.OrgID, Repo: "payments",
			Ref: ref, Commit: commit, BaseCommit: base, Full: full, Extractor: "test/1", Files: files})
		return err
	}
	c1, c2 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, ref := range []string{"main", "old"} {
		if err := ingest(ref, c1, "", true, code); err != nil {
			t.Fatal(err)
		}
	}
	file := func(title string, conf int) *codegraph.File {
		return &codegraph.File{Path: codegraph.PlanningPath, Nodes: []codegraph.Node{
			{Key: codegraph.IssueKey(1), Kind: codegraph.IssueKind, Name: title, Attrs: map[string]any{"number": 1, "state": "open"}},
			{Key: codegraph.IssueKey(2), Kind: codegraph.IssueKind, Name: "Two", Attrs: map[string]any{"number": 2, "state": "open"}},
		}, Edges: []codegraph.Edge{
			{Src: codegraph.IssueKey(1), Dst: "lib/a.go::Pay", Kind: codegraph.ResolvedByKind, Provenance: "inferred", Confidence: conf},
			{Src: codegraph.IssueKey(2), Dst: codegraph.IssueKey(1), Kind: codegraph.ChildOfKind, Provenance: "extracted", Confidence: 100},
		}}
	}
	state := func(ref string) (version int64, commits int) {
		t.Helper()
		if err := w.db.Admin.QueryRow(ctx, `SELECT g.state_version, (SELECT count(*) FROM code_graph_commits c WHERE c.graph_id = g.id)
			FROM code_graphs g WHERE g.repo_id = $1 AND g.ref = $2`, repo.ID, ref).Scan(&version, &commits); err != nil {
			t.Fatal(err)
		}
		return version, commits
	}
	planning := func(ref string) (nodes, edges int) {
		t.Helper()
		if err := w.db.Admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM code_nodes n JOIN code_graphs g ON g.id = n.graph_id
			WHERE g.repo_id = $1 AND g.ref = $2 AND n.file_path = $3),
			(SELECT count(*) FROM code_edges e JOIN code_graphs g ON g.id = e.graph_id
			WHERE g.repo_id = $1 AND g.ref = $2 AND e.origin_path = $3)`, repo.ID, ref, codegraph.PlanningPath).Scan(&nodes, &edges); err != nil {
			t.Fatal(err)
		}
		return nodes, edges
	}
	// An old default branch's graph has a planning file, as a graph did
	// before the default moved.
	if pw, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "old", file("One", 90)); err != nil || !pw.Written {
		t.Fatalf("old: %+v %v", pw, err)
	}
	v0, c0 := state("main")
	pw, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "main", file("One", 90))
	if err != nil || !pw.Written || pw.Changed != 4+2 { // main gets 2 nodes and 2 edges; old loses 2 nodes
		t.Fatalf("first write: %+v %v", pw, err)
	}
	if n, e := planning("old"); n != 0 || e != 0 {
		t.Errorf("the old default keeps %d nodes, %d edges", n, e)
	}
	if v, c := state("main"); v != v0 || c != c0 {
		t.Errorf("a rewrite moved the graph: version %d→%d, commits %d→%d", v0, v, c0, c)
	}
	// The same again changes nothing; a new title and confidence change
	// one node and one edge.
	if pw, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "main", file("One", 90)); err != nil || pw.Changed != 0 {
		t.Fatalf("same write: %+v %v", pw, err)
	}
	if pw, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "main", file("Uno", 70)); err != nil || pw.Changed != 2 {
		t.Fatalf("changed write: %+v %v", pw, err)
	}
	// Ingests leave it be, full or not, and may not write it.
	if err := ingest("main", c2, c1, true, code); err != nil {
		t.Fatal(err)
	}
	if n, e := planning("main"); n != 2 || e != 2 {
		t.Errorf("after a full ingest: %d nodes, %d edges", n, e)
	}
	if err := ingest("main", strings.Repeat("d", 40), c2, false, *file("Mine", 90)); err == nil {
		t.Error("an ingest wrote the planning file")
	}
	bad := code
	bad.Path, bad.Nodes = "lib/b.go", []codegraph.Node{{Key: codegraph.IssueKey(7), Kind: "file", Name: "b.go"}}
	if err := ingest("main", strings.Repeat("d", 40), c2, false, bad); err == nil {
		t.Error("an ingest defined a planning key")
	}
	// None removes it all.
	if pw, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "main", nil); err != nil || pw.Written || pw.Changed != 2 {
		t.Fatalf("remove: %+v %v", pw, err)
	}
	if n, e := planning("main"); n != 0 || e != 0 {
		t.Errorf("after removal: %d nodes, %d edges", n, e)
	}
	// A build holding the graph makes a rewrite give up after a while and
	// say so; a graph with nothing to take out isn't waited for.
	if _, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "main", file("One", 90)); err != nil {
		t.Fatal(err)
	}
	tx, err := w.db.Admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM code_graphs WHERE repo_id = $1 FOR UPDATE`, repo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "main", file("Uno", 90)); !errors.Is(err, codegraph.ErrPlanningBusy) {
		t.Errorf("a held graph: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// A graph that lost its head loses its planning, and isn't an error.
	if _, err := w.db.Admin.Exec(ctx, `UPDATE code_graphs SET head_commit = NULL WHERE repo_id = $1 AND ref = 'main'`, repo.ID); err != nil {
		t.Fatal(err)
	}
	if pw, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "main", file("One", 90)); err != nil || pw.Written {
		t.Errorf("no head: %+v %v", pw, err)
	}
	if n, e := planning("main"); n != 0 || e != 0 {
		t.Errorf("no head: %d nodes, %d edges", n, e)
	}
}

// TestPlanningTraverseUncapped: a reader of the code alone follows only
// the code's edges, so the issues resolving a function, hidden from it,
// don't use up the traversal's limit.
func TestPlanningTraverseUncapped(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	cg := codegraph.NewService(w.db.App)
	repo := w.scopes["acme/platform/payments"]
	code := codegraph.File{Path: "lib/a.go", Language: "go", Nodes: []codegraph.Node{
		{Key: "lib/a.go", Kind: "file", Name: "a.go"},
		{Key: "lib/a.go::Pay", Kind: "function", Name: "Pay", StartLine: 1, EndLine: 2},
	}}
	const callers, issues = 8, 30
	for i := range callers {
		k := fmt.Sprintf("lib/a.go::Caller%d", i)
		code.Nodes = append(code.Nodes, codegraph.Node{Key: k, Kind: "function", Name: fmt.Sprintf("Caller%d", i),
			StartLine: 10 + 2*i, EndLine: 11 + 2*i})
		code.Edges = append(code.Edges, codegraph.Edge{Src: k, Dst: "lib/a.go::Pay", Kind: "calls", Provenance: "extracted", Confidence: 100})
	}
	if _, err := cg.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{RepoID: repo.ID, OrgID: repo.OrgID, Repo: "payments",
		Ref: "main", Commit: strings.Repeat("c", 40), Full: true, Extractor: "test/1", Files: []codegraph.File{code}}); err != nil {
		t.Fatal(err)
	}
	planning := codegraph.File{Path: codegraph.PlanningPath}
	for n := int64(1); n <= issues; n++ {
		planning.Nodes = append(planning.Nodes, codegraph.Node{Key: codegraph.IssueKey(n), Kind: codegraph.IssueKind,
			Name: fmt.Sprintf("Fix %d", n), Attrs: map[string]any{"number": n, "state": "closed"}})
		planning.Edges = append(planning.Edges, codegraph.Edge{Src: codegraph.IssueKey(n), Dst: "lib/a.go::Pay",
			Kind: codegraph.ResolvedByKind, Provenance: "inferred", Confidence: 90})
	}
	if pw, err := cg.WritePlanning(ctx, w.paymentsWriter, repo.ID, repo.OrgID, "payments", "main", &planning); err != nil || !pw.Written {
		t.Fatalf("write: %+v %v", pw, err)
	}
	ref := codegraph.GraphRef{RepoID: repo.ID, Ref: "main"}
	codeOnly := w.paymentsReader
	for _, dir := range []string{"in", "any"} {
		_, sg, err := cg.Traverse(ctx, codeOnly, ref, "lib/a.go::Pay", 1, dir, nil, callers+2)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, v := range sg.Nodes {
			if strings.HasPrefix(v.Name, "Caller") {
				n++
			}
			if v.Kind == codegraph.IssueKind {
				t.Errorf("%s: a reader of the code alone reaches %s", dir, v.Key)
			}
		}
		if n != callers || sg.Capped {
			t.Errorf("%s: %d of %d callers, capped %v", dir, n, callers, sg.Capped)
		}
	}
	// A reader of the issues reaches them, and is capped.
	reader := w.paymentsReader
	reader.Grants.PlanningRepos = []uuid.UUID{repo.ID}
	if _, sg, err := cg.Traverse(ctx, reader, ref, "lib/a.go::Pay", 1, "in", nil, callers+2); err != nil || !sg.Capped {
		t.Errorf("a reader of the issues: capped %v, %v", sg.Capped, err)
	}
}
