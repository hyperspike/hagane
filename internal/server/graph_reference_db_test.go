package server_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// fakeProxy serves Go modules from memory, as a proxy would, and records
// what was asked for.
type fakeProxy struct {
	t       *testing.T
	modules map[string]fstest.MapFS // module@version
	mu      sync.Mutex
	calls   []string
}

func (f *fakeProxy) Fetch(ctx context.Context, modPath, version string, packages []string, _ string) (*reference.GoModule, error) {
	f.mu.Lock()
	f.calls = append(f.calls, modPath+"@"+version)
	f.mu.Unlock()
	fsys, ok := f.modules[modPath+"@"+version]
	if !ok {
		f.t.Errorf("fetched %s@%s, which isn't to be fetched", modPath, version)
		return nil, reference.ErrNotFound
	}
	m := &reference.GoModule{Path: modPath, Version: version, Hash: "h1:test", Verified: reference.VerifiedSumDB}
	return m, reference.ExtractModule(ctx, fsys, m, packages)
}

// npmRegistry serves one package version as an npm registry would, and
// fails the test for anything else it's asked.
func npmRegistry(t *testing.T, name, version string, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for p, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: "package/" + p, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	sum := sha512.Sum512(buf.Bytes())
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + name + "/" + version:
			_, _ = w.Write([]byte(`{"name":"` + name + `","version":"` + version + `","dist":{"tarball":"` + srv.URL + "/" + name +
				"/-/" + name + "-" + version + `.tgz","integrity":"sha512-` + base64.StdEncoding.EncodeToString(sum[:]) + `"}}`))
		case "/" + name + "/-/" + name + "-" + version + ".tgz":
			_, _ = w.Write(buf.Bytes())
		default:
			t.Errorf("the npm registry was asked for %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestGraphDependencies: a repo whose admin turns fetching on has the
// public packages its code uses fetched into the reference tier, Go
// modules and npm packages here, and its graph's uses resolve into them.
// An org's private packages, in any ecosystem, and Hagane's own host are
// never fetched (S5, §3.2).
func TestGraphDependencies(t *testing.T) {
	cg, fs, d := servertest.GraphTestDB(t)
	var svc *graphsvc.Service
	s := servertest.NewWithGraph(t, func(git server.Git) server.Graph { svc = graphsvc.New(cg, fs, git); return svc })
	ts := httptest.NewServer(newConformance(t).wrap(server.New(s.Server)))
	t.Cleanup(ts.Close)
	h := &harness{t: t, srv: s, ts: ts}
	buildAll(t, h, svc)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	ctx := context.Background()
	if _, _, err := reference.InitTier(ctx, d.Operator); err != nil {
		t.Fatal(err)
	}

	// Off until an admin turns it on; a writer can't, nor an agent.
	g, err := bob.GetGraphSettingsWithResponse(ctx, "acme", "widgets")
	want(t, "settings", g, err, 200)
	if g.JSON200.FetchDependencies {
		t.Fatal("fetching is on by default")
	}
	on := true
	u, err := bob.UpdateGraphSettingsWithResponse(ctx, "acme", "widgets", client.UpdateGraphSettings{FetchDependencies: &on})
	want(t, "a writer turns fetching on", u, err, 403)
	u, err = h.as(fixture.TokenAgentBob).UpdateGraphSettingsWithResponse(ctx, "acme", "widgets", client.UpdateGraphSettings{FetchDependencies: &on})
	want(t, "an agent turns fetching on", u, err, 403)
	u, err = alice.UpdateGraphSettingsWithResponse(ctx, "acme", "widgets", client.UpdateGraphSettings{FetchDependencies: &on})
	want(t, "an admin turns fetching on", u, err, 200)
	if !u.JSON200.FetchDependencies {
		t.Fatalf("settings %+v", u.JSON200)
	}
	if a := h.srv.Last(t); a.Event != "graph.settings.updated" {
		t.Fatalf("audit %+v", a)
	}

	// The org's private modules: its owners set and read them.
	p, err := bob.UpdateOrgGraphSettingsWithResponse(ctx, "acme", client.OrgGraphSettings{PrivateModules: "example.com/acme/*"})
	want(t, "a member sets private modules", p, err, 403)
	p, err = alice.UpdateOrgGraphSettingsWithResponse(ctx, "acme", client.OrgGraphSettings{PrivateModules: "a b"})
	want(t, "a bad pattern", p, err, 400)
	p, err = alice.UpdateOrgGraphSettingsWithResponse(ctx, "acme", client.OrgGraphSettings{PrivateModules: " example.com/acme/*, @acme/*,"})
	want(t, "the owner sets private modules", p, err, 200)
	og, err := bob.GetOrgGraphSettingsWithResponse(ctx, "acme")
	want(t, "a member reads them", og, err, 403)
	og, err = alice.GetOrgGraphSettingsWithResponse(ctx, "acme")
	want(t, "the owner reads them", og, err, 200)
	if og.JSON200.PrivateModules != "example.com/acme/*,@acme/*" {
		t.Fatalf("private modules %q", og.JSON200.PrivateModules)
	}

	h.srv.Git.Push(fixture.RepoWidgets, "main", "deps", map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n\nrequire (\n\texample.com/dep v1.0.0\n\texample.com/acme/secret v1.0.0\n" +
			"\thagane.test/acme/lib v1.0.0\n)\n",
		"main.go": "package main\n\nimport (\n\t\"example.com/acme/secret\"\n\t\"example.com/dep\"\n\t\"hagane.test/acme/lib\"\n)\n\n" +
			"func main() {\n\tdep.Do()\n\tsecret.Do()\n\tlib.Do()\n}\n",
	})
	buildAll(t, h, svc)
	proxy := &fakeProxy{t: t, modules: map[string]fstest.MapFS{"example.com/dep@v1.0.0": {
		"go.mod": {Data: []byte("module example.com/dep\n\ngo 1.21\n")},
		"dep.go": {Data: []byte("package dep\n\n// Do does it.\nfunc Do() {}\n")},
	}}}
	w := &reference.Worker{Pool: d.Reference, Fetcher: proxy, Private: "hagane.test"}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(proxy.calls, []string{"example.com/dep@v1.0.0"}) {
		t.Fatalf("fetched %v", proxy.calls)
	}

	f, err := bob.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Q: "main"})
	want(t, "find main", f, err, 200)
	i := slices.IndexFunc(f.JSON200.Nodes, func(n client.GraphNode) bool { return n.Kind == "function" && n.Name == "main" })
	if i < 0 {
		t.Fatalf("no main: %+v", f.JSON200.Nodes)
	}
	n, err := bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", f.JSON200.Nodes[i].Key, nil)
	want(t, "main", n, err, 200)
	var uses []string
	for _, u := range val(n.JSON200.ExternalUses) {
		to := ""
		if u.Resolved != nil {
			to = u.Resolved.Key
		}
		uses = append(uses, u.Dependency+" "+u.Target+" -> "+to)
	}
	slices.Sort(uses)
	if len(uses) != 3 || !strings.HasPrefix(uses[1], "go:example.com/dep@v1.0.0 .::Do -> ") || strings.HasSuffix(uses[1], "-> ") ||
		!strings.HasSuffix(uses[0], "-> ") || !strings.HasSuffix(uses[2], "-> ") {
		t.Fatalf("external uses: %q", uses)
	}

	// npm: the lockfile pins the versions, the real fetcher reads them from
	// a registry (on loopback, so the egress client allows private
	// addresses here), and @acme/secret, private to the org, is never asked
	// for.
	reg := npmRegistry(t, "tinyui", "1.2.0", map[string]string{
		"package.json": `{"name": "tinyui", "version": "1.2.0", "types": "index.d.ts"}`,
		"index.d.ts":   "export * from './button';\n",
		"button.d.ts":  "/** A button. */\nexport declare class Button {\n  click(): void;\n}\n",
	})
	h.srv.Git.Push(fixture.RepoWidgets, "main", "npm deps", map[string]string{
		"package.json": `{"name": "w", "dependencies": {"tinyui": "^1.0.0", "@acme/secret": "^1.0.0"}}`,
		"package-lock.json": `{"lockfileVersion": 3, "packages": {"": {"name": "w"},
  "node_modules/tinyui": {"version": "1.2.0", "resolved": "https://registry.npmjs.org/tinyui/-/tinyui-1.2.0.tgz", "integrity": "sha512-x"},
  "node_modules/@acme/secret": {"version": "1.0.0", "resolved": "https://registry.npmjs.org/@acme/secret/-/secret-1.0.0.tgz", "integrity": "sha512-x"}}}`,
		"src/app.ts": "import { Button } from \"tinyui\";\nimport { hush } from \"@acme/secret\";\n\n" +
			"export function run() {\n  new Button().click();\n  hush();\n}\n",
	})
	buildAll(t, h, svc)
	w.Packages = map[string]reference.PackageFetcher{reference.EcosystemNPM: &reference.NPMFetcher{Registry: reg, HTTP: egress.Client(true, 0)}}
	pass, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pass.Private == 0 {
		t.Errorf("@acme/secret wasn't skipped as private: %+v", pass)
	}
	f, err = bob.FindGraphNodesWithResponse(ctx, "acme", "widgets", &client.FindGraphNodesParams{Q: "run"})
	want(t, "find run", f, err, 200)
	i = slices.IndexFunc(f.JSON200.Nodes, func(n client.GraphNode) bool { return n.Kind == "function" && n.Name == "run" })
	if i < 0 {
		t.Fatalf("no run: %+v", f.JSON200.Nodes)
	}
	n, err = bob.GetGraphNodeWithResponse(ctx, "acme", "widgets", f.JSON200.Nodes[i].Key, nil)
	want(t, "run", n, err, 200)
	got := map[string]string{}
	for _, u := range val(n.JSON200.ExternalUses) {
		to := ""
		if u.Resolved != nil {
			to = u.Resolved.Key
		}
		got[u.Dependency+" "+u.Target] = to
	}
	if got["npm:tinyui@1.2.0 .::Button"] != "button.d.ts::Button" {
		t.Errorf("npm uses: %v", got)
	}
	for k, to := range got {
		if strings.Contains(k, "@acme/secret") && to != "" {
			t.Errorf("a private package resolved: %s -> %s", k, to)
		}
	}
}

// TestGraphDependenciesEgress: the reference worker's fetches go through
// the egress client, which refuses a registry on a private address.
func TestGraphDependenciesEgress(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the fetch reached a loopback registry")
	}))
	t.Cleanup(proxy.Close)
	cfg, err := reference.ConfigFrom(func(k string) (string, bool) {
		switch k {
		case "CODEBOARD_REFERENCE_REGISTRIES":
			return "go=" + proxy.URL, true
		case "CODEBOARD_REFERENCE_GOSUMDB":
			return "off", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTP = egress.Client(false, 0)
	f, err := reference.NewGoFetcher(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Fetch(context.Background(), "example.com/dep", "v1.0.0", []string{"example.com/dep"}, ""); err == nil ||
		!strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("fetch: %v", err)
	}
}
