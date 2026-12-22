package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// TestUpgradeImpact: graph_upgrade_impact compares the version a graph
// uses with another, requesting the other from the reference worker when
// the tier lacks it, and reports each used symbol as removed, changed or
// unchanged with its uses (docs/decisions/reference-graphs.md, step 8).
func TestUpgradeImpact(t *testing.T) {
	ctx := context.Background()
	e := newGraphEnv(t, 0)
	if _, _, err := reference.InitTier(ctx, e.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	v1 := writeModule(t, map[string]string{
		"go.mod": "module example.com/lib\n\ngo 1.21\n",
		"lib.go": "package lib\n\n// Foo goes away.\nfunc Foo() {}\n\n// Bar gains a parameter.\nfunc Bar() int { return 1 }\n\n// Baz stays.\nfunc Baz() {}\n\n" +
			"// Old is unused by the app and goes away.\nfunc Old() {}\n",
	})
	v2 := writeModule(t, map[string]string{
		"go.mod": "module example.com/lib\n\ngo 1.21\n",
		"lib.go": "package lib\n\n// Bar gains a parameter.\nfunc Bar(n int) int { return n }\n\n// Baz stays.\nfunc Baz() {}\n\n// New is new.\nfunc New() {}\n",
	})
	fake := &fakeModules{t: t, dirs: map[string]string{"example.com/lib@v1.0.0": v1, "example.com/lib@v1.1.0": v2}}
	app := writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.24\n\nrequire example.com/lib v1.0.0\n",
		"cmd/main.go": `package cmd

import "example.com/lib"

func Run() int {
	lib.Foo()
	lib.Baz()
	return lib.Bar()
}

func Other() { lib.Foo() }

// Ghost is in neither version: unknown, not removed.
func Haunt() { _ = lib.Ghost }
`,
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	writer := e.member(t, "Upgrade writer", "acme/platform/payments", memory.RoleWriter, false)
	if _, err := codegraph.NewService(e.pool, e.svc).Ingest(ctx, writer, codegraph.IngestInput{Scope: "acme/platform/payments",
		Repo: "app", Ref: "main", Commit: c1, Full: true, Extractor: extract.Version, Files: res.Files}); err != nil {
		t.Fatal(err)
	}
	w := &reference.Worker{Pool: e.db.Reference, Fetcher: fake}
	fetchDependencies(t, e.db)
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := auth.NewPATs(e.db.Admin).Issue(ctx, writer.ID, "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := (&mcpEnv{url: e.url + "/mcp", tr: e.tree}).connect(t, tok.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	s := &mcpSession{t: t, cs: cs}
	args := map[string]any{"scope": "acme/platform/payments", "repo": "app", "dependency": "go:example.com/lib", "to": "v1.1.0"}

	// v1.1.0 is not in the tier: requested, pending.
	up := decode[codegraph.UpgradeImpact](t, s.ok("graph_upgrade_impact", args)["upgrade"])
	if !up.Pending || !strings.Contains(up.Note, "v1.1.0") || len(up.From) != 1 || up.From[0] != "v1.0.0" {
		t.Fatalf("before the fetch: %+v", up)
	}
	fetchDependencies(t, e.db)
	if pass, err := w.RunOnce(ctx); err != nil || pass.Fetched != 1 {
		t.Fatalf("worker serving the request: %+v %v", pass, err)
	}
	var left int
	if err := e.db.Admin.QueryRow(ctx, `SELECT count(*) FROM reference_requests`).Scan(&left); err != nil || left != 0 {
		t.Errorf("requests left after serving: %d %v", left, err)
	}

	out := s.ok("graph_upgrade_impact", args)
	up = decode[codegraph.UpgradeImpact](t, out["upgrade"])
	if up.Pending {
		t.Fatalf("still pending: %+v", up)
	}
	got := map[string]string{}
	for _, tg := range up.Targets {
		got[tg.Target] = tg.Change
	}
	want := map[string]string{".::Foo": "removed", ".::Bar": "changed", ".::Baz": "unchanged", ".::Ghost": "unknown"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q (all %v)", k, got[k], v, got)
		}
	}
	if up.Targets[0].Target != ".::Foo" || len(up.Targets[0].Uses) != 2 {
		t.Errorf("the removed symbol first, with both uses: %+v", up.Targets[0])
	}
	c := up.Counts
	if c.Removed != 1 || c.Changed != 1 || c.Unchanged != 1 || c.Unknown != 1 || c.BrokenUses != 2 || c.ChangedUses != 1 || c.Files != 1 {
		t.Errorf("counts %+v", c)
	}
	api := map[string]string{}
	for _, a := range up.API {
		api[a.Key] = a.Change
	}
	if api[".::New"] != "added" || api[".::Old"] != "removed" || api[".::Foo"] != "removed" || api[".::Bar"] != "changed" {
		t.Errorf("api changes %v", api)
	}
	if n, _ := out["notice"].(string); !strings.Contains(n, "THIRD-PARTY") {
		t.Errorf("notice: %q", n)
	}

	// Refusals.
	for name, a := range map[string]map[string]any{
		"a version that is not semver": {"dependency": "go:example.com/lib", "to": "latest"},
		"a version in dependency":      {"dependency": "go:example.com/lib@v1.0.0", "to": "v1.1.0"},
		"another ecosystem":            {"dependency": "cargo:serde", "to": "v1.0.0"},
	} {
		a["scope"], a["repo"] = "acme/platform/payments", "app"
		if bad, isErr := call(t, cs, "graph_upgrade_impact", a); !isErr || errCode(bad) != "invalid_argument" {
			t.Errorf("%s: %v", name, bad)
		}
	}
	if bad, isErr := call(t, cs, "graph_upgrade_impact", map[string]any{"scope": "acme/platform/payments", "repo": "app",
		"dependency": "go:example.com/unused", "to": "v1.0.0"}); !isErr || errCode(bad) != "not_found" {
		t.Errorf("a dependency the graph does not use: %v", bad)
	}
	if _, err := reference.NewPrivateModulesSettings(e.db.Operator).Set(ctx, nil, "acme", "example.com/lib"); err != nil {
		t.Fatal(err)
	}
	if bad, isErr := call(t, cs, "graph_upgrade_impact", args); !isErr || errCode(bad) != "invalid_argument" {
		t.Errorf("a private module: %v", bad)
	}
}
