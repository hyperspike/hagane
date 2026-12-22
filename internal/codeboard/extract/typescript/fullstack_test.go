package typescript

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/web"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

// TestFullStack: client requests reach Go routes and OpenAPI operations,
// vue-router routes link to their components, and navigations to routes.
func TestFullStack(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/fullstack", golang.Extractor{}, Extractor{}, web.Extractor{}, yaml.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		api    = "web/src/api.ts::"
		router = "web/src/router.ts::"
		views  = "web/src/views/"
	)
	g.WantNodes(t, map[string]string{
		"server::route:GET /api/items/{id}": "route",
		"server::route:POST /api/items":     "route",
		"server::route:GET /api/health":     "route",
		"server::route:/static/":            "route",
		router + "/":                        "route",
		router + "/items":                   "route",
		router + "/items/:id":               "route",
		router + "/:pathMatch(.*)*":         "route",
	})
	g.WantEdges(t, map[string]string{
		// Go: the registering function and the handlers.
		"server::Routes -references-> server::route:GET /api/items/{id}":      ex,
		"server::route:GET /api/items/{id} -references-> server::server.item": ex,
		"server::route:POST /api/items -references-> server::server.create":   ex,
		"server::route:GET /api/health -references-> server::health":          ex,
		// Requests: a template literal, a method option, an axios verb, an
		// instance with a computed base and a query, and a subtree route.
		api + "getItem -calls-> server::route:GET /api/items/{id}":              inf,
		api + "addItem -calls-> server::route:POST /api/items":                  inf,
		api + "health -calls-> server::route:GET /api/health":                   inf,
		api + "order -calls-> api/openapi.yaml::/paths/~1api~1orders~1{id}/get": inf,
		api + "asset -calls-> server::route:/static/":                           inf,
		// Routes: components, a lazy import and nesting.
		router + "/ -references-> " + views + "Home.vue::Home":                  ex,
		router + "/items -references-> " + views + "Items.vue::Items":           ex,
		router + "/items -contains-> " + router + "/items/:id":                  ex,
		router + "/items/:id -references-> " + views + "ItemView.vue::ItemView": ex,
		// Navigations: a path, a template link and a named route.
		views + "Items.vue::open -references-> " + router + "/items/:id":  inf,
		views + "Items.vue::Items -references-> " + router + "/":          inf,
		views + "Items.vue::Items -references-> " + router + "/items/:id": ex,
	})
	// A request no server route matches gives no edge; the POST does not
	// match the GET route.
	for k := range g.Edges {
		if len(k) > len(api+"missing") && k[:len(api+"missing")] == api+"missing" {
			t.Errorf("unexpected edge %s", k)
		}
	}
	g.NoEdges(t, api+"addItem -calls-> server::route:GET /api/items/{id}")

	// Route prefixes: Gitea-style groups (a literal and a named closure),
	// a closure called inside a group, Combo and Methods, chi's Route, gin
	// router variables and a mounted router.
	g.WantNodes(t, map[string]string{
		"server::route:GET /{owner}/{repo}":                            "route",
		"server::route:GET /{owner}/{repo}/labels":                     "route",
		"server::route:POST /{owner}/{repo}/labels":                    "route",
		"server::route:GET /{owner}/{repo}/topics":                     "route",
		"server::route:POST /{owner}/{repo}/topics":                    "route",
		"server::route:POST /{owner}/{repo}/settings":                  "route",
		"server::route:GET /{owner}/{repo}/{type:issues}/posters":      "route",
		"server::route:GET /{owner}/{repo}/{type:issues}/{index}/info": "route",
		"server::route:GET /admin/stats":                               "route",
		"server::route:GET /api/v1/users/:id":                          "route",
		"server/api::route:GET /api/v2/version":                        "route",
	})
	const issues = "web/src/issues.ts::"
	g.WantEdges(t, map[string]string{
		"server::route:GET /{owner}/{repo}/labels -references-> server::list":  ex,
		"server::route:POST /{owner}/{repo}/labels -references-> server::edit": ex,
		// Requests through helpers: a computed path prefix, a dropped base
		// URL, the wrapper itself, and helpers' fixed methods.
		issues + "issueInfo -calls-> server::route:GET /{owner}/{repo}/{type:issues}/{index}/info": inf,
		issues + "labels -calls-> server::route:POST /{owner}/{repo}/labels":                       inf,
		issues + "version -calls-> server/api::route:GET /api/v2/version":                          inf,
		issues + "users -calls-> server::route:GET /api/v1/users/:id":                              inf,
		issues + "stats -calls-> server::route:GET /admin/stats":                                   inf,
	})
	for k := range g.Edges {
		if strings.HasPrefix(k, issues+"anything ") && strings.Contains(k, "::route:") {
			t.Errorf("a request without a literal segment linked: %s", k)
		}
	}

	// A local registration helper under a computed base, and the
	// middleware routes are served through.
	const portal = "web/src/portal.ts::"
	g.WantEdges(t, map[string]string{
		"server::portal.Register -references-> server::route:GET /login":             ex,
		"server::route:GET /login -references-> server::portal.login":                ex,
		"server::route:GET /login -calls-> server::portal.wrap":                      ex,
		"server::route:POST /m/{id}/approve -references-> server::portal.memory":     ex,
		"server::route:POST /m/{id}/approve -calls-> server::portal.authed":          ex,
		portal + "login -calls-> server::route:GET /login":                           inf,
		portal + "approve -calls-> server::route:POST /m/{id}/approve":               inf,
		"server::route:GET /login -middleware-> server::metrics.HTTPMiddleware":      inf,
		"server::route:GET /login -middleware-> server::withRequestID":               inf,
		"server::route:POST /api/items -middleware-> server::metrics.HTTPMiddleware": inf,
		"server::route:GET /api/me -middleware-> server::requireAuth":                inf,
	})
	if g.Nodes["server::route:GET /login"].Attrs["computed_base"] != true {
		t.Error("GET /login is not marked computed_base")
	}
	g.NoEdges(t,
		"server::route:GET /login -middleware-> server::check",
		"server::route:GET /api/health -middleware-> server::metrics.HTTPMiddleware",
		"server::route:GET /api/me -middleware-> server::metrics.HTTPMiddleware",
		"server::route:GET /api/items/{id} -middleware-> server::portal.Register",
		// A request calls a route's handler, not the middleware before it.
		api+"getItem -calls-> server::metrics.HTTPMiddleware",
		portal+"login -calls-> server::withRequestID")

	// Endpoint flows: one group per endpoint with its callers, handler and
	// middleware.
	const flow = "flow:server::route:GET /api/items/{id}"
	g.WantNodes(t, map[string]string{flow: "flow", "flow:server::route:GET /login": "flow"})
	g.WantEdges(t, map[string]string{
		flow + " -member-> server::route:GET /api/items/{id}":          inf,
		flow + " -member-> server::server.item":                        inf,
		flow + " -member-> " + api + "getItem":                         inf,
		flow + " -member-> server::metrics.HTTPMiddleware":             inf,
		flow + " -member-> server::withRequestID":                      inf,
		"flow:server::route:GET /login -member-> " + portal + "login":  inf,
		"flow:server::route:GET /login -member-> server::portal.login": inf,
	})
	if n := g.Nodes[flow]; n.Attrs["endpoint"] != "server::route:GET /api/items/{id}" || n.Attrs["callers"] != 1 {
		t.Errorf("flow attrs %v", n.Attrs)
	}
	// An endpoint nothing calls has no flow.
	if _, ok := g.Nodes["flow:server::route:GET /api/me"]; ok {
		t.Error("flow for an endpoint with no callers")
	}
}
