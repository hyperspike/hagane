package rust

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

// TestHTTP: axum, actix-web and Rocket routes with their prefixes,
// reqwest and test requests, and utoipa's OpenAPI links.
func TestHTTP(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/http", Extractor{}, yaml.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex    = codegraph.ProvenanceExtracted
		inf   = codegraph.ProvenanceInferred
		api   = "src/api.rs::route:"
		actix = "src/actix_app.rs::route:"
		spec  = "api/openapi.yaml::/paths/~1pets~1{id}/"
	)
	g.WantNodes(t, map[string]string{
		// axum: nest across modules and through a variable, chained verbs,
		// and axum 0.7's :id.
		"src/main.rs::route:GET /health": "route",
		api + "GET /api/v1/pets/{id}":    "route",
		api + "DELETE /api/v1/pets/{id}": "route",
		api + "POST /api/v1/pets":        "route",
		api + "GET /api/legacy/{id}":     "route",
		// actix-web: .service under web::scope, #[route] with methods, and
		// .route with web::get().to.
		actix + "GET /shop/orders/{id}": "route",
		actix + "POST /shop/orders":     "route",
		actix + "PUT /shop/orders":      "route",
		actix + "GET /stock":            "route",
		// Rocket's <id> and <path..>.
		"src/rocket_app.rs::route:GET /files/{path...}": "route",
		"src/rocket_app.rs::route:POST /users/{id}":     "route",
	})
	// A route in a builder chain is at its own .route( line, not where the
	// chain starts (Router::new()).
	for key, line := range map[string]int{"src/main.rs::route:GET /health": 11, api + "GET /api/v1/pets/{id}": 10,
		api + "POST /api/v1/pets": 11, api + "GET /api/legacy/{id}": 12} {
		if n := g.Nodes[key]; n.StartLine != line {
			t.Errorf("%s at line %d, want %d", key, n.StartLine, line)
		}
	}
	g.WantEdges(t, map[string]string{
		api + "GET /api/v1/pets/{id} -references-> src/handlers.rs::get_pet":       ex,
		api + "DELETE /api/v1/pets/{id} -references-> src/handlers.rs::delete_pet": ex,
		actix + "GET /stock -references-> src/actix_app.rs::list_stock":            ex,
		// utoipa: an explicit operation_id, the default (the function), and
		// ToSchema; the route by method and path.
		"src/handlers.rs::get_pet -implements-> " + spec + "get":                       ex,
		"src/handlers.rs::delete_pet -implements-> " + spec + "delete":                 inf,
		"src/handlers.rs::Pet -references-> api/openapi.yaml::/components/schemas/Pet": inf,
		api + "GET /api/v1/pets/{id} -implements-> " + spec + "get":                    inf,
		// Requests: reqwest with format! and a base URL, reqwest::get,
		// client.request, and http and actix test requests.
		"src/client.rs::fetch_pet -calls-> " + api + "GET /api/v1/pets/{id}":       inf,
		"src/client.rs::fetch_pet -calls-> " + spec + "get":                        inf,
		"src/client.rs::order -calls-> " + actix + "GET /shop/orders/{id}":         inf,
		"src/client.rs::upsert -calls-> " + actix + "PUT /shop/orders":             inf,
		"tests/api.rs::deletes_a_pet -calls-> " + api + "DELETE /api/v1/pets/{id}": inf,
		"tests/api.rs::creates_an_order -calls-> " + actix + "POST /shop/orders":   inf,
	})
}
