package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestGraphReadTimeout: a graph read that runs past the service's limit
// fails with ErrQueryTimeout instead of running on, and the default limit
// leaves ordinary reads alone.
func TestGraphReadTimeout(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "app", Ref: "main", Extractor: "codeboard/1",
		Commit: c1, Full: true, Files: []codegraph.File{goFile("main.go", []string{"main", "helper"}, nil)}})
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}

	if _, _, err := f.graphs.ShortestPath(ctx, f.writer, ref, "main.go::main", "main.go::helper", 0, nil, true); err != nil {
		t.Fatalf("read under the default limit: %v", err)
	}

	f.graphs.QueryTimeout = time.Nanosecond
	t.Cleanup(func() { f.graphs.QueryTimeout = 0 })
	_, _, err := f.graphs.ShortestPath(ctx, f.writer, ref, "main.go::main", "main.go::helper", 0, nil, true)
	if !errors.Is(err, codegraph.ErrQueryTimeout) {
		t.Fatalf("read past its limit: %v, want ErrQueryTimeout", err)
	}
}
