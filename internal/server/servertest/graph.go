package servertest

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
	"github.com/hyperspike/hagane/internal/server"
)

// GraphDB is a fresh code graph database (internal/codeboard/testdb), with
// the graph's and findings' services on its web-facing role. It skips t
// without TEST_DATABASE_URL (make graph-db; make test-graph sets it).
func GraphDB(t testing.TB) (*codegraph.Service, *findings.Service) {
	t.Helper()
	cg, fs, _ := GraphTestDB(t)
	return cg, fs
}

// GraphTestDB is GraphDB with the database itself, for its other roles'
// pools (the reference worker's, the operator's).
func GraphTestDB(t testing.TB) (*codegraph.Service, *findings.Service, *testdb.DB) {
	t.Helper()
	d := testdb.NewDB(t)
	cg := codegraph.NewService(d.App)
	return cg, findings.New(d.App, cg), d
}

// IngestGraph writes a branch graph of a Hagane repo as the builder would,
// with a write grant on that repo alone.
func IngestGraph(t testing.TB, g *codegraph.Service, repo, org, name, branch, commit string, files []codegraph.File) {
	t.Helper()
	AdvanceGraph(t, g, repo, org, name, branch, "", commit, files)
}

// AdvanceGraph is IngestGraph for a branch whose graph is at base: it
// replaces that graph with files at commit.
func AdvanceGraph(t testing.TB, g *codegraph.Service, repo, org, name, branch, base, commit string, files []codegraph.File) {
	t.Helper()
	id, oid := uuid.MustParse(repo), uuid.MustParse(org)
	builder := access.Caller{ID: uuid.New(), Kind: "service", DisplayName: "graph builder",
		Grants: access.Grants{WriteRepos: []uuid.UUID{id}, ReadOrgs: []uuid.UUID{oid}}}
	if _, err := g.Ingest(context.Background(), builder, codegraph.IngestInput{RepoID: id, OrgID: oid, Repo: name, Ref: branch,
		Commit: commit, BaseCommit: base, Full: true, Extractor: "hagane-test/1", Files: files}); err != nil {
		t.Fatalf("servertest: ingest %s@%s: %v", name, branch, err)
	}
}

// GoFile is a Go file's graph: a file node, a function node per name (10
// lines each, from line 1), and a calls edge from each of calls' keys to
// its value (keys are function names in this file; values are full keys,
// path::name).
func GoFile(path string, funcs []string, calls map[string]string) codegraph.File {
	f := codegraph.File{Path: path, Language: "go", Nodes: []codegraph.Node{{Key: path, Kind: "file", Name: path}}}
	for i, fn := range funcs {
		key := path + "::" + fn
		f.Nodes = append(f.Nodes, codegraph.Node{Key: key, Kind: "function", Name: fn, StartLine: i*10 + 1, EndLine: i*10 + 5,
			Signature: "func " + fn + "()"})
		f.Edges = append(f.Edges, codegraph.Edge{Src: path, Dst: key, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
	}
	for src, dst := range calls {
		f.Edges = append(f.Edges, codegraph.Edge{Src: path + "::" + src, Dst: dst, Kind: "calls",
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: 3})
	}
	return f
}

// IndexGraphText indexes the text of a branch graph's tree at commit, as
// a build does after ingesting the graph (codegraph.IndexText), reading
// the tree from git.
func IndexGraphText(t testing.TB, g *codegraph.Service, git server.Git, repo, org, branch, commit string) {
	t.Helper()
	id, oid := uuid.MustParse(repo), uuid.MustParse(org)
	rc, _, err := git.Archive(server.AsService(context.Background()), server.RepoKey{ID: repo}, commit)
	if err != nil {
		t.Fatalf("servertest: archive %s@%s: %v", repo, commit, err)
	}
	defer func() { _ = rc.Close() }()
	fsys := fstest.MapFS{}
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("servertest: archive %s@%s: %v", repo, commit, err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(tr) // #nosec G110 -- a test helper reading the archive of a repo its own test made
		if err != nil {
			t.Fatal(err)
		}
		fsys[path.Clean(strings.TrimPrefix(h.Name, "./"))] = &fstest.MapFile{Data: data}
	}
	builder := access.Caller{ID: uuid.New(), Kind: "service", DisplayName: "graph builder",
		Grants: access.Grants{WriteRepos: []uuid.UUID{id}, ReadOrgs: []uuid.UUID{oid}}}
	if _, err := g.IndexText(context.Background(), builder, id, branch, commit, fsys); err != nil {
		t.Fatalf("servertest: index text %s@%s: %v", repo, branch, err)
	}
}
