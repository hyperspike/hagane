package server_test

import (
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// TestGraphBuilds: a push to Hagane becomes the branch's graph with no
// client (S5, G5), a run of pushes builds once, and a deleted branch's
// graph goes.
func TestGraphBuilds(t *testing.T) {
	t.Parallel()
	cg, fs := servertest.GraphDB(t)
	var svc *graphsvc.Service
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { svc = graphsvc.New(cg, fs, git); return svc })
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: s, ts: ts}
	bob := h.as(fixture.TokenBob)
	W := fixture.RepoWidgets
	drain := func() int {
		t.Helper()
		if err := s.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		n, err := s.QueueGraphBuilds(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	build := func() bool {
		t.Helper()
		ok, err := s.BuildGraph(ctx, svc)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for drain() > 0 { // what the fixture pushed before the stream
		for build() {
		}
	}
	find := func(ref, q string) []string {
		t.Helper()
		r, err := bob.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Ref: &ref, Q: q})
		if err != nil || r.JSON200 == nil {
			return nil
		}
		var keys []string
		for _, n := range r.JSON200.Nodes {
			keys = append(keys, n.Key)
		}
		return keys
	}

	// Two pushes before the builder runs: one build, of the newer.
	s.Git.Push(W, "main", "lib", map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n",
		"lib/lib.go": "package lib\n\nfunc Run() {\n\tTidy()\n}\n\nfunc Tidy() {}\n"})
	tip := s.Git.Push(W, "main", "more", map[string]string{"lib/more.go": "package lib\n\nfunc Sweep() { Tidy() }\n"})
	if n := drain(); n != 1 {
		t.Fatalf("queued %d builds, want 1", n)
	}
	if !build() || build() {
		t.Fatal("want exactly one build")
	}
	if got := find("main", "Sweep"); !slices.Contains(got, "lib::Sweep") {
		t.Fatalf("main after the build: %v", got)
	}
	br, err := bob.ListGraphBranchesWithResponse(ctx, "acme", "widgets", nil)
	if err != nil || br.JSON200 == nil || !slices.ContainsFunc(br.JSON200.Branches, func(b client.GraphBranch) bool {
		return b.Ref == "main" && b.CommitId == tip
	}) {
		t.Fatalf("branches: %v %s", err, br.Body)
	}

	// A new branch is built, and deleting it drops its graph.
	fx := s.Git.Push(W, "feature/g", "g", map[string]string{"lib/g.go": "package lib\n\nfunc Gee() {}\n"})
	drain()
	for build() {
	}
	if got := find("feature/g", "Gee"); !slices.Contains(got, "lib::Gee") {
		t.Fatalf("feature/g: %v", got)
	}
	if err := s.Git.UpdateRefs(ctx, server.RepoKey{ID: W}, server.RefUpdate{Name: "feature/g", Old: fx}); err != nil {
		t.Fatal(err)
	}
	drain()
	if !build() {
		t.Fatal("no drop")
	}
	if got := find("feature/g", "Gee"); len(got) != 0 {
		t.Fatalf("feature/g after its deletion: %v", got)
	}
	// main is unchanged, and built once only.
	if drain() != 0 || build() {
		t.Fatal("nothing should be left to build")
	}
	if got := find("main", "Tidy"); !slices.Contains(got, "lib::Tidy") {
		t.Fatalf("main: %v", got)
	}

	// A build that fails is recorded, and tried again later, not at once.
	if _, err := s.DB.Super.Exec(ctx, `INSERT INTO graph_builds (repo_id, branch, commit_id, queued_at, not_before)
		VALUES ($1, 'broken', 'ffffffffffffffffffffffffffffffffffffffff', $2, $2)`, W, fixture.Now); err != nil {
		t.Fatal(err)
	}
	if !build() || build() {
		t.Fatal("the failed build should wait")
	}
	var attempts int
	var last string
	if err := s.DB.Super.QueryRow(ctx, `SELECT attempts, last_error FROM graph_builds WHERE branch = 'broken'
		AND not_before > $1 AND leased_until IS NULL`, fixture.Now).Scan(&attempts, &last); err != nil || attempts != 1 || last == "" {
		t.Fatalf("failed build: %d %q %v", attempts, last, err)
	}
}
