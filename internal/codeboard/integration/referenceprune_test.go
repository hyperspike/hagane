package integration

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestReferencePrune (migration 00067): a dependency version no tenant
// needs any more goes once its graph is older than the grace, with its
// fetch state, so a later use fetches it again. A version still used,
// pinned by a manifest, resolved into, or younger than the grace stays.
func TestReferencePrune(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	maintainer := f.member(t, "Payments maintainer", scope, testdb.Maintainer, false)
	if _, _, err := reference.InitTier(ctx, f.db.Operator); err != nil {
		t.Fatal(err)
	}
	tier, err := reference.LoadTier(ctx, f.db.Reference)
	if err != nil {
		t.Fatal(err)
	}
	module := func(name string) string {
		return writeModule(t, map[string]string{
			"go.mod": "module example.com/" + name + "\n\ngo 1.21\n",
			"lib.go": "package " + name + "\n\n// Do does it.\nfunc Do() {}\n",
		})
	}
	fake := &fakeModules{t: t, dirs: map[string]string{}}
	for _, m := range []string{"used", "gone", "pinned", "inferred"} {
		fake.dirs["example.com/"+m+"@v1.0.0"] = module(m)
	}
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: fake}

	// ingest writes the repo's main branch: a use of each of uses at
	// v1.0.0 (or at the version after @), and a go.mod declaring pins.
	commit, head := 0, ""
	ingest := func(uses []string, pins ...string) codegraph.IngestResult {
		main := goFile("main.go", []string{"main"}, nil)
		for _, u := range uses {
			pkg, version, ok := strings.Cut(u, "@")
			if !ok {
				version = "v1.0.0"
			}
			main.ExternalRefs = append(main.ExternalRefs, codegraph.ExternalRef{Src: "main.go::main", Kind: "calls",
				Ecosystem: "go", Package: "example.com/" + pkg, Version: version, Target: ".::Do", Line: 3})
		}
		mod := codegraph.File{Path: "go.mod", Language: "gomod", Nodes: []codegraph.Node{{Key: "go.mod", Kind: "file", Name: "go.mod"}}}
		for _, p := range pins {
			mod.Nodes = append(mod.Nodes, codegraph.Node{Key: "dep:go:example.com/" + p, Kind: "dependency", Name: "example.com/" + p,
				Attrs: map[string]any{"ecosystem": "go", "declared": map[string]any{"go.mod": "v1.0.0"}}})
		}
		commit++
		in := codegraph.IngestInput{Repo: "on", Ref: "main", Extractor: "codeboard/1", BaseCommit: head,
			Commit: strings.Repeat(string(rune('0'+commit)), 40), Full: true, Files: []codegraph.File{main, mod}}
		head = in.Commit
		return f.ingest(t, f.writer, in)
	}
	tierVersions := func() []string {
		t.Helper()
		rows, err := f.db.Admin.Query(ctx, `SELECT r.name || '@' || g.ref FROM code_graphs g JOIN code_repos r ON r.id = g.repo_id
WHERE r.org_id = cb_reference_org() ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}

	ingest([]string{"used", "gone", "pinned", "inferred"})
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, testdb.RepoID(scope+"#on"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	all := []string{"go:example.com/gone@v1.0.0", "go:example.com/inferred@v1.0.0", "go:example.com/pinned@v1.0.0", "go:example.com/used@v1.0.0"}
	if got := tierVersions(); !slices.Equal(got, all) {
		t.Fatalf("fetched %v", got)
	}

	// The branch moves on: it still uses one, pins another in go.mod, and
	// uses a third at a version the tier lacks, which resolves to v1.0.0's
	// nodes (as the nearest version would). Fetching is off, so v9 isn't
	// asked for.
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, testdb.RepoID(scope+"#on"), false); err != nil {
		t.Fatal(err)
	}
	g := ingest([]string{"used", "inferred@v9.0.0"}, "pinned")
	if _, err := f.db.Admin.Exec(ctx, `UPDATE code_external_refs x SET resolved_node = n.id, resolved_provenance = 'inferred', resolved_at = now()
FROM code_nodes n JOIN code_graphs bg ON bg.id = n.graph_id JOIN code_repos br ON br.id = bg.repo_id
WHERE x.graph_id = $1 AND x.package = 'example.com/inferred' AND br.name = 'go:example.com/inferred' AND n.kind = 'file'`, g.GraphID); err != nil {
		t.Fatal(err)
	}

	// Younger than the grace: nothing goes.
	if pruned, err := w.Prune(ctx, tier, time.Hour, 100); err != nil || len(pruned) != 0 {
		t.Fatalf("pruned within the grace: %v %v", pruned, err)
	}
	pruned, err := w.Prune(ctx, tier, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if want := []reference.Pruned{{Ecosystem: "go", Package: "example.com/gone", Version: "v1.0.0"}}; !slices.Equal(pruned, want) {
		t.Fatalf("pruned %v, want %v", pruned, want)
	}
	if got := tierVersions(); !slices.Equal(got, []string{all[1], all[2], all[3]}) {
		t.Fatalf("left %v", got)
	}
	var n int
	if err := f.db.Admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM reference_fetches WHERE package = 'example.com/gone')
     + (SELECT count(*) FROM code_repos WHERE name = 'go:example.com/gone')
     + (SELECT count(*) FROM code_graph_commits c JOIN code_repos r ON r.id = c.repo_id WHERE r.name = 'go:example.com/gone')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the pruned version left %d rows behind (%v)", n, err)
	}

	// Once the pin and the inferred use go too, so do their versions.
	ingest([]string{"used"})
	if pruned, err = w.Prune(ctx, tier, 0, 100); err != nil || len(pruned) != 2 {
		t.Fatalf("pruned %v %v, want pinned and inferred", pruned, err)
	}

	// A use of the pruned version again fetches it again.
	ingest([]string{"used", "gone"})
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, testdb.RepoID(scope+"#on"), true); err != nil {
		t.Fatal(err)
	}
	before := len(fake.calls)
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fake.calls[before:]; !slices.Equal(got, []string{"example.com/gone@v1.0.0 example.com/gone"}) {
		t.Fatalf("fetched again %v", got)
	}
	if got := tierVersions(); !slices.Equal(got, []string{all[0], all[3]}) {
		t.Fatalf("tier %v", got)
	}

	// The worker prunes in its pass once PruneAfter is set.
	ingest([]string{"used"})
	w.PruneAfter = time.Nanosecond
	pass, err := w.RunOnce(ctx)
	if err != nil || pass.Pruned != 1 {
		t.Fatalf("pass %+v %v, want gone pruned", pass, err)
	}
}

// TestReferenceRebuildNeeded (migration 00068): a tier graph an older
// extractor built is extracted again only while something needs it. A
// rebuild restarts the graph's idle time, so rebuilding one nothing uses
// would keep pruning from ever removing it.
func TestReferenceRebuildNeeded(t *testing.T) {
	f := newGraphFixture(t)
	ctx := context.Background()
	const scope = "acme/platform/payments"
	maintainer := f.member(t, "Payments maintainer", scope, testdb.Maintainer, false)
	if _, _, err := reference.InitTier(ctx, f.db.Operator); err != nil {
		t.Fatal(err)
	}
	fake := &fakeModules{t: t, dirs: map[string]string{}}
	for _, m := range []string{"used", "unused"} {
		fake.dirs["example.com/"+m+"@v1.0.0"] = writeModule(t, map[string]string{
			"go.mod": "module example.com/" + m + "\n\ngo 1.21\n",
			"lib.go": "package " + m + "\n\n// Do does it.\nfunc Do() {}\n",
		})
	}
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: fake}
	commit, head := 0, ""
	ingest := func(uses ...string) {
		main := goFile("main.go", []string{"main"}, nil)
		for _, u := range uses {
			main.ExternalRefs = append(main.ExternalRefs, codegraph.ExternalRef{Src: "main.go::main", Kind: "calls",
				Ecosystem: "go", Package: "example.com/" + u, Version: "v1.0.0", Target: ".::Do", Line: 3})
		}
		commit++
		in := codegraph.IngestInput{Repo: "on", Ref: "main", Extractor: "codeboard/1", BaseCommit: head,
			Commit: strings.Repeat(string(rune('0'+commit)), 40), Full: true, Files: []codegraph.File{main}}
		head = in.Commit
		f.ingest(t, f.writer, in)
	}
	ingest("used", "unused")
	if _, err := f.graphs.SetFetchDependencies(ctx, maintainer, testdb.RepoID(scope+"#on"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// The branch stops using one; then both graphs look built by an older
	// extractor.
	ingest("used")
	if _, err := f.db.Admin.Exec(ctx, `UPDATE code_graphs SET extractor = 'codeboard/0' WHERE org_id = cb_reference_org()`); err != nil {
		t.Fatal(err)
	}
	stale := func() []string {
		t.Helper()
		var out []string
		if err := f.db.Reference.QueryRow(ctx, `SELECT coalesce(array_agg(repo || '@' || ref ORDER BY repo), '{}') FROM cb_reference_stale($1, 20)`, extract.Version).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := stale(); !slices.Equal(got, []string{"go:example.com/used@v1.0.0"}) {
		t.Fatalf("stale %v, want only the used version", got)
	}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	extractors := map[string]string{}
	rows, err := f.db.Admin.Query(ctx, `SELECT r.name, g.extractor FROM code_graphs g JOIN code_repos r ON r.id = g.repo_id WHERE r.org_id = cb_reference_org()`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name, ex string
		if err := rows.Scan(&name, &ex); err != nil {
			t.Fatal(err)
		}
		extractors[name] = ex
	}
	rows.Close()
	if extractors["go:example.com/used"] != extract.Version || extractors["go:example.com/unused"] != "codeboard/0" {
		t.Fatalf("extractors after a pass: %v", extractors)
	}
	if got := stale(); len(got) != 0 {
		t.Fatalf("stale after a pass: %v", got)
	}
}
