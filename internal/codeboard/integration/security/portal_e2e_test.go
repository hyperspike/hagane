package security

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// TestPortalBrowserEndToEnd drives the portal in real Chromium with
// Playwright (e2e/). It signs in, navigates down the tree, sees inherited
// memories, searches, opens history, approves a proposal, checks that the
// browser enforces the CSP, and then verifies the approval through MCP and
// the audit log. Set CODEBOARD_E2E=1 (make test-e2e); it needs
// `npm ci && npx playwright install chromium` in e2e/ first.
func TestPortalBrowserEndToEnd(t *testing.T) {
	if os.Getenv("CODEBOARD_E2E") == "" {
		t.Skip("set CODEBOARD_E2E=1 to run the Playwright browser tests (make test-e2e)")
	}
	dir, err := filepath.Abs("../../e2e")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules")); err != nil {
		t.Fatalf("e2e dependencies are not installed (cd e2e && npm ci && npx playwright install chromium): %v", err)
	}
	w := newWorld(t)
	ctx := context.Background()
	scope := "acme/platform/payments"
	prop := w.proposal(scope, w.agent, "Use idempotency keys")
	evil, err := w.svc.Create(ctx, w.owner, memory.CreateInput{Scope: "acme", Kind: "fact", Title: `<script>alert("t")</script>`,
		Content: `<img src=x onerror=alert(1)> [click](javascript:alert(2)) ![p](https://evil.example/x.png)`})
	if err != nil {
		t.Fatal(err)
	}
	// A small graph on main and a feature branch, for the graph pages.
	gs := codegraph.NewService(w.db.App, w.svc)
	ingestSmallGraph(t, gs, w.paymentsWriter, scope, "main", strings.Repeat("a", 40), nil)
	ingestSmallGraph(t, gs, w.paymentsWriter, scope, "feature", strings.Repeat("b", 40), []string{"Added"})
	seedAdvisories(t, w, gs, scope)
	if _, err := codegraph.NewMaintainer(w.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// The maintainer opens the XSS memory at the organization, where they only read.
	url, _ := w.servePortalLive(portalpkg.Config{})
	// Signals to the maintainer's agent while the browser runs (activity.spec.ts).
	agentHandle, activitySecret := w.activityTraffic(time.Second)
	cmd := exec.Command("npx", "playwright", "test")
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Env = append(os.Environ(), "PORTAL_URL="+url, "TOKEN_READER="+w.token(w.paymentsReader), "TOKEN_MAINT="+w.token(w.paymentsMaint),
		"HIDDEN_ID="+w.mem["acme/platform/billing"].ID.String(), "XSS_ID="+evil.ID.String(),
		"AGENT_HANDLE="+agentHandle, "ACTIVITY_SECRET="+activitySecret)
	err = cmd.Run()
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatalf("playwright: %v", err)
	}
	got := w.get(w.owner, prop.ID)
	if got.Trust != memory.TrustApproved {
		t.Fatalf("proposal trust = %s after the browser approval", got.Trust)
	}
	cs := connect(t, w.serve(), w.token(w.paymentsReader))
	res, isErr := call(t, cs, "memory_get", map[string]any{"id": prop.ID.String()})
	if isErr || !strings.Contains(strings.ToLower(jsonString(res)), "approved") {
		t.Errorf("MCP does not show the approval: %v", res)
	}
	entries, err := w.svc.AuditLog(ctx, portal(w.paymentsMaint), scope, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Action == "memory.approve" && e.TargetID == prop.ID.String() {
			return
		}
	}
	t.Error("no memory.approve audit event")
}

// seedAdvisories ingests a repository "app" whose code imports one Go
// module and whose go.mod also requires another, and imports an OSV
// record affecting each, for the advisories page (advisories.spec.ts).
func seedAdvisories(t *testing.T, w *world, gs *codegraph.Service, scope string) {
	t.Helper()
	ctx := context.Background()
	tier, _, err := reference.InitTier(ctx, w.db.Operator, "public-deps", "Public dependencies")
	if err != nil {
		t.Fatal(err)
	}
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for name, body := range map[string]string{
		"GHSA-aaaa-bbbb-cccc.json": `{"id":"GHSA-aaaa-bbbb-cccc","modified":"2026-11-02T00:00:00Z","aliases":["CVE-2026-2222"],
 "summary":"Token parsing accepts <script>alert(1)</script> unsigned tokens",
 "affected":[{"package":{"ecosystem":"Go","name":"example.com/jose"},"ranges":[{"type":"SEMVER","events":[{"introduced":"1.0.0"},{"fixed":"1.5.0"}]}]}],
 "database_specific":{"severity":"HIGH"}}`,
		"GO-2026-0099.json": `{"id":"GO-2026-0099","modified":"2026-11-03T00:00:00Z","summary":"Quadratic parsing",
 "affected":[{"package":{"ecosystem":"Go","name":"example.com/net"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"0.62.0"}]}],
 "ecosystem_specific":{"imports":[{"path":"example.com/net/html","symbols":["Parse","Render"]},{"path":"example.com/net/http2","symbols":["Transport.RoundTrip"]}]}}]}`,
	} {
		f, _ := zw.Create(name)
		_, _ = f.Write([]byte(body))
	}
	_ = zw.Close()
	if _, err := reference.ImportAdvisories(ctx, w.db.Reference, tier, "go", bytes.NewReader(zb.Bytes()), int64(zb.Len())); err != nil {
		t.Fatal(err)
	}
	dep := func(name, version string) codegraph.Node {
		return codegraph.Node{Key: "dep:go:" + name, Kind: "dependency", Name: name, QualifiedName: name,
			Attrs: map[string]any{"ecosystem": "go", "name": name, "direct": true, "declared": map[string]any{"go.mod": version}}}
	}
	files := []codegraph.File{
		{Path: "main.go", Language: "go", Nodes: []codegraph.Node{{Key: "main.go", Kind: "file", Name: "main.go"},
			{Key: "main.go::main", Kind: "function", Name: "main", StartLine: 5, EndLine: 7}},
			Edges: []codegraph.Edge{{Src: "main.go", Dst: "main.go::main", Kind: "contains", Provenance: "extracted", Confidence: 100},
				{Src: "main.go", Dst: "dep:go:example.com/jose", Kind: "imports", Provenance: "extracted", Confidence: 100, Line: 3}},
			ExternalRefs: []codegraph.ExternalRef{{Src: "main.go::main", Kind: "calls", Ecosystem: "go", Package: "example.com/jose",
				Version: "v1.4.1", Target: ".::Sign", Line: 6}}},
		{Path: ".codeboard/dependencies", Nodes: []codegraph.Node{dep("example.com/jose", "v1.4.1"), dep("example.com/net", "v0.61.0")}},
	}
	if _, err := gs.Ingest(ctx, w.paymentsWriter, codegraph.IngestInput{Scope: scope, Repo: "app", Ref: "deps", Commit: strings.Repeat("e", 40),
		Full: true, Extractor: "codeboard/1", Files: files}); err != nil {
		t.Fatalf("ingest app: %v", err)
	}
}

