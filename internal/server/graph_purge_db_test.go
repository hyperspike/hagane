package server_test

import (
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/purge"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// graphHarness is a harness on a real graph database, with the graph
// service the builder and the purge worker use.
func graphHarness(t *testing.T) (*harness, *graphsvc.Service, *codegraph.Service) {
	t.Helper()
	cg, fs := servertest.GraphDB(t)
	var svc *graphsvc.Service
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { svc = graphsvc.New(cg, fs, git); return svc })
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: s, ts: ts}
	buildAll(t, h, svc) // the ref stream starts here, and what the fixture pushed
	return h, svc, cg
}

// buildAll queues what was pushed and builds it all.
func buildAll(t *testing.T, h *harness, svc *graphsvc.Service) {
	t.Helper()
	for {
		if err := h.srv.Pushes(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := h.srv.QueueGraphBuilds(ctx); err != nil {
			t.Fatal(err)
		}
		built := false
		for {
			ok, err := h.srv.BuildGraph(ctx, svc)
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				break
			}
			built = true
		}
		if !built {
			return
		}
	}
}

// TestGraphPurge: a purged repo's graphs go with it, and the sweep removes
// the graphs of a repo Hagane doesn't have (S5, §3.2).
func TestGraphPurge(t *testing.T) {
	t.Parallel()
	h, svc, cg := graphHarness(t)
	alice := h.as(fixture.TokenAlice)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "lib", map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n",
		"lib/lib.go": "package lib\n\nfunc Run() {}\n"})
	buildAll(t, h, svc)
	ids := func() []uuid.UUID {
		t.Helper()
		ids, err := svc.GraphRepoIDs(ctx, uuid.Nil, 100)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	widgets := uuid.MustParse(fixture.RepoWidgets)
	if !slices.Contains(ids(), widgets) {
		t.Fatalf("widgets has no graph: %v", ids())
	}
	// A graph of a repo Hagane never had: purged while the graph database
	// was away, say.
	gone := uuid.New()
	servertest.IngestGraph(t, cg, gone.String(), fixture.OrgAcme, "gone", "main", "1111111111111111111111111111111111111111",
		[]codegraph.File{servertest.GoFile("a.go", []string{"A"}, nil)})

	clock := fixture.Now
	w := purge.New(h.srv.DB.App, &gitPurges{}, func() time.Time { return clock })
	w.Graph = svc
	if c, err := w.PurgeAll(ctx); err != nil || c != (purge.Counts{GraphRepos: 1}) {
		t.Fatalf("sweep: %+v %v", c, err)
	}
	if got := ids(); !slices.Equal(got, []uuid.UUID{widgets}) {
		t.Fatalf("after the sweep: %v", got)
	}

	// Deleted, widgets keeps its graphs until it's purged: it may be
	// restored. Its graph reads are gone with the repo meanwhile.
	d, err := alice.DeleteRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "delete widgets", d, err, 204)
	if c, err := w.PurgeAll(ctx); err != nil || c != (purge.Counts{}) {
		t.Fatalf("within retention: %+v %v", c, err)
	}
	if !slices.Contains(ids(), widgets) {
		t.Fatal("a deleted repo's graphs went before its purge")
	}
	clock = fixture.Now.Add(91 * 24 * time.Hour)
	if c, err := w.PurgeAll(ctx); err != nil || c != (purge.Counts{Repos: 1}) {
		t.Fatalf("past retention: %+v %v", c, err)
	}
	if got := ids(); len(got) != 0 {
		t.Fatalf("graphs left after the purge: %v", got)
	}
}

// TestGraphMovedRepo: a repo transferred to another org has its graphs
// rebuilt there, every branch, since a graph's rows are its repo's org's.
func TestGraphMovedRepo(t *testing.T) {
	t.Parallel()
	h, svc, cg := graphHarness(t)
	beta := newOrg(t, h, "beta", fixture.EnterpriseAcme, fixture.Dave)
	alice, dave := h.as(fixture.TokenAlice), h.as(fixture.TokenDave)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "lib", map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n",
		"lib/lib.go": "package lib\n\nfunc Run() {}\n"})
	h.srv.Git.Push(fixture.RepoWidgets, "side", "side", map[string]string{"lib/side.go": "package lib\n\nfunc Side() {}\n"})
	buildAll(t, h, svc)

	tr, err := alice.TransferRepositoryWithResponse(ctx, "acme", "widgets", nil, client.CreateTransfer{NewOwner: "beta"})
	want(t, "offer", tr, err, 202)
	ac, err := dave.AcceptRepositoryTransferWithResponse(ctx, "beta", tr.JSON202.Id, client.AcceptTransfer{})
	want(t, "accept", ac, err, 200)
	h.srv.Git.Push(fixture.RepoWidgets, "main", "more", map[string]string{"lib/more.go": "package lib\n\nfunc More() {}\n"})
	buildAll(t, h, svc)

	widgets := uuid.MustParse(fixture.RepoWidgets)
	r, err := dave.ListGraphBranchesWithResponse(ctx, "beta", "widgets", nil)
	want(t, "branches", r, err, 200)
	var refs []string
	for _, b := range r.JSON200.Branches {
		refs = append(refs, b.Ref)
	}
	slices.Sort(refs)
	if !slices.Equal(refs, []string{"main", "side"}) || len(r.JSON200.Builds) != 0 {
		t.Fatalf("branches after the move: %v, builds %+v", refs, r.JSON200.Builds)
	}
	reader := access.Caller{ID: widgets, Kind: "service", Grants: access.Grants{ReadRepos: []uuid.UUID{widgets}}}
	org, ok, err := cg.RepoOrg(ctx, reader, widgets)
	if err != nil || !ok || org != beta {
		t.Fatalf("graph org %v %v %v, want %s", org, ok, err, beta)
	}
}
