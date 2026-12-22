package security

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/auth"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
	"github.com/hyperspike/hagane/internal/codeboard/server"
)

// Adversarial tests of the portal's JSON API (api/openapi.yaml): CSRF on
// every change, bearer tokens that can only read, session lifecycle, graph
// row-level security, the boundary between the web UI and the server's
// other surfaces, and error bodies that name nothing hidden.

// TestPortalAPICSRFLeavesMemoryUnchanged: a valid session cookie is not
// enough to approve. Each missing or foreign credential is refused with the
// csrf code, and the memory's revision, state version and trust stay as
// they were, as read from the database and through the API.
func TestPortalAPICSRFLeavesMemoryUnchanged(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	prop := w.proposal("acme/platform/payments", w.agent, "Needs a real review")
	b := w.browser(url, w.paymentsMaint)
	other := w.browser(url, w.paymentsMaint) // same person, another session
	stranger := w.browser(url, w.nobody)
	before := w.memState(prop.ID)
	path := "/memories/" + prop.ID.String() + "/approve"
	body := map[string]any{"revision": prop.Revision, "state_version": prop.StateVersion, "note": "forged"}
	for name, hdr := range map[string][]string{
		"missing token": {"X-CSRF-Token", "-"},
		"wrong token":   {"X-CSRF-Token", strings.Repeat("A", 43)},
		"token of the same person's other session": {"X-CSRF-Token", other.csrf},
		"token of another person's session":        {"X-CSRF-Token", stranger.csrf},
		"token prefix":                             {"X-CSRF-Token", b.csrf[:len(b.csrf)-1]},
		"evil origin":                              {"Origin", "https://evil.example"},
		"origin with another port":                 {"Origin", strings.Replace(url, "127.0.0.1", "localhost", 1)},
		"cross-site fetch":                         {"Sec-Fetch-Site", "cross-site"},
		"same-site fetch":                          {"Sec-Fetch-Site", "same-site"},
	} {
		wantAPIError(t, name, b.api(http.MethodPost, path, body, hdr...), http.StatusForbidden, apigen.ErrorErrorCsrf)
	}
	// The other methods the API mounts are refused the same way.
	for _, m := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		wantAPIError(t, m+" without a token", b.api(m, path, body, "X-CSRF-Token", "-"), http.StatusForbidden, apigen.ErrorErrorCsrf)
	}
	if after := w.memState(prop.ID); after != before {
		t.Fatalf("a refused approval changed the memory: %v -> %v", before, after)
	}
	if p := b.memoryPage(prop.ID.String()); p.Memory.Trust != "unverified" || p.Memory.Revision != prop.Revision || p.Memory.StateVersion != prop.StateVersion {
		t.Fatalf("after refused approvals: trust=%s revision=%d state=%d", p.Memory.Trust, p.Memory.Revision, p.Memory.StateVersion)
	}
	// Same-origin requests (the browser's own Origin, or Sec-Fetch-Site:
	// same-origin) with the token are accepted.
	if res := b.action(path, body); res.Outcome != apigen.ActionResultOutcomeApproved {
		t.Fatalf("control: %+v", res)
	}
}

// bearerBrowser is a client that presents only a bearer token.
func bearerBrowser(t *testing.T, url, token string) (*pbrowser, []string) {
	return newPBrowser(t, url), []string{"Authorization", "Bearer " + token}
}

// TestPortalAPIBearerTokens: a personal access token reads through the API
// but can never change anything, even beside a valid session; a bad bearer
// token is refused and does not fall back to the cookie.
func TestPortalAPIBearerTokens(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	ctx := context.Background()
	scope := "acme/platform/payments"
	prop := w.proposal(scope, w.agent, "Bearer target")
	id := prop.ID.String()
	maintTok := w.token(w.paymentsMaint)

	t.Run("reads", func(t *testing.T) {
		b, auth := bearerBrowser(t, url, maintTok)
		r := b.apiGet("/session", auth...)
		s := decode[apigen.SessionInfo](t, r)
		if r.Status != 200 || s.AuthMethod != apigen.Bearer || s.Csrf != "" || s.SignInMethod != "" || s.Principal.Id != w.paymentsMaint.ID {
			t.Fatalf("bearer session: %d %+v", r.Status, s)
		}
		if r.has("csrf") {
			t.Error("a bearer session response mentions a CSRF token")
		}
		if len(r.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("a bearer read set cookies: %v", r.Header.Values("Set-Cookie"))
		}
		if p := decode[apigen.MemoryPage](t, b.apiGet("/memories/"+id, auth...)); p.Memory.Id != prop.ID {
			t.Errorf("bearer memory read: %+v", p.Memory.Id)
		}
		wantAPIError(t, "bearer read of a hidden scope", b.apiGet("/scope/memories?scope=acme/data", auth...), http.StatusNotFound, apigen.ErrorErrorNotFound)
	})

	t.Run("never writes, even beside a valid session", func(t *testing.T) {
		b := w.browser(url, w.paymentsMaint) // valid cookie and CSRF token
		bodies := map[string]any{
			"/memories/" + id + "/approve":                map[string]any{"revision": 1, "state_version": prop.StateVersion},
			"/memories/" + id + "/reject":                 map[string]any{"revision": 1, "state_version": prop.StateVersion, "note": "x"},
			"/memories/" + id + "/archive":                map[string]any{"state_version": prop.StateVersion},
			"/memories/" + id + "/supersede":              map[string]any{"revision": 1, "kind": "fact", "title": "x", "content": "x"},
			"/memories/" + id + "/promote":                map[string]any{"revision": 1, "consent": true},
			"/memories/" + id + "/override":               map[string]any{"revision": 1, "overridden": w.mem["acme"].ID.String()},
			"/promotions/" + uuid.NewString() + "/accept": map[string]any{},
			"/promotions/" + uuid.NewString() + "/reject": nil,
			"/promotions/" + uuid.NewString() + "/cancel": nil,
		}
		before := w.memState(prop.ID)
		for path, body := range bodies {
			for _, tok := range []string{maintTok, w.token(w.agent), "garbage"} {
				r := b.api(http.MethodPost, path, body, "Authorization", "Bearer "+tok)
				wantAPIError(t, "bearer POST "+path, r, http.StatusForbidden, apigen.ErrorErrorForbidden)
			}
		}
		if after := w.memState(prop.ID); after != before {
			t.Fatalf("a bearer write changed the memory: %v -> %v", before, after)
		}
		if got := w.get(w.owner, prop.ID); got.Trust == memory.TrustApproved {
			t.Fatal("a bearer approval made the memory approved")
		}
		// The session itself still works.
		if res := b.action("/memories/"+id+"/approve", bodies["/memories/"+id+"/approve"]); res.Outcome != apigen.ActionResultOutcomeApproved {
			t.Fatalf("session approve: %+v", res)
		}
	})

	t.Run("a bad bearer token does not fall back to the cookie", func(t *testing.T) {
		b := w.browser(url, w.owner)
		for name, h := range map[string]string{
			"unknown PAT":    "Bearer tmpat_" + strings.Repeat("x", 40),
			"garbage":        "Bearer not-a-token",
			"empty bearer":   "Bearer ",
			"no scheme":      maintTok,
			"basic scheme":   "Basic dXNlcjpwYXNz",
			"revoked":        "Bearer " + revokedToken(t, w, w.owner),
			"disabled owner": "Bearer " + disabledToken(t, w),
		} {
			r := b.apiGet("/session", "Authorization", h)
			wantAPIError(t, name, r, http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
			if r.has(w.owner.DisplayName) {
				t.Errorf("%s: the refused request answered as the cookie's owner", name)
			}
		}
		if s := b.loadSession(); s.AuthMethod != apigen.Session {
			t.Errorf("session after refused bearer reads: %+v", s)
		}
	})

	t.Run("a service principal's token reads but cannot sign in", func(t *testing.T) {
		gs := codegraph.NewService(w.db.App, w.svc)
		ingestSmallGraph(t, gs, w.agent, scope, "main", strings.Repeat("a", 40), nil)
		agentTok := w.token(w.agent)
		b, auth := bearerBrowser(t, url, agentTok)
		if s := decode[apigen.SessionInfo](t, b.apiGet("/session", auth...)); s.Principal.Kind != "service" || s.AuthMethod != apigen.Bearer {
			t.Errorf("service session: %+v", s)
		}
		if pg := decode[apigen.ScopePage](t, b.apiGet("/scope/memories?scope="+scope, auth...)); pg.Scope.Path != scope {
			t.Errorf("service scope page: %+v", pg.Scope)
		}
		list := decode[apigen.GraphList](t, b.apiGet("/graphs", auth...))
		if len(list.Scopes) != 1 || list.Scopes[0].Scope.Path != scope || len(list.Scopes[0].Graphs) != 1 {
			t.Errorf("service graph list: %+v", list.Scopes)
		}
		if r := b.apiGet("/graph/report?scope="+scope+"&repo=api", auth...); r.Status != 200 {
			t.Errorf("service graph report: %d %s", r.Status, r.Body)
		}
		wantAPIError(t, "service graph in another tenant", b.apiGet("/graph/report?scope=globex/vault", auth...), http.StatusNotFound, apigen.ErrorErrorNotFound)
		b.get(pbase + "/login")
		if r := b.post(pbase+"/login/token", url2("token", agentTok)); r.Status != http.StatusUnauthorized || len(r.Header.Values("Set-Cookie")) > 1 {
			t.Errorf("service principal signed in to the portal: %d %v", r.Status, r.Header.Values("Set-Cookie"))
		}
		wantAPIError(t, "service after refused sign-in", b.apiGet("/session"), http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
		var n int
		if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM portal_sessions WHERE principal_id = $1`, w.agent.ID).Scan(&n); err != nil || n != 0 {
			t.Errorf("service principal has %d portal sessions (%v)", n, err)
		}
	})
}

func revokedToken(t *testing.T, w *world, p memory.Principal) string {
	t.Helper()
	pats := auth.NewPATs(w.db.Admin)
	tok, err := pats.Issue(context.Background(), p.ID, "revoked", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := pats.Revoke(context.Background(), tok.ID); err != nil {
		t.Fatal(err)
	}
	return tok.Secret
}

func disabledToken(t *testing.T, w *world) string {
	t.Helper()
	p := w.member("Disabled reader", "acme", memory.RoleReader, false)
	tok := w.token(p)
	if _, err := w.db.Admin.Exec(context.Background(), `UPDATE principals SET disabled_at = now() WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	return tok
}

// TestPortalAPISessionLifecycle: expired, revoked and replaced sessions
// are refused by the API with unauthenticated (never a redirect), and a
// disabled principal's session is revoked on its first API call.
func TestPortalAPISessionLifecycle(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	ctx := context.Background()
	dead := func(t *testing.T, what string, b *pbrowser) {
		t.Helper()
		for _, path := range []string{"/session", "/scopes", "/scope/memories?scope=acme"} {
			r := b.apiGet(path)
			wantAPIError(t, what+" "+path, r, http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
			if r.Header.Get("Location") != "" {
				t.Errorf("%s: the API redirected", what)
			}
		}
		r := b.api(http.MethodPost, "/memories/"+w.mem["acme"].ID.String()+"/archive", map[string]any{"state_version": 1})
		wantAPIError(t, what+" POST", r, http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.db.Admin.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("idle", func(t *testing.T) {
		b := w.browser(url, w.owner)
		exec(`UPDATE portal_sessions SET last_seen_at = now() - interval '31 minutes' WHERE principal_id = $1`, w.owner.ID)
		dead(t, "idle", b)
	})
	t.Run("absolute", func(t *testing.T) {
		b := w.browser(url, w.owner)
		exec(`UPDATE portal_sessions SET expires_at = now() - interval '1 second' WHERE principal_id = $1`, w.owner.ID)
		dead(t, "absolute", b)
	})
	t.Run("revoked by logout", func(t *testing.T) {
		b := w.browser(url, w.owner)
		old := sessionCookie(b)
		if r := b.post(pbase+"/logout", nil); r.Status != http.StatusSeeOther {
			t.Fatalf("logout: %d", r.Status)
		}
		dead(t, "after logout", withCookie(t, url, old))
		dead(t, "the logged-out browser", b)
	})
	t.Run("rotated by a new sign-in", func(t *testing.T) {
		b := w.browser(url, w.owner)
		old, oldCSRF := sessionCookie(b), b.csrf
		b.login(w.token(w.owner))
		replay := withCookie(t, url, old)
		dead(t, "the replaced session", replay)
		// The old CSRF token does not work with the new session either.
		r := b.api(http.MethodPost, "/memories/"+w.mem["acme"].ID.String()+"/archive", map[string]any{"state_version": 1}, "X-CSRF-Token", oldCSRF)
		wantAPIError(t, "old CSRF token on the new session", r, http.StatusForbidden, apigen.ErrorErrorCsrf)
	})
	t.Run("disabled principal", func(t *testing.T) {
		p := w.member("Disabled later", "acme", memory.RoleReader, false)
		b := w.browser(url, p)
		exec(`UPDATE principals SET disabled_at = now() WHERE id = $1`, p.ID)
		r := b.apiGet("/session")
		wantAPIError(t, "disabled principal", r, http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
		var cleared bool
		for _, c := range r.Header.Values("Set-Cookie") {
			cleared = cleared || (strings.HasPrefix(c, "cb_portal=;") && strings.Contains(c, "Max-Age=0"))
		}
		if !cleared {
			t.Errorf("the session cookie was not cleared: %v", r.Header.Values("Set-Cookie"))
		}
		var live int
		if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) FROM portal_sessions WHERE principal_id = $1 AND revoked_at IS NULL`, p.ID).Scan(&live); err != nil || live != 0 {
			t.Errorf("%d live sessions after the first call (%v)", live, err)
		}
	})
}

// ingestSmallGraph writes a three-node graph: a file, Run and helper, with
// Run calling helper. extra adds functions (a different branch's changes).
func ingestSmallGraph(t *testing.T, gs *codegraph.Service, p memory.Principal, scope, ref, commit string, extra []string) {
	t.Helper()
	nodes := []codegraph.Node{{Key: "main.go", Kind: "file", Name: "main.go"},
		{Key: "main.go::Run", Kind: "function", Name: "Run", StartLine: 3, EndLine: 5},
		{Key: "main.go::helper", Kind: "function", Name: "helper", StartLine: 7, EndLine: 9}}
	edges := []codegraph.Edge{{Src: "main.go", Dst: "main.go::Run", Kind: "contains", Provenance: "extracted", Confidence: 100},
		{Src: "main.go", Dst: "main.go::helper", Kind: "contains", Provenance: "extracted", Confidence: 100},
		{Src: "main.go::Run", Dst: "main.go::helper", Kind: "calls", Provenance: "extracted", Confidence: 100, Line: 4}}
	for i, name := range extra {
		key := "main.go::" + name
		nodes = append(nodes, codegraph.Node{Key: key, Kind: "function", Name: name, StartLine: 20 + i, EndLine: 20 + i})
		edges = append(edges, codegraph.Edge{Src: "main.go", Dst: key, Kind: "contains", Provenance: "extracted", Confidence: 100},
			codegraph.Edge{Src: key, Dst: "main.go::helper", Kind: "calls", Provenance: "extracted", Confidence: 100, Line: 20 + i})
	}
	if _, err := gs.Ingest(context.Background(), p, codegraph.IngestInput{Scope: scope, Repo: "api", Ref: ref, Commit: commit, Full: true,
		Extractor: "codeboard/1", Files: []codegraph.File{{Path: "main.go", Language: "go", Nodes: nodes, Edges: edges}}}); err != nil {
		t.Fatalf("ingest %s@%s: %v", scope, ref, err)
	}
}

// TestPortalAPIGraphRLS: graphs follow scope access through every graph
// endpoint, and exports of a readable graph are well-formed attachments.
func TestPortalAPIGraphRLS(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gs := codegraph.NewService(w.db.App, w.svc)
	mine, theirs := "acme/platform/payments", "globex/vault"
	ingestSmallGraph(t, gs, w.paymentsWriter, mine, "main", strings.Repeat("a", 40), nil)
	ingestSmallGraph(t, gs, w.paymentsWriter, mine, "feature", strings.Repeat("b", 40), []string{"Added"})
	ingestSmallGraph(t, gs, w.globexOwner, theirs, "main", strings.Repeat("c", 40), nil)
	ingestSmallGraph(t, gs, w.globexOwner, theirs, "feature", strings.Repeat("d", 40), []string{"Secret"})
	if _, err := codegraph.NewMaintainer(w.db.Graph).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	url := w.servePortal(portalpkg.Config{})
	reader := w.browser(url, w.paymentsReader)

	q := func(scope string, kv ...string) string {
		return scopeQuery(scope, append([]string{"repo", "api"}, kv...)...)
	}
	endpoints := []string{
		"/graph/report?" + q("SCOPE", "ref", "main"),
		"/graph/report/markdown?" + q("SCOPE", "ref", "main"),
		"/graph/stats?" + q("SCOPE", "ref", "main"),
		"/graph/decisions?" + q("SCOPE", "ref", "main"),
		"/graph/advisories?" + q("SCOPE", "ref", "main"),
		"/graph/hubs?" + q("SCOPE", "ref", "main"),
		"/graph/communities?" + q("SCOPE", "ref", "main"),
		"/graph/communities/overview?" + q("SCOPE", "ref", "main"),
		"/graph/layout?" + q("SCOPE", "ref", "main"),
		"/graph/nodes?" + q("SCOPE", "ref", "main", "q", "helper"),
		"/graph/node?" + q("SCOPE", "ref", "main", "node", "main.go::Run"),
		"/graph/subgraph?" + q("SCOPE", "ref", "main", "node", "main.go::Run"),
		"/graph/path?" + q("SCOPE", "ref", "main", "from", "main.go::Run", "to", "main.go::helper"),
		"/graph/affected?" + q("SCOPE", "ref", "main", "node", "main.go::helper"),
		"/graph/cycles?" + q("SCOPE", "ref", "main"),
		"/graph/diff?" + q("SCOPE", "base", "main", "head", "feature"),
		"/graph/impact?" + q("SCOPE", "base", "main", "head", "feature"),
		"/graph/export?" + q("SCOPE", "ref", "main", "format", "json"),
		"/graph/export?" + q("SCOPE", "ref", "main", "format", "svg"),
		"/graph/export?" + q("SCOPE", "ref", "main", "format", "wiki"),
	}
	enc := func(s string) string { return strings.ReplaceAll(s, "/", "%2F") }
	for _, ep := range endpoints {
		own := reader.apiGet(strings.Replace(ep, "SCOPE", enc(mine), 1))
		if own.Status != http.StatusOK {
			t.Errorf("own graph %s: %d %s", ep, own.Status, clipBody(own.Body))
		}
		r := reader.apiGet(strings.Replace(ep, "SCOPE", enc(theirs), 1))
		wantAPIError(t, "other tenant's graph "+ep, r, http.StatusNotFound, apigen.ErrorErrorNotFound)
		if r.has("Secret") || r.has("vault") || r.has("globex") {
			t.Errorf("%s: the 404 names the hidden graph: %s", ep, r.Body)
		}
		if r.Header.Get("Content-Disposition") != "" {
			t.Errorf("%s: a refused export is an attachment", ep)
		}
		// Unknown and hidden graphs answer alike.
		ghost := reader.apiGet(strings.Replace(ep, "SCOPE", enc("acme/platform/payments/nope"), 1))
		if strip(ghost.Body) != strip(r.Body) {
			t.Errorf("%s: hidden %s differs from unknown %s", ep, r.Body, ghost.Body)
		}
	}
	// A sibling project in the same tenant sees nothing of payments' graph.
	sib := w.browser(url, w.billingWriter)
	for _, ep := range endpoints {
		wantAPIError(t, "sibling "+ep, sib.apiGet(strings.Replace(ep, "SCOPE", enc(mine), 1)), http.StatusNotFound, apigen.ErrorErrorNotFound)
	}
	// /graphs lists only readable graphs.
	list := decode[apigen.GraphList](t, reader.apiGet("/graphs"))
	if len(list.Scopes) != 1 || list.Scopes[0].Scope.Path != mine || len(list.Scopes[0].Graphs) != 2 {
		t.Errorf("graph list: %+v", list.Scopes)
	}
	if r := sib.apiGet("/graphs"); !strings.Contains(r.Body, `"scopes":[]`) {
		t.Errorf("sibling graph list: %s", r.Body)
	}
	if r := w.browser(url, w.globexOwner).apiGet("/graphs"); r.has("payments") || !r.has(theirs) {
		t.Errorf("other tenant's graph list: %s", r.Body)
	}

	// The whole-graph view draws the readable graph at its stored layout.
	lay := decode[struct {
		Layout codegraph.Layout `json:"layout"`
	}](t, reader.apiGet("/graph/layout?"+q(mine, "ref", "main")))
	if len(lay.Layout.Nodes) != 3 || lay.Layout.Total != 3 || len(lay.Layout.Edges) == 0 || len(lay.Layout.Communities) == 0 {
		t.Errorf("layout: %+v", lay.Layout)
	}
	for _, e := range lay.Layout.Edges {
		if e.S < 0 || e.S >= len(lay.Layout.Nodes) || e.T < 0 || e.T >= len(lay.Layout.Nodes) || e.K >= len(lay.Layout.Kinds) {
			t.Errorf("layout edge %+v out of range", e)
		}
	}

	// Exports of a readable graph.
	for format, want := range map[string]string{"json": "application/json", "graphml": "application/graphml+xml", "cypher": "text/plain",
		"obsidian": "application/zip", "svg": "image/svg+xml", "canvas": "application/json", "wiki": "application/zip"} {
		r := reader.apiGet("/graph/export?" + q(mine, "ref", "main", "format", format))
		if r.Status != http.StatusOK {
			t.Errorf("export %s: %d %s", format, r.Status, clipBody(r.Body))
			continue
		}
		if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != want {
			t.Errorf("export %s: Content-Type %q, want %s", format, r.Header.Get("Content-Type"), want)
		}
		disp, params, err := mime.ParseMediaType(r.Header.Get("Content-Disposition"))
		if err != nil || disp != "attachment" || !strings.HasPrefix(params["filename"], "api-main") || strings.ContainsAny(params["filename"], `/\`) {
			t.Errorf("export %s: Content-Disposition %q", format, r.Header.Get("Content-Disposition"))
		}
		switch format {
		case "json":
			var doc struct {
				Nodes []map[string]any `json:"nodes"`
				Links []map[string]any `json:"links"`
			}
			if err := json.Unmarshal([]byte(r.Body), &doc); err != nil || len(doc.Nodes) != 3 {
				t.Errorf("JSON export: %v, %d nodes, want 3", err, len(doc.Nodes))
			}
			for _, n := range doc.Nodes {
				if n["position"] == nil {
					t.Errorf("JSON export node %v has no position", n["id"])
				}
			}
		case "graphml":
			var doc struct {
				XMLName xml.Name
				Graph   struct {
					Nodes []struct {
						ID string `xml:"id,attr"`
					} `xml:"node"`
				} `xml:"graph"`
			}
			if err := xml.Unmarshal([]byte(r.Body), &doc); err != nil || doc.XMLName.Local != "graphml" || len(doc.Graph.Nodes) != 3 {
				t.Errorf("GraphML export: %v, root %q, %d nodes", err, doc.XMLName.Local, len(doc.Graph.Nodes))
			}
		case "cypher":
			if !strings.Contains(r.Body, "helper") {
				t.Errorf("Cypher export lacks the nodes")
			}
		case "obsidian", "wiki":
			zr, err := zip.NewReader(bytes.NewReader([]byte(r.Body)), int64(len(r.Body)))
			if err != nil || len(zr.File) == 0 {
				t.Errorf("%s export: %v", format, err)
				break
			}
			for _, f := range zr.File {
				if strings.HasPrefix(f.Name, "/") || strings.Contains(f.Name, "..") {
					t.Errorf("%s export entry %q escapes its folder", format, f.Name)
				}
			}
			if format == "wiki" && zr.File[0].Name != "wiki/index.md" {
				t.Errorf("wiki export starts with %q", zr.File[0].Name)
			}
		case "svg":
			var doc struct {
				XMLName xml.Name
				Circles []struct{} `xml:"g>circle"`
			}
			if err := xml.Unmarshal([]byte(r.Body), &doc); err != nil || doc.XMLName.Local != "svg" || len(doc.Circles) != 3 {
				t.Errorf("SVG export: %v, root %q, %d circles", err, doc.XMLName.Local, len(doc.Circles))
			}
		case "canvas":
			var doc struct {
				Nodes []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"nodes"`
			}
			if err := json.Unmarshal([]byte(r.Body), &doc); err != nil || len(doc.Nodes) != 2 || !strings.Contains(r.Body, "main.go") {
				t.Errorf("canvas export: %v, %+v", err, doc.Nodes)
			}
		}
		if strings.Contains(r.Body, "Secret") {
			t.Errorf("export %s contains the other tenant's graph", format)
		}
	}
	wantAPIError(t, "unknown export format", reader.apiGet("/graph/export?"+q(mine, "ref", "main", "format", "exe")), http.StatusBadRequest, apigen.ErrorErrorInvalid)
}

// TestPortalUIBoundaries: the web UI's index is served for client routes
// under the base path only, with its own CSP and only to a session; the
// API, sign-in pages and the server's other surfaces never fall back to it.
func TestPortalUIBoundaries(t *testing.T) {
	w := newWorld(t)
	for _, base := range []string{"/portal", "/"} {
		t.Run("base "+base, func(t *testing.T) {
			srv := httptest.NewServer(server.New(server.Options{Pool: w.db.App, Search: w.srch, RatePerSecond: -1, Logger: testLogger(),
				Portal: portalpkg.Config{BasePath: base, RatePerSecond: -1, LoginRatePerMinute: -1}}))
			t.Cleanup(srv.Close)
			prefix := strings.TrimRight(base, "/")
			signedIn := w.browserAt(srv.URL, base, w.owner)
			anon := newPBrowserAt(t, srv.URL, base)
			isIndex := func(r resp) bool { return r.has("__CODEBOARD") || r.has("<base href") }
			for _, path := range []string{"/rpc/x", "/rpc/codeboard.v1.GraphService/Ingest", "/mcp", "/oauth/x", "/.well-known/x", "/healthz",
				prefix + "/api/v1/nope", prefix + "/api/v1/", prefix + "/api/v1", prefix + "/api/v1/memories", prefix + "/login", prefix + "/logout",
				prefix + "/static/nope.js", prefix + "/assets/nope.js", prefix + "/account/link/corp", prefix + "/favicon.ico"} {
				for who, b := range map[string]*pbrowser{"signed in": signedIn, "anonymous": anon} {
					r := b.get(path)
					if isIndex(r) {
						t.Errorf("%s GET %s: %d serves the UI index", who, path, r.Status)
					}
					if strings.HasPrefix(path, prefix+"/api/v1/") && path != prefix+"/api/v1/" && r.Status != http.StatusUnauthorized && r.Status != http.StatusNotFound {
						t.Errorf("%s GET %s: %d", who, path, r.Status)
					}
				}
			}
			// The API's own 404 is JSON.
			r := signedIn.apiGet("/nope")
			wantAPIError(t, "unknown API path", r, http.StatusNotFound, apigen.ErrorErrorNotFound)
			// Other methods under the base are not the UI either.
			req, _ := http.NewRequest(http.MethodPost, srv.URL+prefix+"/m/x", strings.NewReader(""))
			if r := signedIn.do(req); isIndex(r) || r.Status != http.StatusNotFound {
				t.Errorf("POST client route: %d", r.Status)
			}

			id := w.mem["acme"].ID.String()
			for _, route := range []string{"/m/" + id, "/s/acme/platform", "/graph/x", "/"} {
				r := signedIn.get(prefix + route)
				if r.Status != http.StatusOK || !r.has(`<base href="`+prefix+`/">`) {
					t.Errorf("signed-in client route %s: %d", route, r.Status)
					continue
				}
				csp := r.Header.Get("Content-Security-Policy")
				for _, want := range []string{"default-src 'none'", "script-src 'self'", "base-uri 'self'", "frame-ancestors 'none'", "connect-src 'self'"} {
					if !strings.Contains(csp, want) {
						t.Errorf("client route %s CSP %q lacks %q", route, csp, want)
					}
				}
				if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
					t.Errorf("client route %s CSP %q allows inline or eval", route, csp)
				}
				if !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") || r.Header.Get("Cache-Control") != "no-cache" || r.Header.Get("X-Frame-Options") != "DENY" {
					t.Errorf("client route %s headers: %v", route, r.Header)
				}
				// Without a session: to sign-in, then back here.
				a := anon.get(prefix + route + "?tab=inherited")
				loc := a.Header.Get("Location")
				if a.Status != http.StatusSeeOther || !strings.HasPrefix(loc, prefix+"/login?next=") || isIndex(a) {
					t.Errorf("anonymous client route %s: %d %q", route, a.Status, loc)
				}
			}
			// A session cookie that is not live gets the sign-in redirect too.
			forged := newPBrowserAt(t, srv.URL, base)
			forged.c.Jar.SetCookies(mustURL(srv.URL+prefix+"/"), []*http.Cookie{{Name: "cb_portal", Value: "forged", Path: strings.TrimRight(base, "/") + "/"}})
			if r := forged.get(prefix + "/m/" + id); r.Status != http.StatusSeeOther || isIndex(r) {
				t.Errorf("forged cookie on a client route: %d", r.Status)
			}
		})
	}
}

// TestPortalAPIErrorsNameNothingHidden: whatever the caller puts in a
// request, a refusal never echoes a hidden scope's name or path, a hidden
// memory's title, or a hidden graph's contents.
func TestPortalAPIErrorsNameNothingHidden(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	secretScope, err := w.admin.CreateScope(ctx, uuid.Nil, "globex", "team", "skunkworks", "Skunkworks Codename Nightjar")
	if err != nil {
		t.Fatal(err)
	}
	w.grant(secretScope.Path, w.globexOwner, memory.RoleMaintainer, false)
	hidden, err := w.svc.Create(ctx, w.globexOwner, memory.CreateInput{Scope: secretScope.Path, Kind: "fact", Title: "Acquisition target is Initech", Content: "merger zebracorn"})
	if err != nil {
		t.Fatal(err)
	}
	gs := codegraph.NewService(w.db.App, w.svc)
	ingestSmallGraph(t, gs, w.globexOwner, secretScope.Path, "main", strings.Repeat("e", 40), []string{"NightjarLaunchCodes"})
	url := w.servePortal(portalpkg.Config{})
	b := w.browser(url, w.paymentsMaint)
	secrets := []string{"skunkworks", "Skunkworks", "Nightjar", "Initech", "Acquisition", secretScope.ID.String(), "globex"}
	id := hidden.ID.String()
	sp := secretScope.Path
	gets := []string{
		"/memories/" + id, "/memories/" + id + "?scope=" + sp, "/promotions/" + id,
		"/scope/memories?scope=" + sp, "/scope/memories?scope=" + secretScope.ID.String(), "/scope/review?scope=" + sp,
		"/scope/members?scope=" + sp, "/scope/audit?scope=" + sp, "/search?q=zebracorn&scope=" + sp,
		"/graph/report?scope=" + sp, "/graph/node?scope=" + sp + "&node=main.go::NightjarLaunchCodes",
		"/graph/nodes?scope=" + sp + "&q=Nightjar", "/graph/source?scope=" + sp + "&node=main.go::NightjarLaunchCodes",
		"/graph/diff?scope=" + sp + "&head=main", "/graph/impact?scope=" + sp + "&head=main",
		"/graph/export?scope=" + sp + "&format=json", "/graph/grep?scope=" + sp + "&pattern=Nightjar",
	}
	for _, path := range gets {
		r := b.apiGet(path)
		if r.Status != http.StatusNotFound {
			t.Errorf("GET %s: %d %s", path, r.Status, clipBody(r.Body))
		}
		e := apiErrorOf(t, r)
		for _, s := range secrets {
			// The caller's own request may contain the name; the body must not.
			if strings.Contains(e.Message, s) || strings.Contains(r.Body, s) {
				t.Errorf("GET %s: error body names %q: %s", path, s, r.Body)
			}
		}
		if len(e.Candidates) != 0 {
			t.Errorf("GET %s: error lists candidates", path)
		}
	}
	for _, action := range []string{"approve", "reject", "archive", "supersede", "promote", "override"} {
		r := b.api(http.MethodPost, "/memories/"+id+"/"+action, map[string]any{"revision": 1, "state_version": hidden.StateVersion, "note": "x",
			"consent": true, "kind": "fact", "title": "x", "content": "x", "overridden": w.mem["acme"].ID.String()})
		wantAPIError(t, "POST "+action, r, http.StatusNotFound, apigen.ErrorErrorNotFound)
		for _, s := range secrets {
			if r.has(s) {
				t.Errorf("POST %s: error body names %q", action, s)
			}
		}
	}
	// Dropping a hidden graph is refused as if it did not exist.
	r := b.api(http.MethodPost, "/graphs/drop", map[string]any{"scope": sp, "repo": "api"})
	wantAPIError(t, "POST /graphs/drop", r, http.StatusNotFound, apigen.ErrorErrorNotFound)
	for _, s := range secrets {
		if r.has(s) {
			t.Errorf("POST /graphs/drop: error body names %q", s)
		}
	}
	// So is turning on fetching a hidden repository's dependencies.
	r = b.api(http.MethodPost, "/graphs/fetch-dependencies", map[string]any{"scope": sp, "repo": "api", "fetch_dependencies": true})
	wantAPIError(t, "POST /graphs/fetch-dependencies", r, http.StatusNotFound, apigen.ErrorErrorNotFound)
	for _, s := range secrets {
		if r.has(s) {
			t.Errorf("POST /graphs/fetch-dependencies: error body names %q", s)
		}
	}
	// A visible scope where the caller lacks the role: 403 that names nothing.
	r = w.browser(url, w.paymentsReader).apiGet("/scope/audit?scope=acme/platform/payments")
	wantAPIError(t, "reader audit", r, http.StatusForbidden, apigen.ErrorErrorForbidden)
	if r.has("payments") || r.has(w.mem["acme/platform/payments"].Title) {
		t.Errorf("403 names the scope: %s", r.Body)
	}
	// Malformed input errors do not reflect it as markup.
	r = b.apiGet("/graph/hubs?scope=acme/platform/payments&limit=%3Cscript%3E")
	if r.Status != http.StatusBadRequest || strings.Contains(r.Body, "<script") {
		t.Errorf("bad parameter: %d %s", r.Status, r.Body)
	}
}
