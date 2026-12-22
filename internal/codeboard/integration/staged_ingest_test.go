package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// countingTransport counts requests per path.
type countingTransport struct {
	stages, ingests atomic.Int32
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/StageIngest"):
		c.stages.Add(1)
	case strings.HasSuffix(r.URL.Path, "/Ingest"):
		c.ingests.Add(1)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// crossFileIngest has n files whose functions call into the next file, so
// most edges point into another part once the ingest is split.
func crossFileIngest(ref, commit string, n int) codegraph.IngestInput {
	in := codegraph.IngestInput{Scope: "acme/platform/payments", Repo: "big", Ref: ref, Commit: commit, Full: true,
		Extractor: "codeboard/1"}
	for i := range n {
		path := fmt.Sprintf("pkg%03d/f.go", i)
		fn := fmt.Sprintf("pkg%03d.F", i)
		next := fmt.Sprintf("pkg%03d.F", (i+1)%n)
		in.Files = append(in.Files, codegraph.File{Path: path, Language: "go",
			Nodes: []codegraph.Node{
				{Key: path, Kind: "file", Name: "f.go"},
				{Key: fn, Kind: "function", Name: "F", QualifiedName: fn, Signature: strings.Repeat("x", 200)},
			},
			Edges: []codegraph.Edge{
				{Src: path, Dst: fn, Kind: "contains", Provenance: "extracted", Confidence: 100},
				{Src: fn, Dst: next, Kind: "calls", Provenance: "extracted", Confidence: 100},
			}})
	}
	return in
}

// TestStagedIngestMatchesSingle: an ingest split into parts produces the
// same graph as one request, edges across parts resolve, an incremental
// staged ingest removes files, and a conflict leaves no upload behind.
func TestStagedIngestMatchesSingle(t *testing.T) {
	e := newGraphEnv(t, 0)
	ctx := context.Background()
	const commit1, commit2 = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"

	whole, err := e.api(e.writer).Ingest(ctx, crossFileIngest("whole", commit1, 60))
	if err != nil {
		t.Fatal(err)
	}
	ct := &countingTransport{}
	api := e.api(e.writer)
	api.HTTP = &http.Client{Transport: ct}
	api.PartBytes = 4 << 10
	split, err := api.Ingest(ctx, crossFileIngest("split", commit1, 60))
	if err != nil {
		t.Fatal(err)
	}
	if ct.stages.Load() < 3 || ct.ingests.Load() != 1 {
		t.Fatalf("expected several staged parts and one final ingest, got %d and %d", ct.stages.Load(), ct.ingests.Load())
	}
	if split.NodesWritten != whole.NodesWritten || split.EdgesWritten != whole.EdgesWritten ||
		split.EdgesUnresolved != 0 || whole.EdgesUnresolved != 0 || split.FilesChanged != 60 {
		t.Fatalf("split %+v differs from whole %+v", split, whole)
	}
	count := func(sql string, args ...any) int {
		var n int
		if err := e.db.Admin.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	calls := `SELECT count(*) FROM code_edges ed JOIN code_graphs g ON g.id = ed.graph_id WHERE g.ref = $1 AND ed.kind = 'calls'`
	if a, b := count(calls, "whole"), count(calls, "split"); a != 60 || b != 60 {
		t.Fatalf("calls edges: whole %d, split %d, want 60 each", a, b)
	}

	// Incremental and staged: drop ten files, change one.
	inc := crossFileIngest("split", commit2, 50)
	inc.Full, inc.BaseCommit = false, commit1
	inc.Files = inc.Files[:20]
	for i := 50; i < 60; i++ {
		inc.Removed = append(inc.Removed, fmt.Sprintf("pkg%03d/f.go", i))
	}
	res, err := api.Ingest(ctx, inc)
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesRemoved != 10 || res.Commit != commit2 {
		t.Fatalf("incremental staged: %+v", res)
	}
	if n := count(`SELECT count(*) FROM code_nodes n JOIN code_graphs g ON g.id = n.graph_id WHERE g.ref = 'split' AND n.kind = 'file'`); n != 50 {
		t.Fatalf("files after staged removal: %d, want 50", n)
	}

	// A stale base: the final ingest conflicts, and the upload is gone.
	stale := crossFileIngest("split", commit1, 60)
	stale.Full, stale.BaseCommit = false, commit1
	_, err = api.Ingest(ctx, stale)
	var conflict *client.IngestConflict
	if !errors.As(err, &conflict) || conflict.CurrentHead != commit2 {
		t.Fatalf("stale staged ingest: %v", err)
	}
	if n := count(`SELECT count(*) FROM code_ingest_uploads`); n != 0 {
		t.Errorf("%d uploads left after a conflict", n)
	}
}
