package integration

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/rpc"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// externalRefs lists "src kind package@version target" for the graph.
func (f *graphFixture) externalRefs(t *testing.T, p access.Caller, graph uuid.UUID) []string {
	t.Helper()
	var out []string
	err := postgres.WithActorReadTx(context.Background(), f.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Query(context.Background(), `
SELECT n.key || ' ' || x.kind || ' ' || x.package || '@' || x.version || ' ' || x.target_key || ' ' || coalesce(x.line, 0)
FROM code_external_refs x JOIN code_nodes n ON n.id = x.src WHERE x.graph_id = $1 AND x.origin_path = n.file_path`, graph)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func withExternal(f codegraph.File, src, target string, line int) codegraph.File {
	f.ExternalRefs = append(f.ExternalRefs, codegraph.ExternalRef{Src: f.Path + "::" + src, Kind: "calls",
		Ecosystem: "go", Package: "github.com/spf13/cobra", Version: "v1.8.1", Target: target, Line: line})
	return f
}

// TestCodeGraphExternalRefsIngest: external references are stored with the
// file that produced them and replaced, kept or removed with it, like
// edges.
func TestCodeGraphExternalRefsIngest(t *testing.T) {
	f := newGraphFixture(t)
	files := repoV1()
	files[0] = withExternal(files[0], "main", ".::CheckErr", 4)
	files[1] = withExternal(withExternal(files[1], "Run", ".::Command.Execute", 7), "Helper", "doc::GenMarkdownTree", 0)
	// Through the wire form, as a client sends it.
	pb, err := rpc.IngestRequest("", codegraph.IngestInput{Commit: c1, Full: true, Files: files})
	if err != nil {
		t.Fatal(err)
	}
	in := rpc.IngestInput(pb)
	r1 := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: in.Files})
	if r1.ExternalRefsWritten != 3 || r1.EdgesWritten != 6 {
		t.Fatalf("first ingest: %+v", r1)
	}
	want := []string{
		"lib.go::Helper calls github.com/spf13/cobra@v1.8.1 doc::GenMarkdownTree 0",
		"lib.go::Run calls github.com/spf13/cobra@v1.8.1 .::Command.Execute 7",
		"main.go::main calls github.com/spf13/cobra@v1.8.1 .::CheckErr 4",
	}
	if got := f.externalRefs(t, f.writer, r1.GraphID); !slices.Equal(got, want) {
		t.Fatalf("after full ingest:\n got %v\nwant %v", got, want)
	}

	// Commit 2: lib.go drops Helper and Run's use moves; main.go is not
	// re-extracted, so its reference stays.
	lib := withExternal(goFile("lib.go", []string{"Run"}, nil), "Run", ".::Command.Execute", 9)
	r2 := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Files: []codegraph.File{lib}})
	if r2.ExternalRefsWritten != 1 {
		t.Fatalf("second ingest: %+v", r2)
	}
	want = []string{
		"lib.go::Run calls github.com/spf13/cobra@v1.8.1 .::Command.Execute 9",
		"main.go::main calls github.com/spf13/cobra@v1.8.1 .::CheckErr 4",
	}
	if got := f.externalRefs(t, f.writer, r2.GraphID); !slices.Equal(got, want) {
		t.Fatalf("after incremental ingest:\n got %v\nwant %v", got, want)
	}

	// Commit 3: main.go is deleted.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c3, BaseCommit: c2, Removed: []string{"main.go"}})
	if got := f.externalRefs(t, f.writer, r2.GraphID); !slices.Equal(got, want[:1]) {
		t.Fatalf("after removing main.go: %v", got)
	}

	// A full re-ingest without any replaces them all.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c4, BaseCommit: c3, Full: true, Files: repoV1()})
	if got := f.externalRefs(t, f.writer, r2.GraphID); len(got) != 0 {
		t.Fatalf("after a full ingest without references: %v", got)
	}

	// A binding names the function handed over, which may be in another
	// file; it goes when that function does.
	main := goFile("main.go", []string{"main"}, nil)
	main.ExternalRefs = []codegraph.ExternalRef{{Src: "main.go::main", Kind: "binds", Ecosystem: "go", Package: "github.com/spf13/cobra",
		Version: "v1.8.1", Target: ".::Command.RunE", Bound: "lib.go::Run"}}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, BaseCommit: c4, Files: []codegraph.File{main}})
	var bound string
	if err := f.db.Admin.QueryRow(context.Background(), `SELECT n.key FROM code_external_refs x JOIN code_nodes n ON n.id = x.bound_node
WHERE x.graph_id = $1 AND x.kind = 'binds'`, r2.GraphID).Scan(&bound); err != nil || bound != "lib.go::Run" {
		t.Fatalf("binding: %q %v", bound, err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Removed: []string{"lib.go"}})
	var n int
	if err := f.db.Admin.QueryRow(context.Background(), `SELECT count(*) FROM code_external_refs WHERE graph_id = $1 AND kind = 'binds'`,
		r2.GraphID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("binding after its function went: %d %v", n, err)
	}

	// A reference whose source is another file's node is refused.
	bad := goFile("x.go", []string{"X"}, nil)
	bad.ExternalRefs = []codegraph.ExternalRef{{Src: "lib.go::Run", Kind: "calls", Ecosystem: "go", Package: "m", Target: ".::X"}}
	if _, err := f.graphs.Ingest(context.Background(), f.writer, codegraph.IngestInput{RepoID: testdb.RepoID("acme/platform/payments"), OrgID: testdb.OrgID("acme/platform/payments"),
		Repo: "payments-api", Ref: "main", Extractor: "codeboard/1", Commit: c3, BaseCommit: c2, Files: []codegraph.File{bad}}); err == nil {
		t.Fatal("a reference from another file's node was accepted")
	}
}
