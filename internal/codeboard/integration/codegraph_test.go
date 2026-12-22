package integration

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

const (
	c1 = "1111111111111111111111111111111111111111"
	c2 = "2222222222222222222222222222222222222222"
	c3 = "3333333333333333333333333333333333333333"
	c4 = "4444444444444444444444444444444444444444"
)

// A three-file Go repository: main.go calls lib.Run and lib.Helper;
// lib.Run calls util.Clean.
func goFile(path string, funcs []string, calls map[string]string) codegraph.File {
	f := codegraph.File{Path: path, Language: "go", Nodes: []codegraph.Node{{Key: path, Kind: "file", Name: path}}}
	for i, fn := range funcs {
		key := path + "::" + fn
		f.Nodes = append(f.Nodes, codegraph.Node{Key: key, Kind: "function", Name: fn, StartLine: i*10 + 1, EndLine: i*10 + 5})
		f.Edges = append(f.Edges, codegraph.Edge{Src: path, Dst: key, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
	}
	for src, dst := range calls {
		f.Edges = append(f.Edges, codegraph.Edge{Src: path + "::" + src, Dst: dst, Kind: "calls",
			Provenance: codegraph.ProvenanceInferred, Confidence: 90, Line: 3})
	}
	return f
}

func repoV1() []codegraph.File {
	return []codegraph.File{
		goFile("main.go", []string{"main"}, map[string]string{"main": "lib.go::Run"}),
		goFile("lib.go", []string{"Run", "Helper"}, map[string]string{"Run": "util.go::Clean"}),
		goFile("util.go", []string{"Clean"}, nil),
	}
}

type graphFixture struct {
	*tree
	graphs *codegraph.Service
	writer access.Caller
}

func newGraphFixture(t *testing.T) *graphFixture {
	tr := newTree(t)
	return &graphFixture{tree: tr, graphs: codegraph.NewService(tr.pool),
		writer: tr.member(t, "Payments writer", "acme/platform/payments", testdb.Writer, false)}
}

func (f *graphFixture) ingest(t *testing.T, p access.Caller, in codegraph.IngestInput) codegraph.IngestResult {
	t.Helper()
	if in.RepoID == uuid.Nil {
		// A scope held repos by name; the tests that put two in payments
		// name the second, which is its own repo now (testdb's fixture).
		path := "acme/platform/payments"
		if slices.Contains([]string{"web", "ledger-api", "on", "off", "late"}, in.Repo) {
			path += "#" + in.Repo
		}
		in.RepoID, in.OrgID = testdb.RepoID(path), testdb.OrgID(path)
	}
	if in.Repo == "" {
		in.Repo, in.Ref, in.Extractor = "payments-api", "main", "codeboard/1"
	}
	res, err := f.graphs.Ingest(context.Background(), p, in)
	if err != nil {
		t.Fatalf("ingest %s: %v", in.Commit, err)
	}
	return res
}

// nodeIDs maps key -> id for the graph, read as the app role.
func (f *graphFixture) nodeIDs(t *testing.T, p access.Caller, graph uuid.UUID) map[string]uuid.UUID {
	t.Helper()
	out := map[string]uuid.UUID{}
	err := postgres.WithActorReadTx(context.Background(), f.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Query(context.Background(), `SELECT key, id FROM code_nodes WHERE graph_id = $1`, graph)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k string
			var id uuid.UUID
			if err := rows.Scan(&k, &id); err != nil {
				return err
			}
			out[k] = id
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// edges lists "src -kind-> dst" by key for the graph.
func (f *graphFixture) edges(t *testing.T, p access.Caller, graph uuid.UUID) []string {
	t.Helper()
	var out []string
	err := postgres.WithActorReadTx(context.Background(), f.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Query(context.Background(), `
SELECT s.key || ' -' || e.kind || '-> ' || d.key FROM code_edges e
JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst WHERE e.graph_id = $1`, graph)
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

// reachable lists the keys pgGraph reaches from seed along outgoing edges,
// through cb_graph_traverse (migration 00051), as codegraph does.
func (f *graphFixture) reachable(t *testing.T, p access.Caller, seed uuid.UUID) []string {
	t.Helper()
	var out []string
	err := postgres.WithActorReadTx(context.Background(), f.pool, p.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Query(context.Background(), `
SELECT n.key FROM cb_graph_traverse((SELECT graph_id FROM code_nodes WHERE id = $1), $1, 10, NULL, 'out', 1000) t
JOIN code_nodes n ON n.id = t.node_id`, seed)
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

func TestCodeGraphFullThenIncrementalIngest(t *testing.T) {
	f := newGraphFixture(t)

	r1 := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	if r1.StateVersion != 2 || r1.NodesWritten != 7 || r1.EdgesWritten != 6 || r1.EdgesUnresolved != 0 {
		t.Fatalf("first ingest: %+v", r1)
	}
	ids1 := f.nodeIDs(t, f.writer, r1.GraphID)
	if got := f.reachable(t, f.writer, ids1["main.go::main"]); !slices.Equal(got,
		[]string{"lib.go::Run", "main.go::main", "util.go::Clean"}) {
		t.Fatalf("pgGraph reach from main after full ingest = %v", got)
	}

	// Commit 2: lib.go drops Helper and Run now calls util.Trim instead of
	// util.Clean; util.go renames Clean to Trim; main.go is unchanged.
	r2 := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Files: []codegraph.File{
		goFile("lib.go", []string{"Run"}, map[string]string{"Run": "util.go::Trim"}),
		goFile("util.go", []string{"Trim"}, nil),
	}})
	if r2.StateVersion != 3 || r2.FilesChanged != 2 || r2.NodesDeleted != 2 {
		t.Fatalf("second ingest: %+v", r2)
	}
	ids2 := f.nodeIDs(t, f.writer, r2.GraphID)
	for _, k := range []string{"main.go", "main.go::main", "lib.go", "lib.go::Run", "util.go"} {
		if ids2[k] != ids1[k] {
			t.Errorf("node %s changed id across an incremental ingest", k)
		}
	}
	for _, k := range []string{"lib.go::Helper", "util.go::Clean"} {
		if _, ok := ids2[k]; ok {
			t.Errorf("stale node %s survived", k)
		}
	}
	want := []string{
		"lib.go -contains-> lib.go::Run",
		"lib.go::Run -calls-> util.go::Trim",
		"main.go -contains-> main.go::main",
		// main.go was not re-extracted; its edge into lib.go survives
		// because lib.go::Run kept its id.
		"main.go::main -calls-> lib.go::Run",
		"util.go -contains-> util.go::Trim",
	}
	if got := f.edges(t, f.writer, r2.GraphID); !slices.Equal(got, want) {
		t.Fatalf("edges after incremental ingest:\n got %v\nwant %v", got, want)
	}
	if got := f.reachable(t, f.writer, ids2["main.go::main"]); !slices.Equal(got,
		[]string{"lib.go::Run", "main.go::main", "util.go::Trim"}) {
		t.Fatalf("pgGraph reach from main after incremental ingest = %v (sync not applied?)", got)
	}

	// Commit 3: util.go is deleted. The edge into it goes with it.
	r3 := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c3, BaseCommit: c2, Removed: []string{"util.go"}})
	if r3.FilesRemoved != 1 || r3.NodesDeleted != 2 {
		t.Fatalf("third ingest: %+v", r3)
	}
	if got := f.reachable(t, f.writer, ids2["main.go::main"]); !slices.Equal(got, []string{"lib.go::Run", "main.go::main"}) {
		t.Fatalf("pgGraph reach from main after removal = %v", got)
	}

	// The ingest log records all three commits.
	var commits int
	if err := f.db.Admin.QueryRow(context.Background(),
		`SELECT count(*) FROM code_graph_commits WHERE graph_id = $1`, r1.GraphID).Scan(&commits); err != nil {
		t.Fatal(err)
	}
	if commits != 3 {
		t.Fatalf("logged %d commits, want 3", commits)
	}
}

func TestCodeGraphFullReingestReplacesEverything(t *testing.T) {
	f := newGraphFixture(t)
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Full: true, Files: []codegraph.File{
		goFile("main.go", []string{"main"}, nil),
	}})
	if r.NodesDeleted != 5 {
		t.Fatalf("full re-ingest deleted %d nodes, want 5", r.NodesDeleted)
	}
	if got := f.edges(t, f.writer, r.GraphID); !slices.Equal(got, []string{"main.go -contains-> main.go::main"}) {
		t.Fatalf("edges after full re-ingest = %v", got)
	}
	// A full ingest with no files empties the graph.
	r = f.ingest(t, f.writer, codegraph.IngestInput{Commit: c3, BaseCommit: c2, Full: true})
	if got := f.nodeIDs(t, f.writer, r.GraphID); len(got) != 0 {
		t.Fatalf("empty full ingest left %d nodes", len(got))
	}
}

func TestCodeGraphIngestConcurrencyAndOrdering(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	in := func(commit, base string, full bool) codegraph.IngestInput {
		return codegraph.IngestInput{RepoID: testdb.RepoID("acme/platform/payments"), OrgID: testdb.OrgID("acme/platform/payments"), Repo: "payments-api", Ref: "main", Extractor: "codeboard/1",
			Commit: commit, BaseCommit: base, Full: full, Files: []codegraph.File{goFile("main.go", []string{"main"}, nil)}}
	}
	_, err := f.graphs.Ingest(ctx, f.writer, in(c1, "", false))
	var ve *access.ValidationError
	if !errors.As(err, &ve) || !strings.Contains(err.Error(), "full extraction") {
		t.Fatalf("incremental first ingest: %v", err)
	}
	f.ingest(t, f.writer, in(c1, "", true))
	for _, base := range []string{"", c3} {
		_, err = f.graphs.Ingest(ctx, f.writer, in(c2, base, false))
		var ce *codegraph.ConflictError
		// The extractor is reported too, so a client whose commit is the
		// head can tell whether the graph holds its own output.
		if !errors.As(err, &ce) || ce.CurrentHead != c1 || ce.CurrentExtractor != "codeboard/1" {
			t.Fatalf("ingest based on %q against head c1: %v", base, err)
		}
		if strings.Contains(err.Error(), "built by extractor") {
			t.Fatalf("a moved head reported as an extractor conflict: %v", err)
		}
	}
	// An incremental ingest from a different extractor is a conflict too:
	// its output cannot be patched onto this one's.
	other2 := in(c2, c1, false)
	other2.Extractor = "codeboard/2"
	_, err = f.graphs.Ingest(ctx, f.writer, other2)
	var xe *codegraph.ConflictError
	if !errors.As(err, &xe) || xe.CurrentExtractor != "codeboard/1" || xe.CurrentHead != c1 {
		t.Fatalf("incremental ingest from another extractor: %v", err)
	}
	// An older extractor does not replace the graph of the same commit (two
	// clients on different builds would take turns rewriting it in full);
	// a newer one does.
	older := in(c1, c1, true)
	older.Extractor = "codeboard/0"
	_, err = f.graphs.Ingest(ctx, f.writer, older)
	if !errors.As(err, &xe) || xe.CurrentExtractor != "codeboard/1" || xe.CurrentHead != c1 {
		t.Fatalf("full ingest of the head commit by an older extractor: %v", err)
	}
	newer := in(c1, c1, true)
	newer.Extractor = "codeboard/2"
	f.ingest(t, f.writer, newer)
	older.Extractor = "codeboard/1"
	if _, err = f.graphs.Ingest(ctx, f.writer, older); !errors.As(err, &xe) || xe.CurrentExtractor != "codeboard/2" {
		t.Fatalf("the replaced extractor took the graph back: %v", err)
	}
	// Other branches of the same repository are independent graphs.
	other := in(c2, "", true)
	other.Ref = "feature/x"
	if r := f.ingest(t, f.writer, other); r.StateVersion != 2 {
		t.Fatalf("new branch graph state version %d", r.StateVersion)
	}
}

func TestCodeGraphUnresolvedEdgesAreDropped(t *testing.T) {
	f := newGraphFixture(t)
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{
		goFile("main.go", []string{"main"}, map[string]string{"main": "vendor/x.go::Missing"}),
	}})
	if r.EdgesUnresolved != 1 || r.EdgesWritten != 1 {
		t.Fatalf("unresolved=%d written=%d, want 1 and 1", r.EdgesUnresolved, r.EdgesWritten)
	}
}

func TestCodeGraphIngestStoresRedactedText(t *testing.T) {
	f := newGraphFixture(t)
	file := goFile("main.go", []string{"main"}, nil)
	file.Nodes[1].Summary = "Uses ghp_1234567890abcdefghijklmnopqrstuvwxyz12 to call GitHub."
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{file}})
	if r.FieldsRedacted != 1 {
		t.Fatalf("redacted %d fields, want 1", r.FieldsRedacted)
	}
	var stored int
	if err := f.db.Admin.QueryRow(context.Background(),
		`SELECT count(*) FROM code_nodes WHERE summary LIKE '%ghp_%'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatal("a credential-shaped summary was stored")
	}
}

func TestCodeGraphIngestAuthorization(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	reader := f.member(t, "Payments reader", "acme/platform/payments", testdb.Reader, false)
	billing := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	teamWriter := f.member(t, "Team writer", "acme/platform", testdb.Writer, true)
	in := codegraph.IngestInput{RepoID: testdb.RepoID("acme/platform/payments"), OrgID: testdb.OrgID("acme/platform/payments"), Repo: "payments-api", Ref: "main", Extractor: "codeboard/1",
		Commit: c1, Full: true, Files: repoV1()}

	for _, c := range []struct {
		who  access.Caller
		want error
	}{
		{reader, access.ErrForbidden},
		{billing, access.ErrNotFound}, // sibling project: hidden, not forbidden
	} {
		if _, err := f.graphs.Ingest(ctx, c.who, in); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.who.DisplayName, err, c.want)
		}
	}
	// A cascading writer on the team may ingest into the project.
	if _, err := f.graphs.Ingest(ctx, teamWriter, in); err != nil {
		t.Fatalf("cascading team writer: %v", err)
	}
	// Nothing the refused callers sent reached the graph.
	if n := len(f.nodeIDs(t, f.owner, f.graphID(t))); n != 7 {
		t.Fatalf("graph has %d nodes, want the 7 from the permitted ingest", n)
	}
}

func (f *graphFixture) graphID(t *testing.T) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := f.db.Admin.QueryRow(context.Background(), `SELECT id FROM code_graphs`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestCodeGraphConcurrentIngestsSerialize: two clients ingesting on the same
// base at once; the graph row lock makes exactly one win, and the other
// gets a conflict naming the new head.
func TestCodeGraphConcurrentIngestsSerialize(t *testing.T) {
	f := newGraphFixture(t)
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	errs := make(chan error, 2)
	for _, commit := range []string{c2, c3} {
		go func() {
			_, err := f.graphs.Ingest(context.Background(), f.writer, codegraph.IngestInput{
				RepoID: testdb.RepoID("acme/platform/payments"), OrgID: testdb.OrgID("acme/platform/payments"), Repo: "payments-api", Ref: "main", Extractor: "codeboard/1",
				Commit: commit, BaseCommit: c1, Files: []codegraph.File{goFile("util.go", []string{"Clean", "Other"}, nil)}})
			errs <- err
		}()
	}
	var ok, conflicts int
	for range 2 {
		err := <-errs
		var ce *codegraph.ConflictError
		switch {
		case err == nil:
			ok++
		case errors.As(err, &ce) && (ce.CurrentHead == c2 || ce.CurrentHead == c3):
			conflicts++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok != 1 || conflicts != 1 {
		t.Fatalf("%d succeeded and %d conflicted, want 1 and 1", ok, conflicts)
	}
}

// TestCodeGraphMaintenanceAfterIngest: the graph worker refreshes degrees
// of changed graphs, clears their marks and runs pgGraph maintenance;
// with nothing changed, a pass does no work.
func TestCodeGraphMaintenanceAfterIngest(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	m := codegraph.NewMaintainer(f.db.Graph)
	t.Cleanup(m.Close)
	if st, err := db.New(f.db.Graph).CodeGraphsDueStats(ctx); err != nil || st.Due != 1 || st.OldestSeconds < 0 {
		t.Fatalf("due stats before the pass: %+v, %v", st, err)
	}

	res, err := m.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Graphs != 1 || !res.Maintained || res.NodesUpdate == 0 {
		t.Fatalf("first pass: %+v", res)
	}
	// Maintenance prunes the sync log it folded in. Before, no backend
	// held a heartbeat, so pgGraph never pruned and the log only grew.
	// pgGraph also waits until every transaction in the cluster is newer
	// than the published generation, so the prune may take a later pass.
	syncLog := func(when string, res codegraph.PassResult) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); res.SyncLogFloor == 0 && time.Now().Before(deadline); {
			time.Sleep(100 * time.Millisecond)
			var err error
			if res, err = m.RunOnce(ctx); err != nil {
				t.Fatalf("%s: prune pass: %v", when, err)
			}
		}
		var n int64
		if err := f.db.Admin.QueryRow(ctx, `SELECT count(*) FROM graph._sync_log`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 || res.SyncLogFloor <= 0 {
			t.Fatalf("%s: %d sync log rows left, floor %d", when, n, res.SyncLogFloor)
		}
	}
	syncLog("first pass", res)
	// The graph role reads its backlog for metrics: nothing is due now.
	if st, err := db.New(f.db.Graph).CodeGraphsDueStats(ctx); err != nil || st.Due != 0 {
		t.Fatalf("due stats as the graph role: %+v, %v", st, err)
	}
	var due bool
	degrees := map[string]int{}
	if err := f.db.Admin.QueryRow(ctx, `SELECT analytics_due FROM code_graphs WHERE id = $1`, r.GraphID).Scan(&due); err != nil {
		t.Fatal(err)
	}
	rows, err := f.db.Admin.Query(ctx, `SELECT key, degree FROM code_nodes WHERE graph_id = $1`, r.GraphID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		var d int
		if err := rows.Scan(&k, &d); err != nil {
			t.Fatal(err)
		}
		degrees[k] = d
	}
	if due {
		t.Error("analytics_due still set after a pass")
	}
	// lib.go::Run: contained by lib.go, called by main, calls util.Clean.
	for k, want := range map[string]int{"lib.go::Run": 3, "lib.go": 2, "util.go::Clean": 2, "main.go::main": 2, "lib.go::Helper": 1} {
		if degrees[k] != want {
			t.Errorf("degree of %s = %d, want %d", k, degrees[k], want)
		}
	}
	if res, err := m.RunOnce(ctx); err != nil || res.Graphs != 0 || res.Maintained {
		t.Fatalf("idle pass: %+v, %v", res, err)
	}

	// The next ingest marks the graph again; traversal stays correct.
	// A reader traverses (and so replays) between passes; after the next
	// ingest and prune it still reads the new graph, reloading the
	// generation maintenance published rather than replaying pruned rows.
	ids := f.nodeIDs(t, f.writer, r.GraphID)
	if got := f.reachable(t, f.writer, ids["main.go::main"]); len(got) == 0 {
		t.Fatalf("reach before the second ingest = %v", got)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Removed: []string{"util.go"}})
	res, err = m.RunOnce(ctx)
	if err != nil || res.Graphs != 1 || !res.Maintained {
		t.Fatalf("pass after second ingest: %+v, %v", res, err)
	}
	syncLog("pass after second ingest", res)
	ids = f.nodeIDs(t, f.writer, r.GraphID)
	if got := f.reachable(t, f.writer, ids["main.go::main"]); !slices.Equal(got, []string{"lib.go::Run", "main.go::main"}) {
		t.Fatalf("reach after maintenance = %v", got)
	}
}

// TestCodeGraphMaintenanceWaitsForBacklog: with MaintainAfter and
// MaintainRows set, the worker does not rebuild every repository's
// projection after each ingest. A change below both waits; traversals see
// it meanwhile, replaying the sync log. A backlog of MaintainRows or a
// change MaintainAfter old is folded in.
func TestCodeGraphMaintenanceWaitsForBacklog(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	r := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	m := codegraph.NewMaintainer(f.db.Graph)
	t.Cleanup(m.Close)
	m.MaintainAfter, m.MaintainRows = time.Hour, 1_000_000
	// The first maintenance runs whatever the backlog: the worker's own
	// connection has no engine yet to measure it with.
	if res, err := m.RunOnce(ctx); err != nil || !res.Maintained || res.Held {
		t.Fatalf("first pass: %+v, %v", res, err)
	}

	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Removed: []string{"util.go"}})
	res, err := m.RunOnce(ctx)
	if err != nil || res.Graphs != 1 || res.Maintained || !res.Held || res.PendingSyncRows == 0 {
		t.Fatalf("pass with a small, new backlog: %+v, %v", res, err)
	}
	ids := f.nodeIDs(t, f.writer, r.GraphID)
	if got := f.reachable(t, f.writer, ids["main.go::main"]); !slices.Equal(got, []string{"lib.go::Run", "main.go::main"}) {
		t.Fatalf("reach with the change still pending = %v", got)
	}
	// Held changes stay pending on later passes with nothing new.
	if res, err := m.RunOnce(ctx); err != nil || res.Maintained || !res.Held {
		t.Fatalf("idle pass with a held backlog: %+v, %v", res, err)
	}
	m.MaintainRows = res.PendingSyncRows
	if res, err := m.RunOnce(ctx); err != nil || !res.Maintained || res.Held {
		t.Fatalf("pass with a backlog of MaintainRows: %+v, %v", res, err)
	}

	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c3, BaseCommit: c2, Files: []codegraph.File{goFile("util.go", []string{"Clean"}, nil)}})
	m.MaintainRows = 1_000_000
	if res, err := m.RunOnce(ctx); err != nil || !res.Held {
		t.Fatalf("pass after the third ingest: %+v, %v", res, err)
	}
	m.MaintainAfter = time.Nanosecond
	if res, err := m.RunOnce(ctx); err != nil || !res.Maintained {
		t.Fatalf("pass once the change is MaintainAfter old: %+v, %v", res, err)
	}
}

// A graph whose analytics refresh fails keeps its mark and backs off; the
// other graphs claimed in the same pass are still refreshed and cleared.
func TestCodeGraphMaintenanceIsolatesFailingGraph(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	good := f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	bad := f.ingest(t, f.writer, codegraph.IngestInput{Repo: "ledger-api", Ref: "main", Extractor: "codeboard/1",
		Commit: c1, Full: true, Files: repoV1()})
	// Storing the bad graph's layout fails, as it did against a database
	// missing code_graph_layouts.
	if _, err := f.db.Admin.Exec(ctx, `
CREATE FUNCTION test_fail_layout() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'layout refused for test'; END $$;
CREATE TRIGGER test_fail_layout BEFORE INSERT OR UPDATE ON code_graph_layouts
FOR EACH ROW WHEN (NEW.graph_id = '`+bad.GraphID.String()+`') EXECUTE FUNCTION test_fail_layout();`); err != nil {
		t.Fatal(err)
	}
	due := func(id uuid.UUID) bool {
		t.Helper()
		var d bool
		if err := f.db.Admin.QueryRow(ctx, `SELECT analytics_due FROM code_graphs WHERE id = $1`, id).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}

	m := codegraph.NewMaintainer(f.db.Graph)
	res, err := m.RunOnce(ctx)
	if err != nil {
		t.Fatalf("pass with a failing graph: %v", err)
	}
	if res.Graphs != 1 || res.NodesUpdate == 0 || !res.Maintained {
		t.Fatalf("pass with a failing graph: %+v", res)
	}
	if len(res.Failed) != 1 || res.Failed[0].Graph != bad.GraphID || res.Failed[0].RetryIn != codegraph.RetryMin ||
		!strings.Contains(res.Failed[0].Err.Error(), "refresh layout") {
		t.Fatalf("failures = %+v", res.Failed)
	}
	if due(good.GraphID) || !due(bad.GraphID) {
		t.Fatalf("due after the pass: good %v, bad %v; want false, true", due(good.GraphID), due(bad.GraphID))
	}
	// The failed graph's other analytics were rolled back with it.
	var degrees int
	if err := f.db.Admin.QueryRow(ctx, `SELECT count(*) FROM code_nodes WHERE graph_id = $1 AND degree > 0`, bad.GraphID).Scan(&degrees); err != nil {
		t.Fatal(err)
	}
	if degrees != 0 {
		t.Errorf("%d nodes of the failed graph have degrees", degrees)
	}

	// Backing off: the next pass does not claim it again.
	if res, err := m.RunOnce(ctx); err != nil || res.Graphs != 0 || len(res.Failed) != 0 {
		t.Fatalf("pass during backoff: %+v, %v", res, err)
	}

	// Once the fault is gone, a retry refreshes and clears it.
	if _, err := f.db.Admin.Exec(ctx, `DROP TRIGGER test_fail_layout ON code_graph_layouts`); err != nil {
		t.Fatal(err)
	}
	if res, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil || res.Graphs != 1 || len(res.Failed) != 0 {
		t.Fatalf("retry after the fault: %+v, %v", res, err)
	}
	if due(bad.GraphID) {
		t.Error("failed graph still due after a successful retry")
	}
}

// Two clusters of files whose functions all call each other, joined by
// one call (ledger's Settle calls billing's Create), plus a file with no
// edges.
func communityRepo() []codegraph.File {
	var files []codegraph.File
	cluster := func(dir string, layout [][]string) {
		var keys []string
		first := len(files)
		for _, l := range layout {
			path := dir + "/" + l[0]
			files = append(files, goFile(path, l[1:], nil))
			for _, fn := range l[1:] {
				keys = append(keys, path+"::"+fn)
			}
		}
		for i, src := range keys {
			for _, dst := range keys[i+1:] {
				f := &files[first+slices.IndexFunc(files[first:], func(f codegraph.File) bool { return strings.HasPrefix(src, f.Path+"::") })]
				f.Edges = append(f.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: "calls", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
			}
		}
	}
	cluster("billing", [][]string{{"invoice.go", "Create", "Total", "Tax"}, {"tax.go", "Rate", "Round"}})
	cluster("ledger", [][]string{{"post.go", "Post", "Close", "Sum", "Settle"}, {"book.go", "Open", "Balance"}})
	files[2].Edges = append(files[2].Edges, codegraph.Edge{Src: "ledger/post.go::Settle", Dst: "billing/invoice.go::Create",
		Kind: "calls", Provenance: codegraph.ProvenanceInferred, Confidence: 90})
	return append(files, goFile("misc/lonely.go", nil, nil))
}

func TestCodeGraphCommunities(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: communityRepo()})

	// Before the worker runs, the graph has no communities yet.
	g, cs, err := f.graphs.Communities(ctx, f.writer, ref, 0)
	if err != nil || len(cs) != 0 || !g.AnalyticsPending {
		t.Fatalf("before analytics: %v %v pending=%v", cs, err, g.AnalyticsPending)
	}
	m := codegraph.NewMaintainer(f.db.Graph)
	res, err := m.RunOnce(ctx)
	if err != nil || res.CommunityUpdates != 15 {
		t.Fatalf("first pass: %+v, %v (want 15 nodes placed: all but misc/lonely.go)", res, err)
	}
	_, cs, err = f.graphs.Communities(ctx, f.writer, ref, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 {
		t.Fatalf("communities: %+v", cs)
	}
	ledger, billing := cs[0], cs[1]
	if ledger.Directory != "ledger" || ledger.Size != 8 || ledger.Files != 2 ||
		billing.Directory != "billing" || billing.Size != 7 || billing.Files != 2 {
		t.Fatalf("communities: %+v", cs)
	}
	if !strings.HasPrefix(ledger.Label, "ledger: ") || len(ledger.Top) != 5 || strings.HasSuffix(ledger.Top[0], ".go") {
		t.Fatalf("ledger label %q, top %v", ledger.Label, ledger.Top)
	}

	// By node: members most-connected first, and the one call into billing.
	_, d, err := f.graphs.Community(ctx, f.writer, ref, nil, "ledger/post.go::Settle", 3)
	if err != nil {
		t.Fatal(err)
	}
	if d.Community.ID != ledger.ID || len(d.Members) != 3 || !d.Capped ||
		!slices.IsSortedFunc(d.Members, func(a, b codegraph.NodeView) int { return b.Degree - a.Degree }) {
		t.Fatalf("ledger detail: %+v", d)
	}
	if len(d.Linked) != 1 || d.Linked[0].ID != billing.ID || d.Linked[0].Edges != 1 || d.Linked[0].Label != billing.Label {
		t.Fatalf("ledger links: %+v", d.Linked)
	}
	id := billing.ID
	if _, d, err = f.graphs.Community(ctx, f.writer, ref, &id, "", 0); err != nil || len(d.Members) != 7 || d.Capped {
		t.Fatalf("billing by number: %+v, %v", d, err)
	}
	var invalid *access.ValidationError
	if _, _, err := f.graphs.Community(ctx, f.writer, ref, nil, "misc/lonely.go", 0); !errors.As(err, &invalid) {
		t.Fatalf("isolated node: %v", err)
	}
	missing := 99
	if _, _, err := f.graphs.Community(ctx, f.writer, ref, &missing, "", 0); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("unknown community: %v", err)
	}
	outsider := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	if _, _, err := f.graphs.Communities(ctx, outsider, ref, 0); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}

	// A new billing file joins billing's community; numbers are kept, and
	// only the new nodes are written.
	discount := goFile("billing/discount.go", []string{"Apply"}, map[string]string{"Apply": "billing/invoice.go::Total"})
	for _, dst := range []string{"billing/invoice.go::Tax", "billing/tax.go::Round"} {
		discount.Edges = append(discount.Edges, codegraph.Edge{Src: "billing/discount.go::Apply", Dst: dst, Kind: "calls",
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Files: []codegraph.File{discount}})
	if res, err := m.RunOnce(ctx); err != nil || res.CommunityUpdates != 2 {
		t.Fatalf("pass after adding a file: %+v, %v", res, err)
	}
	_, cs, err = f.graphs.Communities(ctx, f.writer, ref, 0)
	// billing is now the larger, so it lists first.
	if err != nil || len(cs) != 2 || cs[0].ID != billing.ID || cs[0].Size != 9 || cs[1].ID != ledger.ID {
		t.Fatalf("after adding a file: %+v, %v", cs, err)
	}

	// Removing the ledger files, and every edge of billing/discount.go: the
	// largest remaining community keeps billing's number (with one cluster
	// left, modularity splits it by file), and the now isolated file node
	// loses its community.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c3, BaseCommit: c2, Removed: []string{"ledger/post.go", "ledger/book.go"},
		Files: []codegraph.File{goFile("billing/discount.go", nil, nil)}})
	if _, err := m.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, cs, err = f.graphs.Communities(ctx, f.writer, ref, 0); err != nil || len(cs) == 0 || cs[0].ID != billing.ID {
		t.Fatalf("after removing ledger: %+v, %v", cs, err)
	}
	for _, c := range cs {
		if c.Directory != "billing" {
			t.Fatalf("community outside billing remains: %+v", c)
		}
	}
	if _, n, err := f.graphs.Node(ctx, f.writer, ref, "billing/discount.go", 0); err != nil || n.Node.Community != nil {
		t.Fatalf("isolated node kept a community: %+v, %v", n.Node, err)
	}
}

func TestCodeGraphReport(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	files := communityRepo()
	// ledger/book.go is generated: its functions are as connected as any,
	// but they are not hubs a newcomer should start from. Extractors mark
	// only the file node; ingest marks what it declares.
	if files[3].Path != "ledger/book.go" || files[3].Nodes[0].Key != files[3].Path {
		t.Fatalf("fixture: %s", files[3].Path)
	}
	files[3].Nodes[0].Attrs = map[string]any{"generated": true}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: files})

	// Before analytics: stats only.
	g, r, err := f.graphs.GraphReport(ctx, f.writer, ref)
	if err != nil || !g.AnalyticsPending || r.Stats.Files != 5 || len(r.Communities) != 0 || len(r.Surprises) != 0 {
		t.Fatalf("pending report: %+v, %v", r, err)
	}
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	g, r, err = f.graphs.GraphReport(ctx, f.writer, ref)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Hubs) == 0 || len(r.Communities) != 2 {
		t.Fatalf("hubs %v, communities %v", r.Hubs, r.Communities)
	}
	for _, h := range r.Hubs {
		if h.File == "ledger/book.go" {
			t.Errorf("generated code among the hubs: %s", h.Key)
		}
	}
	// graph_hubs leaves it out too, unless asked.
	inBook := func(hs []codegraph.NodeView) bool {
		return slices.ContainsFunc(hs, func(h codegraph.NodeView) bool { return h.File == "ledger/book.go" })
	}
	if _, hs, err := f.graphs.Hubs(ctx, f.writer, ref, 50, false, false, false); err != nil || len(hs) == 0 || inBook(hs) {
		t.Fatalf("hubs without plumbing: %v, %v", hs, err)
	}
	if _, hs, err := f.graphs.Hubs(ctx, f.writer, ref, 50, false, true, false); err != nil || !inBook(hs) {
		t.Fatalf("hubs with plumbing: %v, %v", hs, err)
	}
	// The one call between the clusters is the surprise.
	if len(r.Surprises) != 1 {
		t.Fatalf("surprises: %+v", r.Surprises)
	}
	s := r.Surprises[0]
	if s.Src.Key != "ledger/post.go::Settle" || s.Dst.Key != "billing/invoice.go::Create" || s.Kind != "calls" ||
		s.PairEdges != 1 || s.Expected < 10 || !strings.HasPrefix(s.Src.Label, "ledger") || !strings.Contains(s.Why, "1 edge(s)") {
		t.Fatalf("surprise: %+v", s)
	}
	tools := map[string]bool{}
	for _, q := range r.Questions {
		tools[q.Tool] = true
	}
	if !tools["graph_affected"] || !tools["graph_community"] || !tools["graph_node"] {
		t.Fatalf("questions: %+v", r.Questions)
	}
	if md := r.Markdown(g); !strings.Contains(md, "## Surprising connections") || !strings.Contains(md, "`ledger/post.go::Settle` calls") {
		t.Fatalf("markdown:\n%s", md)
	}
	outsider := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	if _, _, err := f.graphs.GraphReport(ctx, outsider, ref); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}
}

func TestCodeGraphQuery(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	_, r, err := f.graphs.Query(ctx, f.writer, ref, codegraph.QueryInput{Query: "How does Run clean up?"})
	if err != nil {
		t.Fatal(err)
	}
	var seeds []string
	for _, s := range r.Seeds {
		seeds = append(seeds, s.Key+"="+s.Match)
	}
	slices.Sort(seeds)
	if !slices.Equal(seeds, []string{"lib.go::Run=run", "util.go::Clean=clean"}) || r.Semantic {
		t.Fatalf("seeds: %v (semantic %v)", seeds, r.Semantic)
	}
	// Seeds first, then what they reach: main calls Run.
	for _, want := range []string{"lib.go::Run [function] lib.go:1", "util.go::Clean [function]", "main.go::main [function]",
		"lib.go::Run -calls-> util.go::Clean (inferred 90)", "main.go::main -calls-> lib.go::Run (inferred 90)"} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, r.Text)
		}
	}
	if strings.Index(r.Text, "main.go::main [") < strings.Index(r.Text, "util.go::Clean [") {
		t.Errorf("a seed should rank above a node one hop away:\n%s", r.Text)
	}
	// Depth 0: the seeds alone.
	if _, r0, err := f.graphs.Query(ctx, f.writer, ref, codegraph.QueryInput{Query: "run", Depth: -1}); err != nil || r0.Nodes < 1 {
		t.Fatalf("depth default: %+v, %v", r0, err)
	}
	// Following only calls never reaches the file nodes through contains.
	_, rc, err := f.graphs.Query(ctx, f.writer, ref, codegraph.QueryInput{Query: "run", EdgeKinds: []string{"calls"}})
	if err != nil || strings.Contains(rc.Text, "[file]") {
		t.Fatalf("calls only: %+v, %v", rc, err)
	}
	// Nothing matches: a hint, not an error.
	if _, rn, err := f.graphs.Query(ctx, f.writer, ref, codegraph.QueryInput{Query: "zebra quokka"}); err != nil ||
		rn.Nodes != 0 || !strings.Contains(rn.Text, "graph_find") {
		t.Fatalf("no match: %+v, %v", rn, err)
	}
	var invalid *access.ValidationError
	for _, in := range []codegraph.QueryInput{{Query: "  "}, {Query: "to be or"}, {Query: "run", HubPercentile: 101}} {
		if _, _, err := f.graphs.Query(ctx, f.writer, ref, in); !errors.As(err, &invalid) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	outsider := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	if _, _, err := f.graphs.Query(ctx, outsider, ref, codegraph.QueryInput{Query: "run"}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}
}

// TestCodeGraphQueryDFS: depth-first follows the best outgoing chain to
// the end before the next. Alpha calls C1 (sure) and B1 (inferred); C1
// calls C2. Best-first takes B1 (one hop) before C2 (two hops); DFS
// finishes Alpha -> C1 -> C2 first.
func TestCodeGraphQueryDFS(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	file := goFile("q.go", []string{"Alpha", "B1", "C1", "C2"}, nil)
	call := func(src, dst string, conf int) codegraph.Edge {
		return codegraph.Edge{Src: "q.go::" + src, Dst: "q.go::" + dst, Kind: "calls", Provenance: codegraph.ProvenanceInferred, Confidence: conf}
	}
	file.Edges = append(file.Edges, call("Alpha", "C1", 100), call("Alpha", "B1", 90), call("C1", "C2", 100))
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{file}})
	order := func(mode string) []string {
		t.Helper()
		_, r, err := f.graphs.Query(ctx, f.writer, ref, codegraph.QueryInput{Query: "alpha", Mode: mode, EdgeKinds: []string{"calls"}, Depth: 3})
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, line := range strings.Split(r.Text, "\n")[1:] {
			if line == "" || line == "edges:" {
				break
			}
			keys = append(keys, strings.Fields(line)[0])
		}
		return keys
	}
	if got := order(""); !slices.Equal(got, []string{"q.go::Alpha", "q.go::C1", "q.go::B1", "q.go::C2"}) {
		t.Errorf("best-first: %v", got)
	}
	if got := order(codegraph.QueryDFS); !slices.Equal(got, []string{"q.go::Alpha", "q.go::C1", "q.go::C2", "q.go::B1"}) {
		t.Errorf("depth-first: %v", got)
	}
	var invalid *access.ValidationError
	if _, _, err := f.graphs.Query(ctx, f.writer, ref, codegraph.QueryInput{Query: "alpha", Mode: "sideways"}); !errors.As(err, &invalid) {
		t.Errorf("bad mode: %v", err)
	}
}

// importer is a file node that imports other nodes.
func importer(path, lang string, test bool, imports ...string) codegraph.File {
	f := codegraph.File{Path: path, Language: lang, Nodes: []codegraph.Node{{Key: path, Kind: "file", Name: path}}}
	if test {
		f.Nodes[0].Attrs = map[string]any{"test": true}
	}
	for i, dst := range imports {
		f.Edges = append(f.Edges, codegraph.Edge{Src: path, Dst: dst, Kind: "imports", Provenance: codegraph.ProvenanceExtracted,
			Confidence: 100, Line: i + 1})
	}
	return f
}

func TestCodeGraphImportCycles(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	goPkg := func(pkg, file, imports string) codegraph.File {
		g := importer(file, "go", false, imports)
		g.Nodes = append(g.Nodes, codegraph.Node{Key: pkg, Kind: "package", Name: pkg})
		g.Edges = append(g.Edges, codegraph.Edge{Src: pkg, Dst: file, Kind: "contains", Provenance: codegraph.ProvenanceExtracted, Confidence: 100})
		return g
	}
	files := []codegraph.File{
		// Python: a <-> b, and c only imports into the cycle.
		importer("a.py", "python", false, "b.py"),
		importer("b.py", "python", false, "a.py"),
		importer("c.py", "python", false, "a.py"),
		// Go: packages p1 and p2 import each other through their files.
		goPkg("p1", "p1/a.go", "p2"),
		goPkg("p2", "p2/b.go", "p1"),
		// Left out: a cycle through a test file, and Rust modules.
		importer("x.py", "python", false, "tests/t.py"),
		importer("tests/t.py", "python", true, "x.py"),
		importer("src/lib.rs", "rust", false, "src/item.rs"),
		importer("src/item.rs", "rust", false, "src/lib.rs"),
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: files})
	_, cycles, total, err := f.graphs.Cycles(ctx, f.writer, ref, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(cycles) != 2 || !slices.Equal(cycles[0].Members, []string{"a.py", "b.py"}) ||
		!slices.Equal(cycles[1].Members, []string{"p1", "p2"}) {
		t.Fatalf("cycles: %+v (total %d)", cycles, total)
	}
	if p := cycles[1].Path; len(p) != 2 || p[0].From != "p1" || p[0].To != "p2" || p[0].File != "p1/a.go" || p[0].Line != 1 {
		t.Fatalf("Go cycle path: %+v", p)
	}
	if _, cs, total, err := f.graphs.Cycles(ctx, f.writer, ref, 1); err != nil || total != 2 || len(cs) != 1 {
		t.Fatalf("limit 1: %d of %d, %v", len(cs), total, err)
	}
	_, r, err := f.graphs.GraphReport(ctx, f.writer, ref)
	if err != nil || r.ImportCycles != 2 || len(r.Cycles) != 2 {
		t.Fatalf("report cycles: %d %v, %v", r.ImportCycles, r.Cycles, err)
	}
	if md := r.Markdown(codegraph.Graph{Repo: "r", Ref: "main"}); !strings.Contains(md, "## Import cycles") ||
		!strings.Contains(md, "`a.py` → `b.py` → `a.py`") {
		t.Fatalf("markdown:\n%s", md)
	}
	outsider := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	if _, _, _, err := f.graphs.Cycles(ctx, outsider, ref, 0); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}
}

func TestCodeGraphDiff(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	// The feature branch drops util.go, rewires Run to call Helper, changes
	// Helper's signature and adds new.go, whose Fresh calls Run.
	lib := goFile("lib.go", []string{"Run", "Helper"}, map[string]string{"Run": "lib.go::Helper"})
	lib.Nodes[2].Signature = "func Helper(n int)"
	feature := []codegraph.File{
		goFile("main.go", []string{"main"}, map[string]string{"main": "lib.go::Run"}),
		lib,
		goFile("new.go", []string{"Fresh"}, map[string]string{"Fresh": "lib.go::Run"}),
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "feature", Extractor: "codeboard/1", Commit: c2, Full: true, Files: feature})

	d, err := f.graphs.Diff(ctx, f.writer, testdb.RepoID(scope), "", "feature", 0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Base.Ref != "main" || d.Head.Ref != "feature" || d.Warning != "" {
		t.Fatalf("graphs: %s vs %s, warning %q", d.Base.Ref, d.Head.Ref, d.Warning)
	}
	if d.Nodes != (codegraph.DiffCounts{Added: 2, Removed: 2, Changed: 1}) {
		t.Fatalf("node counts: %+v", d.Nodes)
	}
	if d.Edges != (codegraph.EdgeCounts{Added: 2, Removed: 1, RewiredAdded: 1}) {
		t.Fatalf("edge counts: %+v", d.Edges)
	}
	if e := d.EdgeChanges[0]; e.Change != "added" || !e.Rewired || e.Src != "lib.go::Run" || e.Dst != "lib.go::Helper" || e.File != "lib.go" {
		t.Fatalf("first edge change should be the rewired call: %+v", d.EdgeChanges)
	}
	changes := map[string]string{}
	for _, n := range d.NodeChanges {
		changes[n.Key] = n.Change
		if n.Key == "lib.go::Helper" && (n.OldSignature != "" || n.NewSignature != "func Helper(n int)") {
			t.Errorf("Helper signatures: %+v", n)
		}
	}
	if !maps.Equal(changes, map[string]string{"new.go": "added", "new.go::Fresh": "added", "util.go": "removed",
		"util.go::Clean": "removed", "lib.go::Helper": "changed"}) {
		t.Fatalf("node changes: %v", changes)
	}
	if len(d.Files) != 3 || d.Capped {
		t.Fatalf("files %+v, capped %v", d.Files, d.Capped)
	}
	// A small limit caps the lists, not the counts.
	if small, err := f.graphs.Diff(ctx, f.writer, testdb.RepoID(scope), "main", "feature", 1); err != nil || !small.Capped ||
		len(small.NodeChanges) != 1 || small.Nodes.Added != 2 {
		t.Fatalf("limit 1: %+v, %v", small, err)
	}
	// Graphs from different extractors are compared with a warning.
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "old", Extractor: "codeboard/0", Commit: c3, Full: true, Files: repoV1()})
	if d, err := f.graphs.Diff(ctx, f.writer, testdb.RepoID(scope), "old", "feature", 0); err != nil || !strings.Contains(d.Warning, "different versions") {
		t.Fatalf("extractor warning: %q, %v", d.Warning, err)
	}
	var invalid *access.ValidationError
	for _, c := range [][2]string{{"main", "main"}, {"main", ""}} {
		if _, err := f.graphs.Diff(ctx, f.writer, testdb.RepoID(scope), c[0], c[1], 0); !errors.As(err, &invalid) {
			t.Errorf("base %q head %q: %v", c[0], c[1], err)
		}
	}
	if _, err := f.graphs.Diff(ctx, f.writer, testdb.RepoID(scope), "main", "nope", 0); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("unknown head: %v", err)
	}
	outsider := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	if _, err := f.graphs.Diff(ctx, outsider, testdb.RepoID(scope), "main", "feature", 0); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}
}

// TestCodeGraphHistoryDiff: each ingest logs its changes, and History nets
// them between two commits of one branch. The first step replays
// TestCodeGraphDiff's feature branch as an incremental ingest, so it must
// give the same counts.
func TestCodeGraphHistoryDiff(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: repoV1()})
	lib := goFile("lib.go", []string{"Run", "Helper"}, map[string]string{"Run": "lib.go::Helper"})
	lib.Nodes[2].Signature = "func Helper(n int)"
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c2, BaseCommit: c1, Removed: []string{"util.go"}, Files: []codegraph.File{
		lib, goFile("new.go", []string{"Fresh"}, map[string]string{"Fresh": "lib.go::Run"}),
	}})

	d, err := f.graphs.History(ctx, f.writer, ref, c1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Base.HeadCommit != c1 || d.Head.HeadCommit != c2 || d.Ingests != 1 || d.Warning != "" || d.Incomplete {
		t.Fatalf("range: %+v", d)
	}
	if d.Nodes != (codegraph.DiffCounts{Added: 2, Removed: 2, Changed: 1}) {
		t.Fatalf("node counts: %+v", d.Nodes)
	}
	if d.Edges != (codegraph.EdgeCounts{Added: 2, Removed: 1, RewiredAdded: 1}) {
		t.Fatalf("edge counts: %+v", d.Edges)
	}
	if e := d.EdgeChanges[0]; e.Change != "added" || !e.Rewired || e.Src != "lib.go::Run" || e.Dst != "lib.go::Helper" || e.File != "lib.go" {
		t.Fatalf("first edge change should be the rewired call: %+v", d.EdgeChanges)
	}
	for _, n := range d.NodeChanges {
		if n.Key == "lib.go::Helper" && (n.Change != "changed" || !slices.Equal(n.Fields, []string{"signature"}) ||
			n.NewSignature != "func Helper(n int)") {
			t.Errorf("Helper: %+v", n)
		}
	}
	// The ingest's counts are logged with it; the first ingest has none.
	var logged []*int32
	err = postgres.WithActorReadTx(ctx, f.pool, f.writer.Actor(), func(tx postgres.Tx) error {
		rows, err := tx.Query(ctx, `SELECT nodes_added FROM code_graph_commits WHERE graph_id = $1 ORDER BY state_version`, d.Head.ID)
		if err != nil {
			return err
		}
		logged, err = pgx.CollectRows(rows, pgx.RowTo[*int32])
		return err
	})
	if err != nil || len(logged) != 2 || logged[0] != nil || logged[1] == nil || *logged[1] != 2 {
		t.Fatalf("logged counts: %v, %v", logged, err)
	}

	// c3 drops new.go again and restores util.go: new.go nets out over
	// c1..c3, and util.go's nodes were removed and added back.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c3, BaseCommit: c2, Removed: []string{"new.go"},
		Files: []codegraph.File{goFile("util.go", []string{"Clean"}, nil)}})
	d, err = f.graphs.History(ctx, f.writer, ref, c1[:7], 0)
	if err != nil {
		t.Fatal(err)
	}
	changes := map[string]string{}
	for _, n := range d.NodeChanges {
		changes[n.Key] = n.Change + " " + strings.Join(n.Fields, ",")
	}
	if !maps.Equal(changes, map[string]string{"lib.go::Helper": "changed signature", "util.go": "changed recreated",
		"util.go::Clean": "changed recreated"}) || d.Ingests != 2 {
		t.Fatalf("c1..c3 node changes: %v (%d ingests)", changes, d.Ingests)
	}
	// Run no longer calls Clean, which exists at both ends: rewired.
	if d.Edges != (codegraph.EdgeCounts{Added: 1, Removed: 1, RewiredAdded: 1, RewiredRemoved: 1}) {
		t.Fatalf("c1..c3 edge counts: %+v", d.Edges)
	}
	if d, err = f.graphs.History(ctx, f.writer, ref, c2, 0); err != nil ||
		d.Nodes != (codegraph.DiffCounts{Added: 2, Removed: 2}) || d.Edges != (codegraph.EdgeCounts{Removed: 1}) {
		t.Fatalf("c2..c3: %+v, %v", d, err)
	}

	// A full re-ingest of the same files changes nothing.
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c4, BaseCommit: c3, Full: true, Files: []codegraph.File{
		goFile("main.go", []string{"main"}, map[string]string{"main": "lib.go::Run"}), lib, goFile("util.go", []string{"Clean"}, nil),
	}})
	if d, err = f.graphs.History(ctx, f.writer, ref, c3, 0); err != nil || d.Ingests != 1 ||
		d.Nodes != (codegraph.DiffCounts{}) || d.Edges != (codegraph.EdgeCounts{}) {
		t.Fatalf("identical full re-ingest: %+v, %v", d, err)
	}
	if d, err = f.graphs.History(ctx, f.writer, ref, c4, 0); err != nil || d.Ingests != 0 || len(d.NodeChanges) != 0 {
		t.Fatalf("since the head: %+v, %v", d, err)
	}

	// A range reaching past the change log's retention is refused, since its
	// changes may have been pruned. (Rows written directly: an ingest is
	// always stamped now.)
	for i, sha := range []string{"5555555555555555555555555555555555555555", "6666666666666666666666666666666666666666"} {
		if _, err := f.db.Admin.Exec(ctx, `
INSERT INTO code_graph_commits (org_id, repo_id, graph_id, commit_sha, full_extract, files_changed, files_removed,
    nodes_written, edges_written, extractor, ingested_by, ingested_at, state_version,
    nodes_added, nodes_removed, nodes_changed, edges_added, edges_removed)
SELECT org_id, repo_id, id, $2, false, 0, 0, 0, 0, 'codeboard/1', $3, now() - interval '400 days', $4, 0, 0, 0, 0, 0
FROM code_graphs WHERE id = $1`, d.Head.ID, sha, f.writer.ID, 100+i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.graphs.History(ctx, f.writer, ref, "5555555", 0); err == nil || !strings.Contains(err.Error(), "retention") {
		t.Fatalf("past retention: %v", err)
	}

	var invalid *access.ValidationError
	for _, since := range []string{"abcdef0", "1234", "not a sha", ""} {
		if _, err := f.graphs.History(ctx, f.writer, ref, since, 0); !errors.As(err, &invalid) {
			t.Errorf("since %q: %v", since, err)
		}
	}
	outsider := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	if _, err := f.graphs.History(ctx, outsider, ref, c1, 0); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}
}

// TestCodeGraphChangePartners: files that change together (co-change.md)
// are listed by graph_affected and graph_impact, but never followed as
// dependencies or counted as structure.
func TestCodeGraphChangePartners(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	bare := func(p string) codegraph.File {
		return codegraph.File{Path: p, Nodes: []codegraph.Node{{Key: p, Kind: "file", Name: p}}}
	}
	scan := goFile("inspect/scan.go", []string{"Scan"}, nil)
	// A codeboard:mirrors mark, also found in history: the mark wins.
	scan.Edges = append(scan.Edges, codegraph.Edge{Src: "inspect/scan.go", Dst: "desktop/scan.rs", Kind: codegraph.ChangesWithKind,
		Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: 3})
	pair := func(a, b string, conf int) (codegraph.Node, []codegraph.Edge) {
		key := "cochange:" + a + "|" + b
		n := codegraph.Node{Key: key, Kind: codegraph.ChangePairKind, Name: a + " ↔ " + b,
			Attrs: map[string]any{"files": []string{a, b}, "confidence": conf}}
		var es []codegraph.Edge
		for _, f := range []string{a, b} {
			es = append(es, codegraph.Edge{Src: key, Dst: f, Kind: codegraph.ChangesWithKind, Provenance: codegraph.ProvenanceInferred, Confidence: conf})
		}
		return n, es
	}
	history := codegraph.File{Path: codegraph.HistoryPath}
	for _, p := range [][3]any{{"desktop/scan.rs", "inspect/scan.go", 80}, {"apps/apps.txt", "desktop/apps.txt", 90}} {
		n, es := pair(p[0].(string), p[1].(string), p[2].(int))
		history.Nodes, history.Edges = append(history.Nodes, n), append(history.Edges, es...)
	}
	files := []codegraph.File{
		goFile("main.go", []string{"main"}, map[string]string{"main": "inspect/scan.go::Scan"}),
		scan, bare("desktop/scan.rs"), bare("apps/apps.txt"), bare("desktop/apps.txt"), history,
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: files})
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"inspect/scan.go"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []codegraph.ChangePartner{{File: "inspect/scan.go", Partner: "desktop/scan.rs", Provenance: codegraph.ProvenanceExtracted, Confidence: 100}}
	if !slices.Equal(im.ChangesWith, want) || !strings.Contains(im.Summary, "1 files that usually change") {
		t.Fatalf("impact of scan.go: %+v (%s)", im.ChangesWith, im.Summary)
	}
	// Partners are not dependents: only main.go depends on scan.go.
	if im.Dependents != 1 {
		t.Fatalf("dependents %d, want 1", im.Dependents)
	}
	// A change that touches both sides needs no warning.
	if im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"inspect/scan.go", "desktop/scan.rs"}}); err != nil ||
		len(im.ChangesWith) != 0 {
		t.Fatalf("both sides: %+v, %v", im.ChangesWith, err)
	}
	// History alone: inferred, at its confidence.
	if im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"desktop/apps.txt"}}); err != nil ||
		!slices.Equal(im.ChangesWith, []codegraph.ChangePartner{{File: "desktop/apps.txt", Partner: "apps/apps.txt", Provenance: codegraph.ProvenanceInferred, Confidence: 90}}) {
		t.Fatalf("apps.txt: %+v, %v", im.ChangesWith, err)
	}
	_, aff, err := f.graphs.Affected(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope)}, "inspect/scan.go::Scan", 3, 100)
	if err != nil || !slices.Equal(aff.ChangesWith, want) {
		t.Fatalf("affected Scan: %+v, %v", aff.ChangesWith, err)
	}

	// Pair nodes are never hubs, and pair edges add no degree.
	_, hubs, err := f.graphs.Hubs(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope)}, 50, true, true, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hubs {
		if h.Kind == codegraph.ChangePairKind {
			t.Errorf("hub %s", h.Key)
		}
		if h.Key == "desktop/apps.txt" && h.Degree != 0 {
			t.Errorf("apps.txt degree %d, want 0", h.Degree)
		}
	}
}

// TestCodeGraphDocLinks: documents describing files (doc-history-links.md),
// from history or named in their text, are listed by graph_affected both
// ways and by graph_impact when the change leaves them alone, but never
// followed as dependencies or counted as structure.
func TestCodeGraphDocLinks(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	doc := func(p string, sections ...codegraph.Node) codegraph.File {
		return codegraph.File{Path: p, Language: "markdown", Nodes: append([]codegraph.Node{{Key: p, Kind: "file", Name: p}}, sections...)}
	}
	link := func(d, file, rule string, conf int) (codegraph.Node, []codegraph.Edge) {
		key := "doclink:" + d + "|" + file
		return codegraph.Node{Key: key, Kind: codegraph.DocLinkKind, Name: d + " → " + file,
				Attrs: map[string]any{"document": d, "file": file, "rule": rule, "confidence": conf}},
			[]codegraph.Edge{
				{Src: key, Dst: file, Kind: codegraph.DocumentsKind, Provenance: codegraph.ProvenanceInferred, Confidence: conf},
				{Src: key, Dst: d, Kind: codegraph.DocumentedInKind, Provenance: codegraph.ProvenanceInferred, Confidence: conf},
			}
	}
	// scan.md names Scan in its text and was written with scan.go: the
	// named link wins. paths.md only shares its history.
	scanDoc := doc("docs/scan.md", codegraph.Node{Key: "docs/scan.md::scanning", Kind: "section", Name: "Scanning"})
	scanDoc.Edges = []codegraph.Edge{{Src: "docs/scan.md::scanning", Dst: "inspect/scan.go::Scan", Kind: "references",
		Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: 3}}
	history := codegraph.File{Path: codegraph.HistoryPath}
	for _, l := range []struct {
		d, file, rule string
		conf          int
	}{{"docs/scan.md", "inspect/scan.go", "created", 80}, {"docs/paths.md", "inspect/scan.go", "created", 60},
		{"server/README.md", "server/leader.go", "edited", 30}} {
		n, es := link(l.d, l.file, l.rule, l.conf)
		history.Nodes, history.Edges = append(history.Nodes, n), append(history.Edges, es...)
	}
	files := []codegraph.File{
		goFile("main.go", []string{"main"}, map[string]string{"main": "inspect/scan.go::Scan"}),
		goFile("inspect/scan.go", []string{"Scan"}, nil),
		goFile("server/leader.go", []string{"Lead"}, nil),
		scanDoc, doc("docs/paths.md"), doc("server/README.md"), history,
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: files})
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	scanDocs := []codegraph.DocLink{
		{File: "inspect/scan.go", Document: "docs/scan.md", Rule: "named", Provenance: codegraph.ProvenanceExtracted, Confidence: 100},
		{File: "inspect/scan.go", Document: "docs/paths.md", Rule: "created", Provenance: codegraph.ProvenanceInferred, Confidence: 60},
	}
	im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"inspect/scan.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(im.Documents, scanDocs) || !strings.Contains(im.Summary, "2 documents describing changed files are untouched") {
		t.Fatalf("impact of scan.go: %+v (%s)", im.Documents, im.Summary)
	}
	// History links are not dependents: main.go and the section naming
	// Scan depend on scan.go, paths.md does not.
	if im.Dependents != 2 {
		t.Fatalf("dependents %d, want 2", im.Dependents)
	}
	// A change that updates a document needs no warning about it, and a
	// changed document lists nothing it describes.
	if im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"inspect/scan.go", "docs/paths.md"}}); err != nil ||
		!slices.Equal(im.Documents, scanDocs[:1]) {
		t.Fatalf("with paths.md: %+v, %v", im.Documents, err)
	}

	ref := codegraph.GraphRef{RepoID: testdb.RepoID(scope)}
	if _, aff, err := f.graphs.Affected(ctx, f.writer, ref, "inspect/scan.go::Scan", 3, 100); err != nil || !slices.Equal(aff.Documents, scanDocs) {
		t.Fatalf("affected Scan: %+v, %v", aff.Documents, err)
	}
	// On a document: the files it describes.
	if _, aff, err := f.graphs.Affected(ctx, f.writer, ref, "server/README.md", 3, 100); err != nil ||
		!slices.Equal(aff.Documents, []codegraph.DocLink{{File: "server/leader.go", Document: "server/README.md", Rule: "edited",
			Provenance: codegraph.ProvenanceInferred, Confidence: 30}}) {
		t.Fatalf("affected README: %+v, %v", aff.Documents, err)
	}
	if _, aff, err := f.graphs.Affected(ctx, f.writer, ref, "docs/scan.md::scanning", 3, 100); err != nil || !slices.Equal(aff.Documents, scanDocs[:1]) {
		t.Fatalf("affected scan.md: %+v, %v", aff.Documents, err)
	}

	// Link nodes are never hubs, and link edges add no degree.
	_, hubs, err := f.graphs.Hubs(ctx, f.writer, ref, 50, true, true, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hubs {
		if h.Kind == codegraph.DocLinkKind {
			t.Errorf("hub %s", h.Key)
		}
		if h.Key == "server/README.md" && h.Degree != 0 { // its only edge is the link's
			t.Errorf("%s degree %d, want 0", h.Key, h.Degree)
		}
	}
}

// TestCodeGraphImpact: a change's declarations, their dependents (with the
// tests among them) and communities, from a synced head branch or from a
// pull request's file list.
func TestCodeGraphImpact(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	test := goFile("lib_test.go", []string{"TestRun"}, map[string]string{"TestRun": "lib.go::Run"})
	for i := range test.Nodes {
		test.Nodes[i].Attrs = map[string]any{"test": true}
		if test.Nodes[i].Kind != "file" {
			test.Nodes[i].Attrs["test_kind"], test.Nodes[i].Attrs["test_framework"], test.Nodes[i].Attrs["test_id"] = "test", "go", "TestRun"
		}
	}
	util := goFile("util.go", []string{"Clean", "Unused"}, nil)
	base := []codegraph.File{
		goFile("main.go", []string{"main"}, map[string]string{"main": "lib.go::Run"}),
		goFile("lib.go", []string{"Run", "Helper"}, map[string]string{"Run": "util.go::Clean"}),
		util, test,
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: base})
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	keys := func(ns []codegraph.NodeView) []string {
		var out []string
		for _, n := range ns {
			out = append(out, n.Key)
		}
		slices.Sort(out)
		return out
	}

	// By file: both declarations of util.go count; Run depends on Clean,
	// and main and the test depend on Run.
	im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"./util.go", "new.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if im.Mode != "files" || im.Changed != 2 || im.Unmatched != 1 || !slices.Equal(im.Files, []string{"util.go"}) ||
		im.Dependents != 3 || !slices.Equal(im.TestFiles, []string{"lib_test.go"}) {
		t.Fatalf("by file: %+v", im)
	}
	if len(im.Communities) == 0 || !strings.Contains(im.Summary, "3 dependents") {
		t.Fatalf("communities %+v, summary %q", im.Communities, im.Summary)
	}
	// The test case among them, and the command that runs just it.
	if len(im.Tests) != 1 || im.Tests[0].ID != "TestRun" || len(im.TestRuns) != 1 ||
		im.TestRuns[0].Command != "go test -run '^(?:TestRun)$' ." {
		t.Fatalf("tests %+v, runs %+v", im.Tests, im.TestRuns)
	}
	// graph_affected lists it too, and nodes carry their test attributes.
	_, aff, err := f.graphs.Affected(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope)}, "util.go::Clean", 3, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(aff.Tests) != 1 || aff.Tests[0].Framework != "go" || len(aff.TestRuns) != 1 {
		t.Fatalf("affected tests %+v, runs %+v", aff.Tests, aff.TestRuns)
	}
	// One hop: only Run.
	if im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"util.go"}, Depth: 1}); err != nil ||
		im.Dependents != 1 || im.DependentFiles[0].Path != "lib.go" {
		t.Fatalf("depth 1: %+v, %v", im, err)
	} else if len(im.Tests) != 1 || im.Tests[0].ID != "TestRun" || im.Tests[0].Depth == nil || *im.Tests[0].Depth != 2 ||
		!slices.Equal(im.TestFiles, []string{"lib_test.go"}) {
		// Tests are looked for beyond the depth listed: the test two hops
		// out is still the one to run.
		t.Fatalf("depth 1 tests %+v, files %v", im.Tests, im.TestFiles)
	}
	if _, aff, err := f.graphs.Affected(ctx, f.writer, codegraph.GraphRef{RepoID: testdb.RepoID(scope)}, "util.go::Clean", 1, 100); err != nil ||
		len(aff.Dependents) != 1 || len(aff.Tests) != 1 || *aff.Tests[0].Depth != 2 {
		t.Fatalf("affected at depth 1: dependents %v, tests %+v, %v", keys(aff.Dependents), aff.Tests, err)
	}

	// By graph: the feature branch changes Clean's signature only.
	feature := slices.Clone(base)
	changed := goFile("util.go", []string{"Clean", "Unused"}, nil)
	changed.Nodes[1].Signature = "func Clean(force bool)"
	feature[2] = changed
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "feature", Extractor: "codeboard/1", Commit: c2, Full: true, Files: feature})
	im, err = f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Head: "feature", Files: []string{"util.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if im.Mode != "graph" || im.Head == nil || im.Changed != 1 || !slices.Equal(keys(im.ChangedTop), []string{"util.go::Clean"}) ||
		im.Dependents != 3 {
		t.Fatalf("by graph: %+v", im)
	}
	// An unknown head branch falls back to the files.
	if im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Head: "nope", Files: []string{"util.go"}}); err != nil ||
		im.Mode != "files" {
		t.Fatalf("unknown head: %+v, %v", im, err)
	}
	var invalid *access.ValidationError
	for _, in := range []codegraph.ImpactInput{{RepoID: testdb.RepoID(scope)}, {RepoID: testdb.RepoID(scope), Head: "nope"}} {
		if _, err := f.graphs.Impact(ctx, f.writer, in); !errors.As(err, &invalid) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	outsider := f.member(t, "Billing writer", "acme/platform/billing", testdb.Writer, false)
	if _, err := f.graphs.Impact(ctx, outsider, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"util.go"}}); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("sibling project: %v", err)
	}
}

// TestCodeGraphGroups: hyperedges (code-graph-groups.md). A change set
// names the files a change leaves alone, and is quiet when the change
// covers it; a flow lists its members by role on graph_node, graph_affected
// and graph_impact; member edges add no degree and are no dependency.
func TestCodeGraphGroups(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	ref := codegraph.GraphRef{RepoID: testdb.RepoID(scope)}
	bare := func(p string) codegraph.File {
		return codegraph.File{Path: p, Nodes: []codegraph.Node{{Key: p, Kind: "file", Name: p}}}
	}
	inf := codegraph.ProvenanceInferred
	server := goFile("server/shop.go", []string{"Serve", "Log"}, nil)
	server.Nodes = append(server.Nodes, codegraph.Node{Key: "server::route:GET /items", Kind: "route", Name: "GET /items", QualifiedName: "GET /items"})
	server.Edges = append(server.Edges,
		codegraph.Edge{Src: "server::route:GET /items", Dst: "server/shop.go::Serve", Kind: "references", Provenance: codegraph.ProvenanceExtracted, Confidence: 100},
		codegraph.Edge{Src: "server::route:GET /items", Dst: "server/shop.go::Log", Kind: "middleware", Provenance: inf, Confidence: 80})
	web := codegraph.File{Path: "web/shop.ts", Language: "typescript", Nodes: []codegraph.Node{{Key: "web/shop.ts", Kind: "file", Name: "web/shop.ts"},
		{Key: "web/shop.ts::load", Kind: "function", Name: "load"}},
		Edges: []codegraph.Edge{{Src: "web/shop.ts::load", Dst: "server::route:GET /items", Kind: "calls", Provenance: inf, Confidence: 60}}}
	const set = "changeset:api/shop.proto|server/shop.go|web/shop.ts"
	history := codegraph.File{Path: codegraph.HistoryPath, Nodes: []codegraph.Node{{Key: set, Kind: codegraph.ChangeSetKind,
		Name: "api/shop.proto + server/shop.go + web/shop.ts", Attrs: map[string]any{"commits": 5, "confidence": 90}}}}
	for _, p := range []string{"api/shop.proto", "server/shop.go", "web/shop.ts"} {
		history.Edges = append(history.Edges, codegraph.Edge{Src: set, Dst: p, Kind: codegraph.MemberKind, Provenance: inf, Confidence: 90})
	}
	const flow = "flow:server::route:GET /items"
	flows := codegraph.File{Path: codegraph.FlowPath, Nodes: []codegraph.Node{{Key: flow, Kind: codegraph.FlowKind, Name: "GET /items",
		Attrs: map[string]any{"endpoint": "server::route:GET /items", "handlers": []string{"server/shop.go::Serve"},
			"middleware": []string{"server/shop.go::Log"}, "callers": 1}}}}
	for _, m := range []string{"server::route:GET /items", "server/shop.go::Serve", "server/shop.go::Log", "web/shop.ts::load"} {
		flows.Edges = append(flows.Edges, codegraph.Edge{Src: flow, Dst: m, Kind: codegraph.MemberKind, Provenance: inf, Confidence: 60})
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{bare("api/shop.proto"), server, web, history, flows}})
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	im, err := f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"server/shop.go"}})
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]codegraph.Group{}
	for _, g := range im.Groups {
		byKey[g.Key] = g
	}
	if g := byKey[set]; !slices.Equal(g.Untouched, []string{"api/shop.proto", "web/shop.ts"}) {
		t.Fatalf("change set in impact: %+v (all %+v)", g, im.Groups)
	}
	if g, ok := byKey[flow]; !ok || len(g.Members) != 4 || g.Members[0].Role != "caller" || g.Members[0].Key != "web/shop.ts::load" ||
		g.Members[3].Role != "handler" || !strings.Contains(im.Summary, "touches 1 endpoint flows") {
		t.Fatalf("flow in impact: %+v (%s)", g, im.Summary)
	}
	// A change covering the whole set needs no warning; the flow stays.
	im, err = f.graphs.Impact(ctx, f.writer, codegraph.ImpactInput{RepoID: testdb.RepoID(scope), Files: []string{"server/shop.go", "web/shop.ts", "api/shop.proto"}})
	if err != nil || len(im.Groups) != 1 || im.Groups[0].Key != flow {
		t.Fatalf("impact of the whole set: %+v %v", im.Groups, err)
	}
	_, d, err := f.graphs.Node(ctx, f.writer, ref, "server/shop.go::Log", 20)
	if err != nil || len(d.Groups) != 1 || d.Groups[0].Key != flow {
		t.Fatalf("groups of Log: %+v %v", d.Groups, err)
	}
	roles := map[string]string{}
	for _, m := range d.Groups[0].Members {
		roles[m.Key] = m.Role
	}
	if roles["server/shop.go::Log"] != "middleware" || roles["server::route:GET /items"] != "endpoint" {
		t.Fatalf("roles %v", roles)
	}
	// Membership adds no degree: Log has its file's contains edge and the
	// route's middleware edge, not the flow's member edge.
	if d.Node.Degree != 2 {
		t.Fatalf("Log's degree: %d", d.Node.Degree)
	}
	_, aff, err := f.graphs.Affected(ctx, f.writer, ref, "server/shop.go::Serve", 3, 50)
	if err != nil || len(aff.Groups) != 2 {
		t.Fatalf("groups in affected: %+v %v", aff.Groups, err)
	}
	for _, dep := range aff.Dependents {
		if dep.Kind == codegraph.FlowKind || dep.Kind == codegraph.ChangeSetKind {
			t.Errorf("a group is a dependent: %s", dep.Key)
		}
	}
}
