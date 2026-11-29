package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/languages"
	"vouchersecurity.com/codeboard/internal/reference"
)

// TestAdvisories: OSV records imported from a bulk zip match a Go
// module's required version at the level each reaches: one naming a
// symbol that the tenant's call reaches through the dependency's own code
// is reachable, one naming none stays imported, and one fixed before the
// version does not match.
func TestAdvisories(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	tier, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies")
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
	} {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	res, err := reference.ImportAdvisories(ctx, f.db.Reference, tier, "go", bytes.NewReader(zb.Bytes()), int64(zb.Len()))
	if err != nil || res.Records != 3 {
		t.Fatalf("import: %+v %v", res, err)
	}
	// Importing again changes nothing (same modified times).
	if _, err := reference.ImportAdvisories(ctx, f.db.Reference, tier, "go", bytes.NewReader(zb.Bytes()), int64(zb.Len())); err != nil {
		t.Fatal(err)
	}

	lib := writeModule(t, map[string]string{
		"go.mod":         "module example.com/lib\n\ngo 1.21\n",
		"lib.go":         "package lib\n\nimport \"example.com/lib/parse\"\n\n// Run parses.\nfunc Run(s string) { parse.Parse(s) }\n\n// Safe does not.\nfunc Safe() {}\n",
		"parse/parse.go": "package parse\n\n// Parse parses.\nfunc Parse(s string) {}\n",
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
	if pass, err := w.RunOnce(ctx); err != nil || pass.Fetched != 1 {
		t.Fatalf("worker: %+v %v", pass, err)
	}

	sel := codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}
	// The tier holds only the package the uses name; the vulnerable one is
	// asked for, and the next pass fetches it.
	_, rep, err := f.graphs.Advisories(ctx, f.writer, sel, codegraph.AdvisoryInput{Advisory: "GO-2026-0001"})
	if err != nil || len(rep.Matches) != 1 || !rep.Matches[0].Pending || rep.Matches[0].Level != codegraph.LevelImported {
		t.Fatalf("before the package is fetched: %+v %v", rep.Matches, err)
	}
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
	if len(rep.Matches) != 2 {
		t.Errorf("matches %+v", rep.Matches)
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
