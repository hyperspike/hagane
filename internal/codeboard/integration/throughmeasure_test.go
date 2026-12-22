package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/module"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// modCacheFetcher serves module versions from the local module cache, as
// the proxy would, without the network. For measurements only.
type modCacheFetcher struct{ dir string }

func (f modCacheFetcher) Fetch(ctx context.Context, modPath, version string, packages []string, _ string) (*reference.GoModule, error) {
	esc, err := module.EscapePath(modPath)
	if err != nil {
		return nil, err
	}
	m := &reference.GoModule{Path: modPath, Version: version, Hash: "h1:modcache", Verified: reference.VerifiedProxyOnly}
	return m, reference.ExtractModule(ctx, os.DirFS(filepath.Join(f.dir, esc+"@"+version)), m, packages)
}

// TestMeasureThroughEdges measures step 5 on this repository
// (docs/decisions/reference-graphs.md): through edges, and the
// declarations whose affected tests grow. Set CODEBOARD_MEASURE_THROUGH=1.
func TestMeasureThroughEdges(t *testing.T) {
	if os.Getenv("CODEBOARD_MEASURE_THROUGH") == "" {
		t.Skip("set CODEBOARD_MEASURE_THROUGH=1 to measure")
	}
	ctx := context.Background()
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	cache := strings.TrimSpace(string(out))
	repo, err := client.OpenRepo("../../..")
	if err != nil {
		t.Fatal(err)
	}
	ignored, err := repo.Ignored("../../..")
	if err != nil {
		t.Fatal(err)
	}
	res, err := extract.Extract(ctx, extract.Options{Root: "../../..", Include: func(rel string) bool { return !ignored(rel) }}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	r := f.ingest(t, f.writer, codegraph.IngestInput{Repo: "codeboard", Ref: "main", Extractor: extract.Version, Commit: c1, Full: true, Files: res.Files})
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: modCacheFetcher{cache}, MaxFetches: 200}
	start := time.Now()
	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("worker: %+v in %s", pass, time.Since(start).Round(time.Millisecond))
	var tierNodes, summaries int
	_ = f.db.Admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM code_nodes n JOIN reference_tier t ON t.org_id = n.org_id),
		(SELECT count(*) FROM code_callback_summaries)`).Scan(&tierNodes, &summaries)
	t.Logf("tier: %d nodes, %d callback summaries", tierNodes, summaries)
	start = time.Now()
	if _, err := codegraph.NewMaintainer(f.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("maintenance with through edges: %s", time.Since(start).Round(time.Millisecond))

	rows, err := f.db.Admin.Query(ctx, `
SELECT s.key || ' -> ' || d.key, coalesce(v.key, ''), count(*) OVER () FROM code_edges e
JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst LEFT JOIN code_edge_vias ev ON ev.edge_id = e.id LEFT JOIN code_nodes v ON v.id = ev.via_node
WHERE e.graph_id = $1 AND e.origin_path = '.codeboard/through'`, r.GraphID)
	if err != nil {
		t.Fatal(err)
	}
	dsts, vias := map[string]bool{}, map[string]int{}
	total := 0
	for rows.Next() {
		var d, v string
		if err := rows.Scan(&d, &v, &total); err != nil {
			t.Fatal(err)
		}
		if len(vias) == 0 || vias[v] < 3 {
			t.Logf("  %s (via %s)", d, v)
		}
		d = d[strings.Index(d, " -> ")+4:]
		dsts[d] = true
		vias[v]++
	}
	rows.Close()
	t.Logf("through edges: %d to %d declarations; by via: %v", total, len(dsts), vias)

	ref := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "codeboard"}
	testsOf := func(key string) map[string]bool {
		_, im, err := f.graphs.Affected(ctx, f.writer, ref, key, 3, 200)
		if err != nil {
			t.Fatalf("affected %s: %v", key, err)
		}
		out := map[string]bool{}
		for _, tc := range im.Tests {
			out[tc.Key] = true
		}
		return out
	}
	with := map[string]map[string]bool{}
	for d := range dsts {
		with[d] = testsOf(d)
	}
	if _, err := f.db.Admin.Exec(ctx, `DELETE FROM code_edges WHERE graph_id = $1 AND origin_path = '.codeboard/through'`, r.GraphID); err != nil {
		t.Fatal(err)
	}
	grew, newTests, before0 := 0, 0, 0
	for d, after := range with {
		before := testsOf(d)
		if len(before) == 0 {
			before0++
		}
		added := 0
		for k := range after {
			if !before[k] {
				added++
			}
		}
		if added > 0 {
			grew++
			newTests += added
			t.Logf("  %s: %d tests before, %d after", d, len(before), len(after))
		}
	}
	t.Logf("declarations whose tests grew: %d of %d (%d had none before); test links added: %d", grew, len(dsts), before0, newTests)
}

// TestMeasureUpgradeImpact measures step 8 on this repository with
// versions from the local module cache (docs/decisions/reference-graphs.md).
// Set CODEBOARD_MEASURE_UPGRADE to "module@to,..." pairs.
func TestMeasureUpgradeImpact(t *testing.T) {
	spec := os.Getenv("CODEBOARD_MEASURE_UPGRADE")
	if spec == "" {
		t.Skip("set CODEBOARD_MEASURE_UPGRADE=golang.org/x/mod@v0.43.0,... to measure")
	}
	ctx := context.Background()
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	cache := strings.TrimSpace(string(out))
	repo, err := client.OpenRepo("../../..")
	if err != nil {
		t.Fatal(err)
	}
	ignored, err := repo.Ignored("../../..")
	if err != nil {
		t.Fatal(err)
	}
	res, err := extract.Extract(ctx, extract.Options{Root: "../../..", Include: func(rel string) bool { return !ignored(rel) }}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Repo: "codeboard", Ref: "main", Extractor: extract.Version, Commit: c1, Full: true, Files: res.Files})
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: modCacheFetcher{cache}, MaxFetches: 200}
	fetchDependencies(t, f.db)
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	ref := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "codeboard"}
	for _, pair := range strings.Split(spec, ",") {
		mod, to, _ := strings.Cut(pair, "@")
		in := codegraph.UpgradeInput{Dependency: "go:" + mod, To: to}
		if _, up, err := f.graphs.UpgradeImpact(ctx, f.writer, ref, in); err != nil || !up.Pending {
			t.Fatalf("%s: first call %+v %v", pair, up, err)
		}
		start := time.Now()
		fetchDependencies(t, f.db)
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		fetch := time.Since(start)
		start = time.Now()
		_, up, err := f.graphs.UpgradeImpact(ctx, f.writer, ref, in)
		if err != nil || up.Pending {
			t.Fatalf("%s: %+v %v", pair, up, err)
		}
		t.Logf("%s from %v: fetch %s, compare %s; counts %+v", pair, up.From, fetch.Round(time.Millisecond),
			time.Since(start).Round(time.Millisecond), up.Counts)
		for _, tg := range up.Targets {
			if tg.Change != "unchanged" {
				t.Logf("  %s %s: %q -> %q (%d uses, first %s)", tg.Change, tg.Target, tg.Before, tg.After, len(tg.Uses), tg.Uses[0].Node.Key)
			}
		}
	}
}
