package graphsvc

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
	"github.com/hyperspike/hagane/internal/server"
)

// treeGit serves Archive from trees by commit, an empty history, and
// nothing else.
type treeGit struct {
	server.Git
	trees map[string]map[string]string
}

func (g treeGit) Archive(_ context.Context, _ server.RepoKey, rev string) (io.ReadCloser, string, error) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(g.trees[rev])) {
		data := g.trees[rev][name]
		_ = tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Size: int64(len(data)), Mode: 0o644})
		_, _ = tw.Write([]byte(data))
	}
	_ = tw.Close()
	return io.NopCloser(&b), rev, nil
}

// History is none: these trees have no history to read.
func (treeGit) History(context.Context, server.RepoKey, string, int, bool) ([]server.HistoryCommit, error) {
	return nil, nil
}

// graphRows is a graph's nodes, edges and external references as text,
// by key rather than id, so two graphs of one tree compare equal.
func graphRows(t *testing.T, pool *pgxpool.Pool, repo uuid.UUID, ref string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		WITH g AS (SELECT id FROM code_graphs WHERE repo_id = $1 AND ref = $2)
		SELECT concat_ws(' ', 'node', n.key, n.kind, n.name, n.qualified_name, n.file_path, n.language,
			n.start_line, n.end_line, n.signature, n.summary, n.attrs::text)
		FROM code_nodes n WHERE n.graph_id = (SELECT id FROM g)
		UNION ALL
		SELECT 'edge ' || s.key || ' -' || e.kind || '-> ' || d.key || ' ' || e.provenance || ' ' || e.confidence || ' ' ||
			e.origin_path || ':' || coalesce(e.line, 0)
		FROM code_edges e JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
		WHERE e.graph_id = (SELECT id FROM g)
		UNION ALL
		SELECT 'external ' || s.key || ' ' || x.kind || ' ' || x.ecosystem || ':' || x.package || '@' || x.version || ' ' ||
			x.target_key || ' ' || x.origin_path || ':' || coalesce(x.line, 0)
		FROM code_external_refs x JOIN code_nodes s ON s.id = x.src WHERE x.graph_id = (SELECT id FROM g)`, repo, ref)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// TestIncrementalBuild: a build on top of the last one ingests only the
// files whose extraction changed, and leaves the same graph a full build
// of the commit does. An edit in one file that changes how another
// resolves sends both.
func TestIncrementalBuild(t *testing.T) {
	d := testdb.NewDB(t)
	cg := codegraph.NewService(d.App)
	const (
		c1 = "1111111111111111111111111111111111111111"
		c2 = "2222222222222222222222222222222222222222"
		c3 = "3333333333333333333333333333333333333333"
	)
	gomod := "module example.com/w\n\ngo 1.22\n\nrequire github.com/google/uuid v1.6.0\n"
	base := map[string]string{
		"go.mod":       gomod,
		"app/main.go":  "package main\n\nimport \"example.com/w/lib\"\n\nfunc main() { lib.Run() }\n",
		"lib/lib.go":   "package lib\n\nimport \"github.com/google/uuid\"\n\nfunc Run() { Clean(); _ = uuid.New() }\n",
		"lib/util.go":  "package lib\n\nfunc Clean() {}\n",
		"lib/gone.go":  "package lib\n\nfunc Gone() {}\n",
		"README.md":    "# w\n\nSee [lib](lib/lib.go).\n",
		"docs/x.md":    "# x\n",
		"web/a.ts":     "export function a() { return 1 }\n",
		"web/b.ts":     "import { a } from './a'\nexport const b = a()\n",
		"scripts/x.sh": "#!/bin/sh\necho hi\n",
	}
	next := maps.Clone(base)
	// Clean is renamed: lib.go's call resolves elsewhere, util.go changes,
	// gone.go goes, and a new file calls the new name.
	next["lib/util.go"] = "package lib\n\nfunc Tidy() {}\n"
	next["lib/lib.go"] = "package lib\n\nimport \"github.com/google/uuid\"\n\nfunc Run() { Tidy(); _ = uuid.New() }\n"
	next["lib/new.go"] = "package lib\n\nfunc Sweep() { Tidy() }\n"
	delete(next, "lib/gone.go")
	// A commit whose extraction is the same: a file no extractor reads.
	same := maps.Clone(next)
	same["LICENSE.bin"] = "\x00\x01"
	s := New(cg, nil, treeGit{trees: map[string]map[string]string{c1: base, c2: next, c3: same}})
	repo, org := uuid.New(), uuid.New()
	r := server.GraphRepo{RepoKey: server.RepoKey{ID: repo.String()}, OrgID: org.String()}
	build := func(branch, commit string) server.GraphBuilt {
		t.Helper()
		out, err := s.Build(context.Background(), server.GraphBuild{Repo: r, Name: "w", Branch: branch, Commit: commit})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	if out := build("main", c1); !out.Full || out.Ingested != out.Files {
		t.Fatalf("the first build: %+v", out)
	}
	out := build("main", c2)
	if out.Full || out.Ingested != 4 { // lib.go, util.go and new.go, and gone.go removed
		t.Fatalf("the second build: %+v", out)
	}
	if out := build("full", c2); !out.Full {
		t.Fatalf("a new branch: %+v", out)
	}
	inc, full := graphRows(t, d.Admin, repo, "main"), graphRows(t, d.Admin, repo, "full")
	if !slices.Equal(inc, full) {
		t.Fatalf("incremental and full builds differ:\nonly incremental:\n%s\nonly full:\n%s",
			strings.Join(minus(inc, full), "\n"), strings.Join(minus(full, inc), "\n"))
	}
	if !slices.ContainsFunc(inc, func(s string) bool { return strings.HasPrefix(s, "external ") }) ||
		!slices.ContainsFunc(inc, func(s string) bool { return strings.Contains(s, "lib::Run -calls-> lib::Tidy") }) {
		t.Fatalf("the graph lacks what the test is about:\n%s", strings.Join(inc, "\n"))
	}
	if out := build("main", c3); out.Full || out.Ingested != 0 {
		t.Fatalf("an unchanged extraction: %+v", out)
	}

	// A graph dropped (its branch deleted and pushed again) is built in
	// full: the stored extraction no longer matches its head.
	if err := s.DropBranch(context.Background(), r, "main"); err != nil {
		t.Fatal(err)
	}
	if out := build("main", c2); !out.Full {
		t.Fatalf("after a drop: %+v", out)
	}
	// So is one whose extraction isn't stored.
	if _, err := d.Admin.Exec(context.Background(), `DELETE FROM code_graph_extractions`); err != nil {
		t.Fatal(err)
	}
	if out := build("main", c1); !out.Full {
		t.Fatalf("with nothing stored: %+v", out)
	}
	if got := graphRows(t, d.Admin, repo, "main"); slices.Equal(got, full) {
		t.Fatal("main didn't go back to c1")
	}
}

func TestIncrementalShare(t *testing.T) {
	files := []codegraph.File{{Path: "a"}, {Path: "b"}, {Path: "c"}, {Path: "d"}}
	full := codegraph.IngestInput{Full: true, Files: files}
	now := map[string]string{"a": "1", "b": "2", "c": "3", "d": "4"}
	in := incremental(full, map[string]string{"a": "1", "b": "2", "c": "3", "d": "x", "e": "5"}, now)
	if in.Full || len(in.Files) != 1 || !slices.Equal(in.Removed, []string{"e"}) {
		t.Fatalf("two of four changed: %+v", in)
	}
	if in := incremental(full, map[string]string{"a": "x", "b": "x", "c": "x"}, now); !in.Full {
		t.Fatalf("four of four changed: %+v", in)
	}
}

func minus(a, b []string) []string {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	var out []string
	for _, x := range a {
		if !in[x] {
			out = append(out, x)
		}
	}
	return out
}

// TestBuildAnalyses: with Analysis on, a build runs the analysers on its
// tree and stores their findings for the branch, as an upload would; the
// next build replaces them, so a fixed finding goes.
func TestBuildAnalyses(t *testing.T) {
	d := testdb.NewDB(t)
	cg := codegraph.NewService(d.App)
	const (
		c1 = "1111111111111111111111111111111111111111"
		c2 = "2222222222222222222222222222222222222222"
	)
	insecure := map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n",
		"client/client.go": "package client\n\nimport \"crypto/tls\"\n\n// Config trusts any server.\n" +
			"func Config() *tls.Config {\n\treturn &tls.Config{InsecureSkipVerify: true}\n}\n",
	}
	fixed := maps.Clone(insecure)
	fixed["client/client.go"] = "package client\n\nimport \"crypto/tls\"\n\n// Config checks the server.\n" +
		"func Config() *tls.Config {\n\treturn &tls.Config{MinVersion: tls.VersionTLS12}\n}\n"
	s := New(cg, findings.New(d.App, cg), treeGit{trees: map[string]map[string]string{c1: insecure, c2: fixed}})
	s.Analysis = true
	repo, org := uuid.New(), uuid.New()
	r := server.GraphRepo{RepoKey: server.RepoKey{ID: repo.String()}, OrgID: org.String()}
	ctx := context.Background()
	rules := func(commit string) []string {
		t.Helper()
		if _, err := s.Build(ctx, server.GraphBuild{Repo: r, Name: "w", Branch: "main", Commit: commit}); err != nil {
			t.Fatal(err)
		}
		list, err := s.Findings(ctx, r, api.ListGraphFindingsParams{Ref: "main"})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range list.Findings {
			out = append(out, f.Tool+" "+f.RuleId+" "+string(f.Category)+" "+f.Path)
		}
		slices.Sort(out)
		return out
	}
	want := "codeboard-go tls-insecure-skip-verify security client/client.go"
	if got := rules(c1); !slices.Contains(got, want) {
		t.Fatalf("findings of the insecure commit: %v, want %q", got, want)
	}
	if got := rules(c2); slices.Contains(got, want) {
		t.Fatalf("the fixed commit kept the finding: %v", got)
	}

	// Off, a build stores nothing.
	s2 := New(cg, findings.New(d.App, cg), treeGit{trees: map[string]map[string]string{c1: insecure}})
	r2 := server.GraphRepo{RepoKey: server.RepoKey{ID: uuid.New().String()}, OrgID: org.String()}
	if _, err := s2.Build(ctx, server.GraphBuild{Repo: r2, Name: "w2", Branch: "main", Commit: c1}); err != nil {
		t.Fatal(err)
	}
	if list, err := s2.Findings(ctx, r2, api.ListGraphFindingsParams{Ref: "main"}); err != nil || len(list.Findings) != 0 {
		t.Fatalf("analysis off stored %+v (%v)", list.Findings, err)
	}
}
