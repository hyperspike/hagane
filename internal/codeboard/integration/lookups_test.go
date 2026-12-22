package integration

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// lookupRecorder is a codegraph.LookupObserver that keeps what it saw.
type lookupRecorder struct {
	mu      sync.Mutex
	lookups []string
}

func (r *lookupRecorder) Lookup(op, tier string, _ time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lookups = append(r.lookups, op+":"+tier)
}
func (r *lookupRecorder) SourceServed(string, int) {}
func (r *lookupRecorder) BlobFetched(int)          {}

func (r *lookupRecorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lookups) == 0 {
		return ""
	}
	return r.lookups[len(r.lookups)-1]
}

// TestFindNodesReportsMatchTier: each graph_find lookup is measured with
// the tier that answered it (docs/decisions/code-lookups.md, phase 0), the
// signal for which lookups an index or a cache would serve.
func TestFindNodesReportsMatchTier(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: []codegraph.File{
		goFile("lib.go", []string{"Run", "RunAll", "parseConfigFile"}, nil),
	}})
	rec := &lookupRecorder{}
	f.graphs.Observer = rec
	ref := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	for query, want := range map[string]string{
		"Run":         "find:exact",     // Run, then RunAll by prefix: the best tier counts
		"runa":        "find:prefix",    // RunAll
		"configfile":  "find:substring", // parseConfigFile
		"parsConfg":   "find:fuzzy",     // a typo
		"qqqqqqqqqqq": "find:none",
	} {
		if _, _, err := f.graphs.FindNodes(ctx, f.writer, ref, query, nil, "", 10); err != nil {
			t.Fatalf("FindNodes(%q): %v", query, err)
		}
		if got := rec.last(); got != want {
			t.Errorf("FindNodes(%q) recorded %q, want %q", query, got, want)
		}
	}
}
