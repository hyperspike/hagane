package integration

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/server"
)

// TestGraphService: Hagane's graph API reads a repo's graph with that repo
// alone granted, so what the handler authorized is all a read can reach.
// Another repo's node is no node, and a branch with no graph has none.
func TestGraphService(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const payments, billing = "acme/platform/payments", "acme/platform/billing"
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: "main", Extractor: "codeboard/1",
		Commit: c1, Full: true, Files: repoV1()})
	f.ingest(t, f.member(t, "Billing writer", billing, testdb.Writer, false), codegraph.IngestInput{
		RepoID: testdb.RepoID(billing), OrgID: testdb.OrgID(billing), Repo: "billing", Ref: "main",
		Extractor: "codeboard/1", Commit: c1, Full: true,
		Files: []codegraph.File{goFile("charge.go", []string{"Charge"}, nil)}})

	svc := graphsvc.New(f.graphs, nil, nil)
	repo := func(path string) server.GraphRepo {
		return server.GraphRepo{RepoKey: server.RepoKey{ID: testdb.RepoID(path).String()},
			OrgID: testdb.OrgID(path).String(), Caller: uuid.NewString(), CallerKind: "user"}
	}

	rep, err := svc.Report(ctx, repo(payments), "main", false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Ref != "main" || rep.CommitId != c1 || rep.Stats.Files != 3 || rep.Stats.Nodes != 7 || rep.Stats.Edges == 0 {
		t.Fatalf("report: %+v", rep)
	}

	d, err := svc.Node(ctx, repo(payments), "lib.go::Run", api.GetGraphNodeParams{Ref: "main", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Run calls Clean, and lib.go contains it and main calls it: one edge
	// each way at limit 1, and more incoming.
	if d.Node.Key != "lib.go::Run" || d.CommitId != c1 || len(d.Neighbors) != 2 || !d.MoreIncoming || d.MoreOutgoing {
		t.Fatalf("node: %+v", d)
	}
	if d, err = svc.Node(ctx, repo(payments), "lib.go::Run", api.GetGraphNodeParams{Ref: "main", Limit: 50}); err != nil || len(d.Neighbors) != 3 || d.MoreIncoming {
		t.Fatalf("node, all edges: %+v %v", d, err)
	}

	for name, c := range map[string]struct {
		repo         string
		branch, node string
		want         error
	}{
		"another repo's node":        {payments, "main", "charge.go::Charge", server.ErrNoNode},
		"a name, not a key":          {payments, "main", "Run", server.ErrNoNode},
		"its own repo's":             {billing, "main", "lib.go::Run", server.ErrNoNode},
		"a branch with no graph":     {payments, "dev", "lib.go::Run", server.ErrNoGraph},
		"a repo the graph never saw": {"acme/data/warehouse", "main", "lib.go::Run", server.ErrNoGraph},
	} {
		if _, err := svc.Node(ctx, repo(c.repo), c.node, api.GetGraphNodeParams{Ref: c.branch, Limit: 10}); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if _, err := svc.Report(ctx, repo(payments), "dev", false); !errors.Is(err, server.ErrNoGraph) {
		t.Errorf("report of a branch with no graph: %v", err)
	}

	// util.go changes: Run depends on Clean, and main on Run.
	im, err := svc.Impact(ctx, repo(payments), server.GraphImpactInput{Base: "main", Head: "util-fix", Files: []string{"util.go", "new.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if im.Mode != "files" || im.BaseRef != "main" || im.Files != 1 || im.UnmatchedFiles != 1 || im.Changed == 0 || im.Dependents == 0 {
		t.Fatalf("impact: %+v", im)
	}
	// Neither files nor a head graph: the API says what to send.
	var inv *server.GraphInvalid
	if _, err := svc.Impact(ctx, repo(payments), server.GraphImpactInput{Base: "main", Head: "util-fix"}); !errors.As(err, &inv) {
		t.Errorf("impact of nothing: %v", err)
	}
}
