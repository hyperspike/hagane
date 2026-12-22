package security

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
)

func titleFor(path string) string { return "decision for " + path }

// TestPortalHierarchyVisibility signs in as each kind of person and opens
// every scope of the fixture tree through the API. A scope page exists only
// for scopes the person can read; it lists the scope's own memories and,
// separately, those of its ancestors, each marked inherited with its origin;
// no descendant's memory ever appears at a higher scope.
func TestPortalHierarchyVisibility(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	all := []string{"acme", "acme/platform", "acme/platform/payments", "acme/platform/billing", "acme/data", "acme/data/warehouse", "globex", "globex/vault"}
	ancestors := func(path string) []string {
		var out []string
		parts := strings.Split(path, "/")
		for i := 1; i < len(parts); i++ {
			out = append(out, strings.Join(parts[:i], "/"))
		}
		return out
	}
	cases := []struct {
		name     string
		who      memory.Principal
		readable []string // scopes whose page exists
		home     []string // scopes in the navigator
	}{
		{"cascading org admin", w.owner, all[:6], all[:6]},
		{"org-only member", w.orgOnly, []string{"acme"}, []string{"acme"}},
		{"team reader", w.teamReader, []string{"acme/platform"}, []string{"acme/platform"}},
		{"team maintainer", w.teamMaintainer, []string{"acme/platform"}, []string{"acme/platform"}},
		{"project reader", w.paymentsReader, []string{"acme/platform/payments"}, []string{"acme/platform/payments"}},
		{"project writer", w.paymentsWriter, []string{"acme/platform/payments"}, []string{"acme/platform/payments"}},
		{"project maintainer", w.paymentsMaint, []string{"acme/platform/payments"}, []string{"acme/platform/payments"}},
		{"sibling project writer", w.billingWriter, []string{"acme/platform/billing"}, []string{"acme/platform/billing"}},
		{"cascading member of sibling team", w.dataCascade, []string{"acme/data", "acme/data/warehouse"}, []string{"acme/data", "acme/data/warehouse"}},
		{"nobody", w.nobody, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := w.browser(url, c.who)
			home := b.apiGet("/scopes")
			tree := decode[apigen.ScopeTree](t, home)
			shown := []string{}
			for _, sc := range tree.Scopes {
				shown = append(shown, sc.Path)
			}
			slices.Sort(shown)
			want := append([]string{}, c.home...)
			slices.Sort(want)
			if !slices.Equal(shown, want) {
				t.Errorf("navigator shows %v, want %v", shown, want)
			}
			for _, name := range []string{"payments", "billing", "warehouse", "vault", "globex"} {
				if !strings.Contains(strings.Join(want, " "), name) && home.has(name) {
					t.Errorf("scope list mentions hidden scope %q", name)
				}
			}
			for _, sc := range all {
				r := b.apiGet("/scope/memories?" + scopeQuery(sc))
				if !slices.Contains(c.readable, sc) {
					wantAPIError(t, sc, r, http.StatusNotFound, apigen.ErrorErrorNotFound)
					continue
				}
				if r.Status != http.StatusOK {
					t.Errorf("%s: status %d, want 200", sc, r.Status)
					continue
				}
				pg := decode[apigen.ScopePage](t, r)
				if got := ownTitles(pg); !slices.Equal(got, []string{titleFor(sc)}) {
					t.Errorf("%s own memories %v, want only its own memory", sc, got)
				}
				for _, m := range pg.Own {
					if m.Inherited || m.OriginScope != sc {
						t.Errorf("%s: own memory %q marked inherited=%v from %q", sc, m.Title, m.Inherited, m.OriginScope)
					}
				}
				var wantInh []string
				for _, a := range ancestors(sc) {
					wantInh = append(wantInh, titleFor(a))
				}
				slices.Sort(wantInh)
				if got := inheritedTitles(pg); !slices.Equal(got, wantInh) {
					t.Errorf("%s inherited memories %v, want %v", sc, got, wantInh)
				}
				// Inherited memories are labeled: grouped by and marked with
				// the ancestor they come from.
				for _, g := range pg.Inherited {
					if !slices.Contains(ancestors(sc), g.Scope.Path) {
						t.Errorf("%s: inherited group for %q, which is not an ancestor", sc, g.Scope.Path)
					}
					for _, m := range g.Memories {
						if !m.Inherited || m.OriginScope != g.Scope.Path {
							t.Errorf("%s: inherited memory %q marked inherited=%v from %q", sc, m.Title, m.Inherited, m.OriginScope)
						}
					}
				}
				for _, other := range all {
					if strings.HasPrefix(other, sc+"/") && r.has(titleFor(other)) {
						t.Errorf("%s page shows descendant %s", sc, other)
					}
					if strings.HasPrefix(other, "globex") && strings.HasPrefix(sc, "acme") && r.has(other) {
						t.Errorf("%s page shows other tenant", sc)
					}
				}
			}
		})
	}
}

// noise is the per-response part of an Error body.
var noise = regexp.MustCompile(`"request_id":"[^"]*"`)

func strip(s string) string { return noise.ReplaceAllString(s, "") }

// TestPortal404IsIndistinguishable: a scope or memory the person cannot see
// answers exactly like one that does not exist, and like a malformed id.
func TestPortal404IsIndistinguishable(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	b := w.browser(url, w.paymentsReader)
	ghostScope := b.apiGet("/scope/memories?" + scopeQuery("acme/no-such-team"))
	wantAPIError(t, "nonexistent scope", ghostScope, http.StatusNotFound, apigen.ErrorErrorNotFound)
	for _, hidden := range []string{"acme/platform/billing", "acme/data", "globex", "globex/vault", "acme/no-such-team"} {
		for _, ep := range []string{"/scope/memories", "/scope/review", "/scope/members", "/scope/audit"} {
			r := b.apiGet(ep + "?" + scopeQuery(hidden))
			if r.Status != http.StatusNotFound || strip(r.Body) != strip(ghostScope.Body) {
				t.Errorf("%s %s: status %d %s, differs from a nonexistent scope %s", ep, hidden, r.Status, r.Body, ghostScope.Body)
			}
		}
	}
	ghostMem := b.apiGet("/memories/" + uuid.NewString())
	if ghostMem.Status != http.StatusNotFound || strip(ghostMem.Body) != strip(ghostScope.Body) {
		t.Errorf("unknown memory: %d %s", ghostMem.Status, ghostMem.Body)
	}
	for _, garbage := range []string{"not-a-uuid", "00000000-0000-0000-0000-00000000000g", url2Escape("../scopes")} {
		r := b.apiGet("/memories/" + garbage)
		if r.Status != http.StatusNotFound || strip(r.Body) != strip(ghostMem.Body) {
			t.Errorf("garbage id %q: %d %s, differs from unknown id", garbage, r.Status, r.Body)
		}
	}
	for _, hidden := range []string{"acme/platform/billing", "acme/data", "globex/vault"} {
		id := w.mem[hidden].ID.String()
		for _, path := range []string{"/memories/" + id, "/memories/" + id + "?" + scopeQuery("acme/platform/payments"), "/promotions/" + id} {
			r := b.apiGet(path)
			if r.Status != http.StatusNotFound || strip(r.Body) != strip(ghostMem.Body) {
				t.Errorf("hidden memory of %s (%s): status %d, differs from unknown id", hidden, path, r.Status)
			}
		}
	}
	// A visible scope with too little role is a plain 403 that names nothing.
	r := b.apiGet("/scope/review?" + scopeQuery("acme/platform/payments"))
	wantAPIError(t, "reader opening the review queue of its own scope", r, http.StatusForbidden, apigen.ErrorErrorForbidden)
	if r.has("payments") {
		t.Errorf("403 names the scope: %s", r.Body)
	}
	// Counts and search never reveal hidden memories.
	s := b.apiGet("/search?" + scopeQuery("acme/platform/payments", "q", "zebracorn"))
	for _, hidden := range []string{"billing", "warehouse", "vault", "acme/data"} {
		if s.has(hidden) {
			t.Errorf("search results mention hidden scope %q", hidden)
		}
	}
	if got := hitTitles(decode[apigen.SearchPage](t, s)); !slices.Equal(got, []string{titleFor("acme"), titleFor("acme/platform"), titleFor("acme/platform/payments")}) {
		t.Errorf("search found %v", got)
	}
}

func url2Escape(s string) string { return url.PathEscape(s) }

func TestPortalRemovedMemberLosesAccessOnNextRequest(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	b := w.browser(url, w.teamReader)
	b.scopePage("acme/platform")
	b.memoryPage(w.mem["acme/platform"].ID.String())
	if err := w.admin.RemoveMember(context.Background(), "acme/platform", w.teamReader.ID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/scope/memories?" + scopeQuery("acme/platform"), "/memories/" + w.mem["acme/platform"].ID.String(),
		"/search?" + scopeQuery("acme/platform", "q", "zebracorn")} {
		wantAPIError(t, path+" after removal", b.apiGet(path), http.StatusNotFound, apigen.ErrorErrorNotFound)
	}
	if tree := decode[apigen.ScopeTree](t, b.apiGet("/scopes")); len(tree.Scopes) != 0 {
		t.Errorf("scope list after removal: %+v", tree.Scopes)
	}
	// Search without a scope finds nothing either.
	if s := decode[apigen.SearchPage](t, b.apiGet("/search?q=zebracorn")); len(s.Results) != 0 || s.Scope != "" {
		t.Errorf("default search after removal: scope %q, %d results", s.Scope, len(s.Results))
	}
}

// mdTags is the closed set of formatted-text elements.
var mdTags = []string{"text", "p", "h3", "h4", "h5", "ul", "ol", "li", "blockquote", "pre", "code", "em", "strong", "hr", "br", "a", "image"}

// walkMd visits every node of a formatted-text tree.
func walkMd(nodes []apigen.MdNode, fn func(apigen.MdNode)) {
	for _, n := range nodes {
		fn(n)
		walkMd(n.Children, fn)
	}
}

// checkMdSafe asserts that a tree holds only allowed elements, that hostile
// markup survives only as text, and that the only href is a vetted one.
func checkMdSafe(t *testing.T, what string, nodes []apigen.MdNode) {
	t.Helper()
	walkMd(nodes, func(n apigen.MdNode) {
		tag := string(n.Tag)
		if !slices.Contains(mdTags, tag) {
			t.Errorf("%s: element %q is not in the closed set", what, tag)
		}
		if n.Href != "" {
			u, err := url.Parse(n.Href)
			if tag != "a" || err != nil || (u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "mailto") {
				t.Errorf("%s: %s carries href %q", what, tag, n.Href)
			}
			if strings.Contains(n.Href, "evil.example") {
				t.Errorf("%s: an image or hostile link became an href: %q", what, n.Href)
			}
		}
		if (strings.Contains(strings.ToLower(n.Text), "<script") || strings.Contains(strings.ToLower(n.Text), "<img")) && tag != "text" && tag != "code" {
			t.Errorf("%s: markup in a %s node: %q", what, tag, n.Text)
		}
		if tag == "image" && (n.Href != "" || len(n.Children) > 0) {
			t.Errorf("%s: an image carries a URL or children", what)
		}
	})
}

// TestPortalStoredXSS stores hostile text in every field the API returns
// and checks it only ever comes back as data: JSON strings (with <, > and &
// escaped), formatted text as a closed set of elements with hostile markup
// as text nodes, and links only with allowed schemes.
func TestPortalStoredXSS(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	evilScope, err := w.admin.CreateScope(ctx, uuid.Nil, "acme", "team", "evil", `<script>alert("scope")</script>`)
	if err != nil {
		t.Fatal(err)
	}
	w.grant("acme/evil", w.owner, memory.RoleMaintainer, false)
	payload := `<img src=x onerror=alert(1)><script>alert(2)</script> [click](javascript:alert(3)) [d](data:text/html;base64,AAAA) ![pic](https://evil.example/track.png) [ok](https://example.com/ok) <a href="javascript:alert(4)">x</a> ` + "`<b>`" +
		"\n\n[vb](vbscript:msgbox) [ws](JaVaScRiPt:alert(6)) [sp]( javascript:alert(7)) [tab](java\tscript:alert(8))"
	m, err := w.svc.Create(ctx, w.owner, memory.CreateInput{Scope: "acme/evil", Kind: "fact", Title: `<script>alert("title")</script>`,
		Content: payload, Rationale: payload, SourceURI: "https://example.com/a?x=<script>alert(5)</script>"})
	if err != nil {
		t.Fatal(err)
	}
	js, err := w.svc.Create(ctx, w.owner, memory.CreateInput{Scope: "acme/evil", Kind: "fact", Title: "unsafe source",
		Content: "alert source", SourceURI: "https://example.com/placeholder"})
	if err != nil {
		t.Fatal(err)
	}
	// The service accepts only http(s) sources; plant an older or imported
	// javascript: source directly to check the API's own defense.
	// memory_revisions is append-only, so the guard is lifted for this one
	// fixture write, in this test's own database.
	if _, err := w.db.Admin.Exec(ctx, `BEGIN;
		ALTER TABLE memory_revisions DISABLE TRIGGER USER;
		UPDATE memory_revisions SET source_uri = 'javascript:alert(9)' WHERE memory_id = '`+js.ID.String()+`';
		ALTER TABLE memory_revisions ENABLE TRIGGER USER;
		COMMIT`); err != nil {
		t.Fatal(err)
	}
	url := w.servePortal(portalpkg.Config{})
	b := w.browser(url, w.owner)
	pages := map[string]resp{
		"scopes":    b.apiGet("/scopes"),
		"scope":     b.apiGet("/scope/memories?" + scopeQuery(evilScope.Path)),
		"overrides": b.apiGet("/scope/memories?" + scopeQuery(evilScope.Path, "overridden", "true")),
		"memory":    b.apiGet("/memories/" + m.ID.String()),
		"unsafe":    b.apiGet("/memories/" + js.ID.String()),
		"queue":     b.apiGet("/scope/review?" + scopeQuery(evilScope.Path)),
		"search":    b.apiGet("/search?" + scopeQuery(evilScope.Path, "q", "alert", "mode", "fulltext")),
		"members":   b.apiGet("/scope/members?" + scopeQuery(evilScope.Path)),
		"audit":     b.apiGet("/scope/audit?" + scopeQuery(evilScope.Path)),
		"session":   b.apiGet("/session"),
	}
	bad := []string{"<script", "<img", "<a ", "<b>", `href="javascript`, `href="data:`}
	for name, r := range pages {
		if r.Status != 200 {
			t.Errorf("%s: status %d %s", name, r.Status, r.Body)
			continue
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("%s: Content-Type %q", name, ct)
		}
		low := strings.ToLower(r.Body)
		for _, s := range bad {
			if strings.Contains(low, s) {
				t.Errorf("%s: raw JSON contains %q", name, s)
			}
		}
		// The checks the harness makes on every response, stated here too.
		if csp := r.Header.Get("Content-Security-Policy"); csp != apiCSP || strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "script-src") {
			t.Errorf("%s: unexpected CSP %q", name, csp)
		}
		for h, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "same-origin"} {
			if r.Header.Get(h) != want {
				t.Errorf("%s: %s = %q", name, h, r.Header.Get(h))
			}
		}
	}
	// The hostile text comes back as the text it is.
	mp := decode[apigen.MemoryPage](t, pages["memory"])
	if mp.Memory.Title != `<script>alert("title")</script>` || mp.Memory.Content != payload {
		t.Errorf("hostile text was altered instead of kept as data: %q", mp.Memory.Title)
	}
	checkMdSafe(t, "memory content_tree", mp.Memory.ContentTree)
	var links []string
	var images []apigen.MdNode
	var texts strings.Builder
	walkMd(mp.Memory.ContentTree, func(n apigen.MdNode) {
		switch n.Tag {
		case "a":
			links = append(links, n.Href)
		case "image":
			images = append(images, n)
		case "text", "code":
			texts.WriteString(n.Text)
		}
	})
	if !slices.Equal(links, []string{"https://example.com/ok"}) {
		t.Errorf("links in the tree: %q, want only the safe one", links)
	}
	if len(images) != 1 || images[0].Text != "pic" {
		t.Errorf("images: %+v, want one placeholder with its alt text", images)
	}
	for _, s := range []string{"<script>alert(2)</script>", "<img src=x onerror=alert(1)>", `<a href="javascript:alert(4)">`, "<b>"} {
		if !strings.Contains(texts.String(), s) {
			t.Errorf("hostile markup %q is not kept as text", s)
		}
	}
	if mp.Memory.Source.Href != "" && !strings.HasPrefix(mp.Memory.Source.Href, "https://example.com/") {
		t.Errorf("source href %q", mp.Memory.Source.Href)
	}
	if up := decode[apigen.MemoryPage](t, pages["unsafe"]); up.Memory.Source.Href != "" || up.Memory.Source.Text != "javascript:alert(9)" {
		t.Errorf("unsafe source: %+v, want text only", up.Memory.Source)
	}
	sp := decode[apigen.ScopePage](t, pages["scope"])
	if len(sp.Own) != 2 {
		t.Fatalf("scope lists %d memories", len(sp.Own))
	}
	for _, c := range sp.Own {
		checkMdSafe(t, "scope excerpt of "+c.Title, c.Excerpt)
		if c.Title == "unsafe source" && c.Source.Href != "" {
			t.Errorf("card source href %q for a javascript: URI", c.Source.Href)
		}
	}
	if sp.Scope.Name != `<script>alert("scope")</script>` {
		t.Errorf("scope name altered: %q", sp.Scope.Name)
	}
	for _, h := range decode[apigen.SearchPage](t, pages["search"]).Results {
		checkMdSafe(t, "search excerpt of "+h.Title, h.Excerpt)
		if h.Title == "unsafe source" && h.Source.Href != "" {
			t.Errorf("search source href %q for a javascript: URI", h.Source.Href)
		}
	}
}

// TestPortalCSRF posts to every state-changing route with no token, a wrong
// token, another session's token, the token as a form field instead of the
// header, and a foreign origin. All are refused before anything happens.
func TestPortalCSRF(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	b := w.browser(url, w.owner)
	target := w.proposal("acme/platform/payments", w.agent, "CSRF target")
	id := target.ID.String()
	before := w.memState(target.ID)
	other := w.browser(url, w.nobody).csrf
	good := b.csrf
	body := map[string]any{"revision": 1, "state_version": target.StateVersion, "note": "x", "reason": "x", "consent": true, "promote": true,
		"kind": "fact", "title": "x", "content": "x", "overridden": w.mem["acme"].ID.String()}
	routes := []string{"/memories/" + id + "/approve", "/memories/" + id + "/reject", "/memories/" + id + "/archive", "/memories/" + id + "/supersede",
		"/memories/" + id + "/promote", "/memories/" + id + "/override",
		"/promotions/" + uuid.NewString() + "/accept", "/promotions/" + uuid.NewString() + "/reject", "/promotions/" + uuid.NewString() + "/cancel"}
	for _, route := range routes {
		for name, hdr := range map[string][]string{
			"no token":      {"X-CSRF-Token", "-"},
			"empty token":   {"X-CSRF-Token", ""},
			"wrong token":   {"X-CSRF-Token", "wrong"},
			"other session": {"X-CSRF-Token", other},
			"other origin":  {"Origin", "https://evil.example"},
			"null origin":   {"Origin", "null"},
			"cross-site":    {"Sec-Fetch-Site", "cross-site"},
			"same-site":     {"Sec-Fetch-Site", "same-site"},
		} {
			wantAPIError(t, "POST "+route+" ("+name+")", b.api(http.MethodPost, route, body, hdr...), http.StatusForbidden, apigen.ErrorErrorCsrf)
		}
		// The token in a form field, as the old pages sent it, is not enough.
		r := b.api(http.MethodPost, route, "csrf="+good, "X-CSRF-Token", "-", "Content-Type", "application/x-www-form-urlencoded")
		wantAPIError(t, "POST "+route+" (form field)", r, http.StatusForbidden, apigen.ErrorErrorCsrf)
	}
	if after := w.memState(target.ID); after != before {
		t.Errorf("rejected posts changed the memory: %v -> %v", before, after)
	}
	// The form routes.
	for _, route := range []string{"/logout", "/account/link/corp"} {
		for name, r := range map[string]resp{
			"no token":      b.post(pbase+route, url2("csrf", "-")),
			"wrong token":   b.post(pbase+route, url2("csrf", "wrong")),
			"other origin":  b.post(pbase+route, url2("csrf", good), "Origin", "https://evil.example"),
			"cross-site":    b.post(pbase+route, url2("csrf", good), "Sec-Fetch-Site", "cross-site"),
			"null origin":   b.post(pbase+route, url2("csrf", good), "Origin", "null"),
			"other session": b.post(pbase+route, url2("csrf", other)),
		} {
			if r.Status != http.StatusForbidden {
				t.Errorf("POST %s (%s): %d, want 403", route, name, r.Status)
			}
		}
	}
	// Still signed in: the rejected requests changed nothing.
	if s := b.loadSession(); s.Csrf != good {
		t.Errorf("session changed after rejected posts")
	}
	// Positive control: the same request with the token and no foreign
	// origin works.
	if res := b.action("/memories/"+id+"/approve", map[string]any{"revision": 1, "state_version": target.StateVersion}); res.Outcome != apigen.ActionResultOutcomeApproved {
		t.Errorf("control approve: %+v", res)
	}
	// Sign-in forms need their own token.
	anon := newPBrowser(t, url)
	anon.get(pbase + "/login")
	for _, route := range []string{"/login/token", "/login/sso/corp"} {
		for _, origin := range []string{"https://evil.example", "null"} {
			if r := anon.post(pbase+route, url2("token", w.token(w.owner)), "Origin", origin); r.Status != http.StatusForbidden {
				t.Errorf("sign-in POST %s from origin %s: %d", route, origin, r.Status)
			}
		}
	}
	for _, route := range []string{"/login/token", "/login/sso/corp"} {
		if r := anon.post(pbase+route, url2("csrf", "-", "token", w.token(w.owner))); r.Status != http.StatusForbidden {
			t.Errorf("anonymous POST %s without token: %d", route, r.Status)
		}
	}
}

func url2(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

// sessionCookie returns the browser's portal session cookie value.
func sessionCookie(b *pbrowser) string {
	for _, c := range b.c.Jar.Cookies(mustURL(b.base + b.pb + "/")) {
		if strings.Contains(c.Name, "cb_portal") && c.Name != "cb_portal_csrf" {
			return c.Value
		}
	}
	return ""
}

// withCookie is a fresh browser that presents the given session cookie.
func withCookie(t *testing.T, url, value string) *pbrowser {
	b := newPBrowser(t, url)
	b.c.Jar.SetCookies(mustURL(url+pbase+"/"), []*http.Cookie{{Name: "cb_portal", Value: value, Path: pbase}})
	return b
}

func TestPortalSessions(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	ctx := context.Background()
	unauth := func(t *testing.T, what string, b *pbrowser) {
		t.Helper()
		wantAPIError(t, what, b.apiGet("/session"), http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
		if r := b.get(pbase + "/s/acme"); r.Status != http.StatusSeeOther || !strings.HasPrefix(r.Header.Get("Location"), pbase+"/login") {
			t.Errorf("%s: client route answered %d %q, want a redirect to sign-in", what, r.Status, r.Header.Get("Location"))
		}
	}
	t.Run("unauthenticated requests are refused", func(t *testing.T) {
		b := newPBrowser(t, url)
		r := b.get(pbase + "/s/acme")
		if r.Status != http.StatusSeeOther || r.Header.Get("Location") != pbase+"/login?next=%2Fportal%2Fs%2Facme" {
			t.Errorf("got %d %q", r.Status, r.Header.Get("Location"))
		}
		for _, path := range []string{"/session", "/scopes", "/scope/memories?scope=acme", "/memories/" + w.mem["acme"].ID.String()} {
			wantAPIError(t, path, b.apiGet(path), http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
		}
		// API errors are never redirects to an HTML page.
		r = b.api(http.MethodPost, "/memories/"+w.mem["acme"].ID.String()+"/approve", map[string]any{"revision": 1, "state_version": 1})
		wantAPIError(t, "anonymous approve", r, http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
	})
	t.Run("a planted session id is not adopted (fixation)", func(t *testing.T) {
		planted := "attacker-chosen-session-id-0123456789"
		b := withCookie(t, url, planted)
		b.login(w.token(w.owner))
		got := sessionCookie(b)
		if got == "" || got == planted {
			t.Fatalf("session id after login = %q", got)
		}
		unauth(t, "planted id after login", withCookie(t, url, planted))
	})
	t.Run("logout invalidates the session on the server", func(t *testing.T) {
		b := w.browser(url, w.owner)
		old := sessionCookie(b)
		if r := b.post(pbase+"/logout", nil); r.Status != http.StatusSeeOther {
			t.Fatalf("logout: %d", r.Status)
		}
		unauth(t, "a copied cookie after logout", withCookie(t, url, old))
	})
	t.Run("signing in again rotates the session", func(t *testing.T) {
		b := w.browser(url, w.owner)
		old, oldCSRF := sessionCookie(b), b.csrf
		if r := b.login(w.token(w.owner)); r.Status != http.StatusSeeOther {
			t.Fatalf("second sign-in: %d", r.Status)
		}
		if s := b.loadSession(); sessionCookie(b) == old || s.Csrf == oldCSRF {
			t.Fatal("the session id or CSRF token did not change")
		}
		unauth(t, "the replaced cookie", withCookie(t, url, old))
	})
	t.Run("idle and absolute timeouts", func(t *testing.T) {
		b := w.browser(url, w.owner)
		if _, err := w.db.Admin.Exec(ctx, `UPDATE portal_sessions SET last_seen_at = now() - interval '2 hours'`); err != nil {
			t.Fatal(err)
		}
		unauth(t, "idle-expired session", b)
		b = w.browser(url, w.owner)
		if _, err := w.db.Admin.Exec(ctx, `UPDATE portal_sessions SET expires_at = now() - interval '1 minute'`); err != nil {
			t.Fatal(err)
		}
		unauth(t, "absolute-expired session", b)
	})
	t.Run("sessions stay with their person", func(t *testing.T) {
		a, c := w.browser(url, w.orgOnly), w.browser(url, w.dataCascade)
		wantAPIError(t, "org-only member reaching data", a.apiGet("/scope/memories?scope=acme/data"), http.StatusNotFound, apigen.ErrorErrorNotFound)
		c.scopePage("acme/data")
		if s := a.loadSession(); s.Principal.Id != w.orgOnly.ID {
			t.Errorf("session reports %s", s.Principal.DisplayName)
		}
		// Person C's CSRF token in person A's request is refused.
		if r := a.post(pbase+"/logout", url2("csrf", c.csrf)); r.Status != http.StatusForbidden {
			t.Errorf("another session's CSRF token accepted: %d", r.Status)
		}
		r := a.api(http.MethodPost, "/memories/"+w.mem["acme"].ID.String()+"/archive", map[string]any{"state_version": 1}, "X-CSRF-Token", c.csrf)
		wantAPIError(t, "another session's CSRF header", r, http.StatusForbidden, apigen.ErrorErrorCsrf)
	})
	t.Run("a disabled principal's session ends", func(t *testing.T) {
		p := w.principal("Soon disabled", "human")
		w.grant("acme", p, memory.RoleReader, false)
		b := w.browser(url, p)
		b.scopePage("acme")
		if _, err := w.db.Admin.Exec(ctx, `UPDATE principals SET disabled_at = now() WHERE id = $1`, p.ID); err != nil {
			t.Fatal(err)
		}
		old := sessionCookie(b)
		r := b.apiGet("/scope/memories?scope=acme")
		wantAPIError(t, "disabled principal", r, http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
		// The session itself was revoked, not only refused.
		var revoked bool
		if err := w.db.Admin.QueryRow(ctx, `SELECT count(*) = 0 FROM portal_sessions WHERE principal_id = $1 AND revoked_at IS NULL`, p.ID).Scan(&revoked); err != nil {
			t.Fatal(err)
		}
		if !revoked {
			t.Error("the disabled principal's session is still live")
		}
		if _, err := w.db.Admin.Exec(ctx, `UPDATE principals SET disabled_at = NULL WHERE id = $1`, p.ID); err != nil {
			t.Fatal(err)
		}
		unauth(t, "the old cookie after re-enabling", withCookie(t, url, old))
	})
	t.Run("bad tokens and cookie flags", func(t *testing.T) {
		b := newPBrowser(t, url)
		b.get(pbase + "/login")
		if r := b.post(pbase+"/login/token", url2("token", "tmpat_not-a-real-token")); r.Status != http.StatusUnauthorized {
			t.Errorf("bad token: %d", r.Status)
		}
		if r := b.post(pbase+"/login/token", url2("token", w.token(w.agent))); r.Status != http.StatusUnauthorized {
			t.Errorf("service principal signed in: %d", r.Status)
		}
		r := newPBrowser(t, url)
		r.get(pbase + "/login")
		resp := r.post(pbase+"/login/token", url2("token", w.token(w.owner)))
		var sawSession bool
		for _, c := range resp.Header.Values("Set-Cookie") {
			if strings.HasPrefix(c, "cb_portal=") {
				sawSession = true
				if !strings.Contains(c, "HttpOnly") || !strings.Contains(c, "SameSite=Lax") || !strings.Contains(c, "Path=/portal") {
					t.Errorf("session cookie flags: %s", c)
				}
			}
		}
		if !sawSession {
			t.Error("no session cookie set")
		}
		if strings.Contains(resp.Header.Get("Location"), "tmpat_") {
			t.Error("token appears in a URL")
		}
		// The CSRF token is in the session response only, never a cookie.
		s := r.loadSession()
		for _, c := range r.c.Jar.Cookies(mustURL(url + pbase + "/")) {
			if c.Value == s.Csrf {
				t.Errorf("the session CSRF token is stored in cookie %s", c.Name)
			}
		}
	})
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

// memState reads a memory's lifecycle columns as the database owner.
func (w *world) memState(id uuid.UUID) [4]string {
	w.t.Helper()
	var rev, ver int64
	var trust, status string
	if err := w.db.Admin.QueryRow(context.Background(), `SELECT current_revision, state_version, trust, status FROM memories WHERE id = $1`, id).
		Scan(&rev, &ver, &trust, &status); err != nil {
		w.t.Fatal(err)
	}
	return [4]string{intStr(rev), intStr(ver), trust, status}
}

// TestPortalEndpointsHierarchy is the portal counterpart of
// TestHierarchyIsolationThroughMCP: ten attacker positions try every API
// endpoint against every memory and scope. Whatever a position cannot read
// must answer 404 and mention nothing about it, and no action may change it.
func TestPortalEndpointsHierarchy(t *testing.T) {
	w := newWorld(t)
	url := w.servePortal(portalpkg.Config{})
	scopes := []string{"acme", "acme/platform", "acme/platform/payments", "acme/platform/billing", "acme/data", "acme/data/warehouse", "globex", "globex/vault"}
	readable := map[string][]string{
		"owner":          {"acme", "acme/platform", "acme/platform/payments", "acme/platform/billing", "acme/data", "acme/data/warehouse"},
		"orgOnly":        {"acme"},
		"teamReader":     {"acme", "acme/platform"},
		"teamMaintainer": {"acme", "acme/platform"},
		"paymentsReader": {"acme", "acme/platform", "acme/platform/payments"},
		"paymentsMaint":  {"acme", "acme/platform", "acme/platform/payments"},
		"billingWriter":  {"acme", "acme/platform", "acme/platform/billing"},
		"dataCascade":    {"acme", "acme/data", "acme/data/warehouse"},
		"globexOwner":    {"globex", "globex/vault"},
		"nobody":         nil,
	}
	people := map[string]memory.Principal{"owner": w.owner, "orgOnly": w.orgOnly, "teamReader": w.teamReader, "teamMaintainer": w.teamMaintainer,
		"paymentsReader": w.paymentsReader, "paymentsMaint": w.paymentsMaint, "billingWriter": w.billingWriter, "dataCascade": w.dataCascade,
		"globexOwner": w.globexOwner, "nobody": w.nobody}
	for name, who := range people {
		t.Run(name, func(t *testing.T) {
			b := w.browser(url, who)
			probes := 0
			for _, sc := range scopes {
				if slices.Contains(readable[name], sc) {
					continue
				}
				m, ok := w.mem[sc]
				if !ok { // globex holds no memory of its own in the fixture
					m = w.mem["globex/vault"]
				}
				before := w.memState(m.ID)
				id := m.ID.String()
				for _, get := range []string{"/memories/" + id, "/memories/" + id + "?" + scopeQuery(sc), "/scope/memories?" + scopeQuery(sc),
					"/scope/memories?" + scopeQuery(sc, "overridden", "true"), "/scope/review?" + scopeQuery(sc), "/scope/members?" + scopeQuery(sc),
					"/scope/audit?" + scopeQuery(sc), "/search?" + scopeQuery(sc, "q", "zebracorn"), "/promotions/" + id,
					"/graphs?" + scopeQuery(sc), "/graph/report?" + scopeQuery(sc)} {
					r := b.apiGet(get)
					probes++
					if strings.HasPrefix(get, "/graphs") {
						// Lists only what the viewer can read; never the hidden scope.
						if r.Status != http.StatusOK || r.has(`"`+sc+`"`) {
							t.Errorf("GET %s: %d, lists %s", get, r.Status, sc)
						}
						continue
					}
					wantAPIError(t, "GET "+get, r, http.StatusNotFound, apigen.ErrorErrorNotFound)
					if (ok && r.has(m.Title)) || r.has(sc) {
						t.Errorf("GET %s: the 404 mentions %q", get, sc)
					}
				}
				for post, body := range map[string]map[string]any{
					"approve":   {"revision": m.Revision, "state_version": m.StateVersion, "note": "x"},
					"reject":    {"revision": m.Revision, "state_version": m.StateVersion, "note": "x"},
					"archive":   {"state_version": m.StateVersion, "reason": "x"},
					"supersede": {"revision": m.Revision, "kind": "fact", "title": "x", "content": "x", "reason": "x"},
					"promote":   {"revision": m.Revision, "consent": true},
					"override":  {"revision": m.Revision, "overridden": w.mem["acme"].ID.String()},
				} {
					r := b.api(http.MethodPost, "/memories/"+id+"/"+post, body)
					probes++
					wantAPIError(t, "POST "+sc+"/"+post, r, http.StatusNotFound, apigen.ErrorErrorNotFound)
					if (ok && r.has(m.Title)) || r.has(sc) {
						t.Errorf("POST %s/%s: the 404 mentions %q", sc, post, sc)
					}
				}
				if after := w.memState(m.ID); after != before {
					t.Errorf("memory of %s changed by an attack: %v -> %v", sc, before, after)
				}
			}
			for _, post := range []string{"accept", "reject", "cancel"} {
				r := b.api(http.MethodPost, "/promotions/"+uuid.NewString()+"/"+post, map[string]any{})
				wantAPIError(t, "promotion "+post+" on an unknown request", r, http.StatusNotFound, apigen.ErrorErrorNotFound)
			}
			if name != "owner" && probes < 40 {
				t.Fatalf("only %d probes ran", probes)
			}
		})
	}
	// Positive control: the same endpoints answer where access exists.
	b := w.browser(url, w.paymentsMaint)
	for _, get := range []string{"/memories/" + w.mem["acme/platform/payments"].ID.String(), "/scope/memories?scope=acme/platform/payments",
		"/scope/review?scope=acme/platform/payments", "/scope/members?scope=acme/platform/payments", "/scope/audit?scope=acme/platform/payments"} {
		if r := b.apiGet(get); r.Status != 200 {
			t.Fatalf("control GET %s: %d %s", get, r.Status, r.Body)
		}
	}
}

// TestPortalRedirectTargets: ?next= can only lead inside the portal, also
// when the portal is mounted at the root.
func TestPortalRedirectTargets(t *testing.T) {
	w := newWorld(t)
	for _, base := range []string{"/", "/portal"} {
		url := w.servePortal(portalpkg.Config{BasePath: base})
		prefix := strings.TrimRight(base, "/")
		for _, next := range []string{"/\t/evil.example", "//evil.example", "/\\evil.example", "https://evil.example", "/x\r\nSet-Cookie: a=b", prefix + "/../mcp", "/\x01/evil.example"} {
			b := newPBrowserAt(t, url, base)
			b.get(prefix + "/login")
			r := b.post(prefix+"/login/token", url2("token", w.token(w.owner), "next", next))
			loc := r.Header.Get("Location")
			if r.Status != http.StatusSeeOther || loc != prefix+"/" {
				t.Errorf("base %q next %q: %d Location %q, want %q", base, next, r.Status, loc, prefix+"/")
			}
		}
		b := newPBrowserAt(t, url, base)
		b.get(prefix + "/login")
		if r := b.post(prefix+"/login/token", url2("token", w.token(w.owner), "next", prefix+"/s/acme?tab=inherited")); r.Header.Get("Location") != prefix+"/s/acme?tab=inherited" {
			t.Errorf("base %q: a legitimate next was rewritten to %q", base, r.Header.Get("Location"))
		}
		// The client route it leads to serves the UI to the new session.
		if r := b.get(prefix + "/s/acme?tab=inherited"); r.Status != http.StatusOK || !r.has(`<base href="`+prefix+`/">`) {
			t.Errorf("base %q: client route after sign-in: %d", base, r.Status)
		}
		if s := b.loadSession(); s.BasePath != prefix {
			t.Errorf("session base_path %q, want %q", s.BasePath, prefix)
		}
	}
}

func TestPortalConfigValidation(t *testing.T) {
	for _, bad := range []portalpkg.Config{{TokenSignIn: "disabled"}, {TokenSignIn: "false"}, {BasePath: "portal"}, {BasePath: "/a b"}} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	for _, ok := range []portalpkg.Config{{}, {TokenSignIn: "owner"}, {BasePath: "/"}, {BasePath: "/tm/portal", TokenSignIn: "off"}} {
		if err := ok.Validate(); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
}
