package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/testdb"
)

// TestAdvisories: OSV records imported from a bulk zip match a Go
// module's required version at the level each reaches: one naming a
// symbol that the tenant's call reaches through the dependency's own code
// (in a package the used one imports, fetched with it) is reachable, one
// naming none stays imported, one naming a symbol in a package nothing
// imports is asked for and then stays imported, and one fixed before the
// version does not match.
func TestAdvisories(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	tier, _, err := reference.InitTier(ctx, f.db.Operator)
	if err != nil {
		t.Fatal(err)
	}
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for name, body := range map[string]string{
		"GO-2026-0001.json": `{"id":"GO-2026-0001","modified":"2026-11-01T00:00:00Z","aliases":["CVE-2026-1111"],"summary":"Parse panics on long input",
 "affected":[{"package":{"ecosystem":"Go","name":"example.com/lib"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.4.2"}]}],
 "ecosystem_specific":{"imports":[{"path":"example.com/lib/parse","symbols":["Parse"]}]}}]}`,
		"GHSA-aaaa-bbbb-cccc.json": `{"id":"GHSA-aaaa-bbbb-cccc","modified":"2026-11-02T00:00:00Z","summary":"Weak defaults",
 "affected":[{"package":{"ecosystem":"Go","name":"example.com/lib"},"ranges":[{"type":"SEMVER","events":[{"introduced":"1.0.0"},{"fixed":"2.0.0"}]}]}],
 "database_specific":{"severity":"HIGH"}}`,
		"GO-2026-0002.json": `{"id":"GO-2026-0002","modified":"2026-11-03T00:00:00Z","summary":"Old bug",
 "affected":[{"package":{"ecosystem":"Go","name":"example.com/lib"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.2.0"}]}]}]}`,
		"GO-2026-0003.json": `{"id":"GO-2026-0003","modified":"2026-11-04T00:00:00Z","summary":"Unused helper misbehaves",
 "affected":[{"package":{"ecosystem":"Go","name":"example.com/lib"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.5.0"}]}],
 "ecosystem_specific":{"imports":[{"path":"example.com/lib/unused","symbols":["Bad"]}]}}]}`,
	} {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	res, err := reference.ImportAdvisories(ctx, f.db.Reference, tier, "go", bytes.NewReader(zb.Bytes()), int64(zb.Len()))
	if err != nil || res.Records != 4 {
		t.Fatalf("import: %+v %v", res, err)
	}
	// Importing again changes nothing (same modified times).
	if _, err := reference.ImportAdvisories(ctx, f.db.Reference, tier, "go", bytes.NewReader(zb.Bytes()), int64(zb.Len())); err != nil {
		t.Fatal(err)
	}

	lib := writeModule(t, map[string]string{
		"LICENSE":        "Copyright 2026 Example\n\nPermission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted, provided that the above copyright notice and this permission notice appear in all copies.\n",
		"go.mod":         "module example.com/lib\n\ngo 1.21\n",
		"lib.go":         "package lib\n\nimport \"example.com/lib/parse\"\n\n// Run parses.\nfunc Run(s string) { parse.Parse(s) }\n\n// Safe does not.\nfunc Safe() {}\n",
		"parse/parse.go": "package parse\n\n// Parse parses.\nfunc Parse(s string) {}\n",
		"unused/bad.go":  "package unused\n\n// Bad is imported by nothing.\nfunc Bad() {}\n",
	})
	app := writeModule(t, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.21\n\nrequire example.com/lib v1.4.1\n",
		"main.go": "package main\n\nimport \"example.com/lib\"\n\nfunc main() { lib.Run(\"x\") }\n\nfunc other() { lib.Safe() }\n",
	})
	out, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: out.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: &fakeModules{t: t, dirs: map[string]string{"example.com/lib@v1.4.1": lib}}}
	fetchDependencies(t, f.db)
	if pass, err := w.RunOnce(ctx); err != nil || pass.Fetched != 1 {
		t.Fatalf("worker: %+v %v", pass, err)
	}

	sel := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	// The fetched version's licence file says its licence, for the SBOM,
	// and the manifest declaring it, for licence compliance.
	if _, deps, _, err := f.graphs.Dependencies(ctx, f.writer, sel); err != nil || len(deps) != 1 || deps[0].Licences["v1.4.1"] != "ISC" ||
		!slices.Equal(deps[0].Manifests, []string{"go.mod"}) {
		t.Fatalf("licences: %+v %v", deps, err)
	}
	// The tier holds the package the uses name and the module's packages
	// it imports (parse), so GO-2026-0001 is reachable at once; unused is
	// in neither, so GO-2026-0003's package is asked for, and the next pass
	// fetches it.
	_, rep, err := f.graphs.Advisories(ctx, f.writer, sel, codegraph.AdvisoryInput{Advisory: "GO-2026-0001"})
	if err != nil || len(rep.Matches) != 1 || rep.Matches[0].Level != codegraph.LevelReachable {
		t.Fatalf("with parse fetched alongside lib: %+v %v", rep.Matches, err)
	}
	_, rep, err = f.graphs.Advisories(ctx, f.writer, sel, codegraph.AdvisoryInput{Advisory: "GO-2026-0003"})
	if err != nil || len(rep.Matches) != 1 || !rep.Matches[0].Pending || rep.Matches[0].Level != codegraph.LevelImported {
		t.Fatalf("before the package is fetched: %+v %v", rep.Matches, err)
	}
	fetchDependencies(t, f.db)
	if pass, err := w.RunOnce(ctx); err != nil || pass.Fetched != 1 {
		t.Fatalf("second worker pass: %+v %v", pass, err)
	}
	_, rep, err = f.graphs.Advisories(ctx, f.writer, sel, codegraph.AdvisoryInput{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]codegraph.AdvisoryMatch{}
	for _, m := range rep.Matches {
		got[m.Advisory] = m
	}
	if len(rep.Matches) != 3 {
		t.Errorf("matches %+v", rep.Matches)
	}
	if u := got["GO-2026-0003"]; u.Level != codegraph.LevelImported || u.Pending || !strings.Contains(u.Why, "no use reaches") {
		t.Errorf("GO-2026-0003: %+v", u)
	}
	r := got["GO-2026-0001"]
	if r.Level != codegraph.LevelReachable || r.Fixed != "1.4.2" || r.Version != "v1.4.1" || r.VersionFrom != "required" ||
		len(r.Reach) != 1 || r.Reach[0].Node != ".::main" || r.Reach[0].Target != ".::Run" || r.Reach[0].Direct {
		t.Errorf("GO-2026-0001: %+v", r)
	}
	if i := got["GHSA-aaaa-bbbb-cccc"]; i.Level != codegraph.LevelImported || i.Severity != "HIGH" || i.Why == "" {
		t.Errorf("GHSA: %+v", i)
	}
	if rep.Matches[0].Advisory != "GO-2026-0001" {
		t.Errorf("reachable first: %+v", rep.Matches[0])
	}
	// Filters: by alias, and by level.
	if _, rep, err := f.graphs.Advisories(ctx, f.writer, sel, codegraph.AdvisoryInput{Advisory: "cve-2026-1111"}); err != nil || len(rep.Matches) != 1 {
		t.Errorf("by alias: %+v %v", rep.Matches, err)
	}
	if _, rep, err := f.graphs.Advisories(ctx, f.writer, sel, codegraph.AdvisoryInput{MinLevel: "reachable"}); err != nil || len(rep.Matches) != 1 {
		t.Errorf("reachable only: %+v %v", rep.Matches, err)
	}
}

// TestAdvisoriesThroughDependencies: a vulnerable module the tenant's code
// never uses, required only indirectly, is reachable through another
// dependency whose own code calls into it. The reference worker fetches
// the vulnerable module at the version the tenant requires (v1.3.0), not
// the lower one the middle module's go.mod asks for, with the package the
// middle module names and the one that package imports (wire), and the
// match names the middle module it goes through.
func TestAdvisoriesThroughDependencies(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	tier, _, err := reference.InitTier(ctx, f.db.Operator)
	if err != nil {
		t.Fatal(err)
	}
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	w0, _ := zw.Create("GO-2026-0100.json")
	_, _ = w0.Write([]byte(`{"id":"GO-2026-0100","modified":"2026-11-01T00:00:00Z","summary":"Write corrupts frames",
 "affected":[{"package":{"ecosystem":"Go","name":"example.com/vuln"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.4.0"}]}],
 "ecosystem_specific":{"imports":[{"path":"example.com/vuln/wire","symbols":["Write"]}]}}]}`))
	_ = zw.Close()
	if _, err := reference.ImportAdvisories(ctx, f.db.Reference, tier, "go", bytes.NewReader(zb.Bytes()), int64(zb.Len())); err != nil {
		t.Fatal(err)
	}
	vuln := map[string]string{
		"go.mod":           "module example.com/vuln\n\ngo 1.21\n",
		"client/client.go": "package client\n\nimport \"example.com/vuln/wire\"\n\n// Dial dials.\nfunc Dial() { wire.Write() }\n",
		"wire/wire.go":     "package wire\n\n// Write writes.\nfunc Write() {}\n",
		"other/other.go":   "package other\n\n// Unrelated is fetched by nobody.\nfunc Unrelated() {}\n",
	}
	mid := writeModule(t, map[string]string{
		"go.mod": "module example.com/mid\n\ngo 1.21\n\nrequire example.com/vuln v1.1.0\n",
		"mid.go": "package mid\n\nimport \"example.com/vuln/client\"\n\n// Do dials.\nfunc Do() { client.Dial() }\n\n// Idle does not.\nfunc Idle() {}\n",
	})
	app := writeModule(t, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.21\n\nrequire example.com/mid v1.0.0\n\nrequire example.com/vuln v1.3.0 // indirect\n",
		"main.go": "package main\n\nimport \"example.com/mid\"\n\nfunc main() { mid.Do() }\n",
	})
	out, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: out.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	fetcher := &fakeModules{t: t, dirs: map[string]string{
		"example.com/mid@v1.0.0":  mid,
		"example.com/vuln@v1.3.0": writeModule(t, vuln), // not v1.1.0, which mid's go.mod asks for
	}}
	w := &reference.Worker{Pool: f.db.Reference, Fetcher: fetcher}
	for i := range 3 {
		fetchDependencies(t, f.db)
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatalf("worker pass %d: %v", i, err)
		}
	}
	fetcher.mu.Lock()
	calls := slices.Clone(fetcher.calls)
	fetcher.mu.Unlock()
	if !slices.Contains(calls, "example.com/vuln@v1.3.0 example.com/vuln/client") {
		t.Fatalf("vuln at the tenant's version, with the package mid names: %q", calls)
	}

	sel := codegraph.GraphRef{RepoID: testdb.RepoID("acme/platform/payments")}
	_, rep, err := f.graphs.Advisories(ctx, f.writer, sel, codegraph.AdvisoryInput{})
	if err != nil || len(rep.Matches) != 1 {
		t.Fatalf("matches: %+v %v", rep.Matches, err)
	}
	m := rep.Matches[0]
	if m.Level != codegraph.LevelReachable || m.Dep != "go:example.com/vuln" || m.Version != "v1.3.0" || m.Imports != 0 || m.Uses != 0 {
		t.Fatalf("match: %+v", m)
	}
	if len(m.Via) != 1 || m.Via[0].Dependency != "go:example.com/mid@v1.0.0" || m.Via[0].Provenance != codegraph.ProvenanceInferred {
		t.Errorf("via: %+v", m.Via)
	}
	if len(m.Reach) != 1 || m.Reach[0].Node != ".::main" || m.Reach[0].Target != ".::Do" || m.Reach[0].Direct {
		t.Errorf("reaching uses: %+v", m.Reach)
	}
}
