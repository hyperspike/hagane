package integration

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// TestFetchDependenciesSetting: fetching a repository's dependencies is off
// until a maintainer of its own scope turns it on; the graph listing shows
// it on every branch, and each change is audited.
func TestFetchDependenciesSetting(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	maintainer := f.member(t, "Payments maintainer", scope, memory.RoleMaintainer, false)
	for _, ref := range []string{"main", "feature"} {
		f.ingest(t, f.writer, codegraph.IngestInput{Repo: "payments-api", Ref: ref, Extractor: "codeboard/1",
			Commit: c1, Full: true, Files: repoV1()})
	}
	fetching := func() []bool {
		t.Helper()
		gs, err := f.graphs.ListGraphs(ctx, f.writer, scope)
		if err != nil {
			t.Fatal(err)
		}
		var out []bool
		for _, g := range gs {
			out = append(out, g.FetchDependencies)
		}
		return out
	}
	if got := fetching(); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("new repository fetches dependencies: %v", got)
	}

	reader := f.member(t, "Payments reader", scope, memory.RoleReader, false)
	billing := f.member(t, "Billing maintainer", "acme/platform/billing", memory.RoleMaintainer, false)
	for _, c := range []struct {
		who  memory.Principal
		want error
	}{
		{reader, memory.ErrForbidden},
		{f.writer, memory.ErrForbidden},
		{billing, memory.ErrNotFound}, // sibling project: hidden, not forbidden
	} {
		if _, err := f.graphs.SetFetchDependencies(ctx, c.who, scope, "payments-api", true); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.who.DisplayName, err, c.want)
		}
	}
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, scope, "nope", true); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("unknown repository: got %v, want not found", err)
	}
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, scope, " ", true); err == nil {
		t.Error("setting without a repo accepted")
	}
	if got := fetching(); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("refused changes applied: %v", got)
	}

	res, err := f.graphs.SetFetchDependencies(ctx, maintainer, scope, "payments-api", true)
	if err != nil || res != (codegraph.RepoSettings{Repo: "payments-api", FetchDependencies: true}) {
		t.Fatalf("turn on: %+v %v", res, err)
	}
	if got := fetching(); !slices.Equal(got, []bool{true, true}) {
		t.Fatalf("after turning on: %v", got)
	}
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, scope, "payments-api", false); err != nil {
		t.Fatal(err)
	}
	if got := fetching(); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("after turning off: %v", got)
	}

	var audited []bool
	rows, err := f.db.Admin.Query(ctx, `SELECT (details->>'fetch_dependencies')::boolean FROM audit_events
WHERE action = 'code_repo.fetch_dependencies' AND outcome = 'success' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	if audited, err = pgx.CollectRows(rows, pgx.RowTo[bool]); err != nil || !slices.Equal(audited, []bool{true, false}) {
		t.Fatalf("audit %v %v", audited, err)
	}
}

// TestFetchDependenciesGatesTheWorker: the reference worker fetches only
// what repositories that fetch dependencies use. A repository that does
// not still resolves into the graphs fetched for another, and once turned
// on, its own dependencies are fetched on the next pass.
func TestFetchDependenciesGatesTheWorker(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	maintainer := f.member(t, "Payments maintainer", scope, memory.RoleMaintainer, false)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	module := func(name string) string {
		return writeModule(t, map[string]string{
			"go.mod": "module example.com/" + name + "\n\ngo 1.21\n",
			"lib.go": "package " + name + "\n\n// Do does it.\nfunc Do() {}\n",
		})
	}
	fake := &fakeModules{t: t, dirs: map[string]string{
		"example.com/shared@v1.0.0": module("shared"),
		"example.com/own@v1.0.0":    module("own"),
	}}
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: fake}
	ingest := func(repo string, pkgs ...string) codegraph.IngestResult {
		main := goFile("main.go", []string{"main"}, nil)
		for _, p := range pkgs {
			main.ExternalRefs = append(main.ExternalRefs, codegraph.ExternalRef{Src: "main.go::main", Kind: "calls",
				Ecosystem: "go", Package: p, Version: "v1.0.0", Target: ".::Do", Line: 3})
		}
		return f.ingest(t, f.writer, codegraph.IngestInput{Repo: repo, Ref: "main", Extractor: "codeboard/1",
			Commit: c1, Full: true, Files: []codegraph.File{main}})
	}
	on := ingest("on", "example.com/shared")
	off := ingest("off", "example.com/shared", "example.com/own")

	// Nothing fetches yet: the worker asks for nothing, and does not
	// re-extract the tier's graphs either.
	if pass, err := w.RunOnce(ctx); err != nil || pass.Versions != 0 || len(fake.calls) != 0 {
		t.Fatalf("pass with fetching off everywhere: %+v %v, fetched %v", pass, err, fake.calls)
	}
	var fetchingAny bool
	if err := f.db.Reference.QueryRow(ctx, `SELECT cb_reference_fetching()`).Scan(&fetchingAny); err != nil || fetchingAny {
		t.Fatalf("cb_reference_fetching() = %v %v", fetchingAny, err)
	}

	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, scope, "on", true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"example.com/shared@v1.0.0 example.com/shared"}; !slices.Equal(fake.calls, want) {
		t.Fatalf("fetches %v, want %v (only what the repository that fetches uses)", fake.calls, want)
	}
	resolved := func(graph codegraph.IngestResult) []string {
		t.Helper()
		var out []string
		err := postgres.WithActorReadTx(ctx, f.pool, f.writer.Actor(), func(tx postgres.Tx) error {
			rows, err := tx.Query(ctx, `SELECT package FROM code_external_refs
WHERE graph_id = $1 AND resolved_node IS NOT NULL ORDER BY package`, graph.GraphID)
			if err != nil {
				return err
			}
			out, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := resolved(on); !slices.Equal(got, []string{"example.com/shared"}) {
		t.Errorf("on resolved %v", got)
	}
	// The repository that does not fetch resolves into what was fetched.
	if got := resolved(off); !slices.Equal(got, []string{"example.com/shared"}) {
		t.Errorf("off resolved %v", got)
	}

	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, scope, "off", true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if want := "example.com/own@v1.0.0 example.com/own"; len(fake.calls) != 2 || fake.calls[1] != want {
		t.Fatalf("fetches %v, want %s next", fake.calls, want)
	}
	if got := resolved(off); !slices.Equal(got, []string{"example.com/own", "example.com/shared"}) {
		t.Errorf("off resolved %v after turning on", got)
	}
}

// TestFetchDependenciesPathEcosystems: the path ecosystems' wanted
// versions (cb_reference_wanted, 00047) come only from repositories that
// fetch dependencies.
func TestFetchDependenciesPathEcosystems(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	maintainer := f.member(t, "Payments maintainer", scope, memory.RoleMaintainer, false)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	main := goFile("main.go", []string{"main"}, nil)
	main.ExternalRefs = []codegraph.ExternalRef{{Src: "main.go::main", Kind: "calls", Ecosystem: "npm",
		Package: "left-pad", Version: "1.3.0", Target: "index.js::leftPad", Line: 3}}
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "web", Ref: "main", Extractor: "codeboard/1",
		Commit: c1, Full: true, Files: []codegraph.File{main}})
	wanted := func() []string {
		t.Helper()
		rows, err := f.db.Reference.Query(ctx, `SELECT package || '@' || version FROM cb_reference_wanted('npm')`)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := wanted(); len(got) != 0 {
		t.Fatalf("wanted with fetching off: %v", got)
	}
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, scope, "web", true); err != nil {
		t.Fatal(err)
	}
	if got := wanted(); !slices.Equal(got, []string{"left-pad@1.3.0"}) {
		t.Fatalf("wanted with fetching on: %v", got)
	}
}

// TestFetchDependenciesOffStillResolvesLater: a repository that does not
// fetch dependencies resolves its uses into graphs the tier already has,
// even when no repository that fetches still waits on them. Migration
// 00047 promised this ("Uses still resolve into the dependency graphs
// already fetched"), but the wanted lists read only fetching repositories'
// unresolved uses, so a graph ingested (or fully re-ingested, as an
// extractor change forces) after the version was fetched never resolved:
// on the LAN stack, codeboard's 5,968 uses at codeboard/103, with
// connectrpc.com/connect/v2@v2.0.2 in the tier, and none of its through
// edges.
func TestFetchDependenciesOffStillResolvesLater(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	maintainer := f.member(t, "Payments maintainer", scope, memory.RoleMaintainer, false)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeModules{t: t, dirs: map[string]string{
		"example.com/shared@v1.0.0": writeModule(t, map[string]string{
			"go.mod": "module example.com/shared\n\ngo 1.21\n",
			"lib.go": "package shared\n\n// Do does it.\nfunc Do() {}\n",
		}),
	}}
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: fake}
	ingest := func(repo, base, commit string) codegraph.IngestResult {
		main := goFile("main.go", []string{"main"}, nil)
		main.ExternalRefs = []codegraph.ExternalRef{{Src: "main.go::main", Kind: "calls",
			Ecosystem: "go", Package: "example.com/shared", Version: "v1.0.0", Target: ".::Do", Line: 3}}
		return f.ingest(t, f.writer, codegraph.IngestInput{Repo: repo, Ref: "main", Extractor: "codeboard/1",
			BaseCommit: base, Commit: commit, Full: true, Files: []codegraph.File{main}})
	}
	resolved := func(graph codegraph.IngestResult) int {
		t.Helper()
		var n int
		if err := postgres.WithActorReadTx(ctx, f.pool, f.writer.Actor(), func(tx postgres.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM code_external_refs
WHERE graph_id = $1 AND resolved_node IS NOT NULL`, graph.GraphID).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// One repository fetches example.com/shared@v1.0.0, then stops.
	ingest("on", "", c1)
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, scope, "on", true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("fetches %v, want example.com/shared once", fake.calls)
	}
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, scope, "on", false); err != nil {
		t.Fatal(err)
	}

	// A repository synced later, and the first one re-ingested in full,
	// resolve into the graph already fetched, without fetching again.
	late := ingest("late", "", c1)
	again := ingest("on", c1, c2)
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := resolved(late); got != 1 {
		t.Errorf("late repository resolved %d uses, want 1", got)
	}
	if got := resolved(again); got != 1 {
		t.Errorf("re-ingested repository resolved %d uses, want 1", got)
	}
	if len(fake.calls) != 1 {
		t.Errorf("fetches %v: a repository that does not fetch fetched", fake.calls)
	}
}
