package server_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// TestGraphHistory: the builder reads the branch's history, as the client
// read a checkout's, so two files that change together, with nothing in
// the code linking them, are a change pair in the graph.
func TestGraphHistory(t *testing.T) {
	cg, fs, _ := servertest.GraphTestDB(t)
	var svc *graphsvc.Service
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { svc = graphsvc.New(cg, fs, git); return svc })
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: s, ts: ts}
	buildAll(t, h, svc)
	ctx := context.Background()
	// 110 commits: each changes notes.txt, and six of them change the two
	// packages' files together too.
	for i := range 110 {
		files := map[string]string{"notes.txt": fmt.Sprintf("note %d\n", i)}
		if i%18 == 0 {
			files["alpha/alpha.go"] = fmt.Sprintf("package alpha\n\n// V is %d.\nconst V = %d\n", i, i)
			files["beta/beta.go"] = fmt.Sprintf("package beta\n\n// V is %d.\nconst V = %d\n", i, i)
		}
		h.srv.Git.Push(fixture.RepoWidgets, "main", fmt.Sprintf("change %d", i), files)
	}
	buildAll(t, h, svc)
	bob := h.as(fixture.TokenBob)
	f, err := bob.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Q: "alpha", Kind: &[]string{"change_pair"}})
	want(t, "change pairs", f, err, 200)
	if !slices.ContainsFunc(f.JSON200.Nodes, func(n client.GraphNode) bool { return n.Kind == "change_pair" }) {
		t.Fatalf("no change pair for alpha: %+v", f.JSON200.Nodes)
	}
}
