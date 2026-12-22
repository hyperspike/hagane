package python

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

// TestHTTP: FastAPI, Flask and Django routes with their prefixes, client
// requests to them, connexion handlers and pydantic models linked to an
// OpenAPI document.
func TestHTTP(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/http", Extractor{}, yaml.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex   = codegraph.ProvenanceExtracted
		inf  = codegraph.ProvenanceInferred
		pets = "app/routers/pets.py::route:"
		spec = "api/openapi.yaml::"
	)
	g.WantNodes(t, map[string]string{
		// FastAPI: a router's prefix, its include_router prefix in another
		// module, an empty path, api_route methods and a :path parameter.
		"app/main.py::route:GET /health":            "route",
		pets + "GET /api/pets/{pet_id}":             "route",
		pets + "POST /api/pets":                     "route",
		pets + "GET /api/pets/{pet_id}/photo":       "route",
		pets + "PUT /api/pets/{pet_id}/photo":       "route",
		pets + "GET /api/pets/files/{file_path...}": "route",
		// Flask: register_blueprint's url_prefix replaces the blueprint's;
		// <int:x> is {x}; route() defaults to GET.
		"legacy/web.py::route:GET /admin/users/{user_id}":    "route",
		"legacy/web.py::route:DELETE /admin/users/{user_id}": "route",
		"legacy/web.py::route:GET /":                         "route",
		// Django: include() across modules, path converters, a simple
		// re_path and the root; any method.
		"blog/urls.py::route:/blog/{pk}":           "route",
		"blog/urls.py::route:/blog/archive/{year}": "route",
		"site/urls.py::route:/":                    "route",
	})
	g.WantEdges(t, map[string]string{
		pets + "GET /api/pets/{pet_id} -references-> app/routers/pets.py::get_pet":          ex,
		"legacy/web.py::route:GET /admin/users/{user_id} -references-> legacy/web.py::user": ex,
		"blog/urls.py::route:/blog/{pk} -references-> blog/views.py::PostDetail":            ex,
		"blog/urls.py::route:/blog/archive/{year} -references-> blog/views.py::archive":     ex,
		// Requests: an f-string with a base URL, a concatenation,
		// request(method, url) and a test client.
		"clients/client.py::fetch_pet -calls-> " + pets + "GET /api/pets/{pet_id}":                   inf,
		"clients/client.py::make_pet -calls-> " + pets + "POST /api/pets":                            inf,
		"clients/client.py::remove_user -calls-> legacy/web.py::route:DELETE /admin/users/{user_id}": inf,
		"tests/test_api.py::test_health -calls-> app/main.py::route:GET /health":                     inf,
		// OpenAPI: connexion's dotted operationId and router controller,
		// the FastAPI route under the servers' /api, and pydantic models.
		"app/handlers.py::list_pets -implements-> " + spec + "/paths/~1pets/get":             ex,
		"app/handlers.py::get_pet -implements-> " + spec + "/paths/~1pets~1{petId}/get":      ex,
		pets + "GET /api/pets/{pet_id} -implements-> " + spec + "/paths/~1pets~1{petId}/get": inf,
		"app/models.py::Pet -references-> " + spec + "/components/schemas/Pet":               inf,
		"app/models.py::NewPet -references-> " + spec + "/components/schemas/NewPet":         inf,
	})
	for k := range g.Edges {
		if strings.HasPrefix(k, "clients/client.py::nowhere ") && strings.Contains(k, "::route:") {
			t.Errorf("a request to no route linked: %s", k)
		}
		if strings.HasPrefix(k, "app/models.py::Internal ") {
			t.Errorf("a plain class linked as a model: %s", k)
		}
	}
	// A computed segment prefers a parameter to a fixed segment.
	g.NoEdges(t, "clients/client.py::fetch_pet -calls-> "+pets+"GET /api/pets/files/{file_path...}")
}
