package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/sbom"
	"github.com/hyperspike/hagane/internal/server"
)

// TestGraphSBOM: a branch's dependencies, as CycloneDX or SPDX, an
// attachment that revalidates, for those who read the code.
func TestGraphSBOM(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, dave := h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	if r, err := bob.GetGraphSBOMWithResponse(ctx, "acme", "widgets", nil); err != nil || r.StatusCode() != 404 {
		t.Fatalf("no graph: %v %d", err, r.StatusCode())
	}
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	g := server.SampleGraph("main", tip, fixture.Now)
	g.SBOM = sbom.Doc{Commit: tip, Created: fixture.Now, Deps: []sbom.Dep{
		{Key: "dep:go:github.com/spf13/cobra", Ecosystem: "go", Name: "github.com/spf13/cobra", Direct: true, Versions: []string{"v1.8.1"}},
		{Key: "dep:go:github.com/spf13/pflag", Ecosystem: "go", Name: "github.com/spf13/pflag", Versions: []string{"v1.0.5"}},
	}, Edges: []sbom.Edge{{From: "dep:go:github.com/spf13/cobra", To: "dep:go:github.com/spf13/pflag"}}}
	h.srv.Graph.Put(fixture.RepoWidgets, "main", g)

	r, err := bob.GetGraphSBOMWithResponse(ctx, "acme", "widgets", nil)
	if err != nil || r.StatusCode() != 200 {
		t.Fatalf("cyclonedx: %v %d %s", err, r.StatusCode(), r.Body)
	}
	hd := r.HTTPResponse.Header
	if hd.Get("Content-Type") != "application/vnd.cyclonedx+json" ||
		hd.Get("Content-Disposition") != `attachment; filename=widgets-`+tip[:12]+`.cdx.json` {
		t.Fatalf("headers %v", hd)
	}
	var bom struct {
		Format     string `json:"bomFormat"`
		Metadata   struct{ Component struct{ Name, Version string } }
		Components []struct{ PURL string }
	}
	if err := json.Unmarshal(r.Body, &bom); err != nil || bom.Format != "CycloneDX" || bom.Metadata.Component.Name != "acme/widgets" ||
		bom.Metadata.Component.Version != tip || len(bom.Components) != 2 || bom.Components[0].PURL != "pkg:golang/github.com/spf13/cobra@v1.8.1" {
		t.Fatalf("bom %v %s", err, r.Body)
	}
	etag := hd.Get("ETag")
	again, _ := bob.GetGraphSBOMWithResponse(ctx, "acme", "widgets", &client.GetGraphSBOMParams{IfNoneMatch: &etag})
	if again.StatusCode() != http.StatusNotModified {
		t.Fatalf("revalidate: %d", again.StatusCode())
	}

	s, err := bob.GetGraphSBOMWithResponse(ctx, "acme", "widgets", &client.GetGraphSBOMParams{Format: ptr(client.GetGraphSBOMParamsFormatSpdx)})
	if err != nil || s.StatusCode() != 200 || s.HTTPResponse.Header.Get("Content-Type") != "application/spdx+json" ||
		!strings.Contains(string(s.Body), `"spdxVersion": "SPDX-2.3"`) || s.HTTPResponse.Header.Get("ETag") == etag {
		t.Fatalf("spdx: %v %d %s", err, s.StatusCode(), s.Body)
	}
	// dave reads no widgets.
	if r, err := dave.GetGraphSBOMWithResponse(ctx, "acme", "widgets", nil); err != nil || r.StatusCode() != 404 {
		t.Fatalf("dave: %v %d", err, r.StatusCode())
	}
}

// TestGraphVEX: the advisories matching a branch's dependencies, with their
// reachability, as CycloneDX or OpenVEX, for the repo's writers alone; only
// a reachable match is exploitable, and a pending one is audited.
func TestGraphVEX(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bob, dave := h.as(fixture.TokenBob), h.as(fixture.TokenDave)
	if r, err := bob.GetGraphVEXWithResponse(ctx, "acme", "widgets", nil); err != nil || r.StatusCode() != 404 {
		t.Fatalf("no graph: %v %d", err, r.StatusCode())
	}
	tip := h.srv.Git.Tip(fixture.RepoWidgets, "main")
	g := server.SampleGraph("main", tip, fixture.Now)
	g.SBOM = sbom.Doc{Commit: tip, Created: fixture.Now, Deps: []sbom.Dep{
		{Key: "dep:go:golang.org/x/net", Ecosystem: "go", Name: "golang.org/x/net", Direct: true, Versions: []string{"v0.61.0"}},
		{Key: "dep:go:github.com/go-jose/go-jose/v4", Ecosystem: "go", Name: "github.com/go-jose/go-jose/v4", Direct: true, Versions: []string{"v4.1.4"}},
	}}
	g.Advisories = api.GraphAdvisories{Matches: []api.GraphAdvisoryMatch{
		{Advisory: "GO-2026-6860", Aliases: []string{"CVE-2026-1111"}, Severity: "HIGH", Url: "https://osv.dev/vulnerability/GO-2026-6860",
			Dependency: "go:golang.org/x/net", Version: "v0.61.0", Fixed: "v0.62.0", Level: api.AdvisoryReachable,
			ReachingUses: []api.GraphAdvisoryReach{{Node: "func:main.go::serve"}}},
		{Advisory: "GHSA-aaaa-bbbb-cccc", Url: "https://osv.dev/vulnerability/GHSA-aaaa-bbbb-cccc", Dependency: "go:github.com/go-jose/go-jose/v4",
			Version: "v4.1.4", Level: api.AdvisoryPinned, Pending: true, WhyNotFurther: "no code in this graph imports or uses it"},
	}}
	h.srv.Graph.Put(fixture.RepoWidgets, "main", g)

	r, err := bob.GetGraphVEXWithResponse(ctx, "acme", "widgets", nil)
	if err != nil || r.StatusCode() != 200 {
		t.Fatalf("cyclonedx: %v %d %s", err, r.StatusCode(), r.Body)
	}
	if hd := r.HTTPResponse.Header; hd.Get("Content-Type") != "application/vnd.cyclonedx+json" ||
		hd.Get("Content-Disposition") != `attachment; filename=widgets-`+tip[:12]+`.vex.cdx.json` {
		t.Fatalf("headers %v", hd)
	}
	var bom struct {
		Components []struct{ PURL string }
		Vulns      []struct {
			ID       string
			Analysis struct{ State, Detail string }
			Affects  []struct{ Ref string }
		} `json:"vulnerabilities"`
	}
	if err := json.Unmarshal(r.Body, &bom); err != nil || len(bom.Components) != 2 || len(bom.Vulns) != 2 {
		t.Fatalf("bom %v %s", err, r.Body)
	}
	if v := bom.Vulns[1]; v.ID != "GO-2026-6860" || v.Analysis.State != "exploitable" || v.Affects[0].Ref != "pkg:golang/golang.org/x/net@v0.61.0" {
		t.Fatalf("reachable %+v", v)
	}
	if v := bom.Vulns[0]; v.Analysis.State != "in_triage" || !strings.Contains(v.Analysis.Detail, "Pinned") {
		t.Fatalf("pinned %+v", v)
	}
	if a := h.srv.Last(t); a.Event != "graph.dependency.requested" || a.Operation != "getGraphVEX" {
		t.Fatalf("audit %+v", a)
	}

	o, err := bob.GetGraphVEXWithResponse(ctx, "acme", "widgets", &client.GetGraphVEXParams{Format: ptr(client.GetGraphVEXParamsFormatOpenvex)})
	if err != nil || o.StatusCode() != 200 || !strings.Contains(string(o.Body), `"status": "affected"`) ||
		!strings.Contains(string(o.Body), `"status": "under_investigation"`) || !strings.Contains(string(o.Body), "https://openvex.dev/ns/v0.2.0") {
		t.Fatalf("openvex: %v %d %s", err, o.StatusCode(), o.Body)
	}

	// The public site's code is anyone's; its advisories are its writers'.
	stip := h.srv.Git.Tip(fixture.RepoSite, "main")
	sg := server.SampleGraph("main", stip, fixture.Now)
	sg.SBOM, sg.Advisories = g.SBOM, g.Advisories
	h.srv.Graph.Put(fixture.RepoSite, "main", sg)
	if r, err := dave.GetGraphSBOMWithResponse(ctx, "acme", "site", nil); err != nil || r.StatusCode() != 200 {
		t.Fatalf("dave sbom: %v %d", err, r.StatusCode())
	}
	if r, err := dave.GetGraphVEXWithResponse(ctx, "acme", "site", nil); err != nil || (r.StatusCode() != 403 && r.StatusCode() != 404) {
		t.Fatalf("dave vex: %v %d", err, r.StatusCode())
	}
}
