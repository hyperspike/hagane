package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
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

	s, err := bob.GetGraphSBOMWithResponse(ctx, "acme", "widgets", &client.GetGraphSBOMParams{Format: ptr(client.Spdx)})
	if err != nil || s.StatusCode() != 200 || s.HTTPResponse.Header.Get("Content-Type") != "application/spdx+json" ||
		!strings.Contains(string(s.Body), `"spdxVersion": "SPDX-2.3"`) || s.HTTPResponse.Header.Get("ETag") == etag {
		t.Fatalf("spdx: %v %d %s", err, s.StatusCode(), s.Body)
	}
	// dave reads no widgets.
	if r, err := dave.GetGraphSBOMWithResponse(ctx, "acme", "widgets", nil); err != nil || r.StatusCode() != 404 {
		t.Fatalf("dave: %v %d", err, r.StatusCode())
	}
}
