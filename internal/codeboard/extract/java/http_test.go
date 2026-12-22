package java

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

// TestHTTP: Spring, openapi-generator, JAX-RS and Micronaut routes, client
// requests (Feign, RestTemplate, WebClient, MockMvc) and OpenAPI anchors.
func TestHTTP(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/http", Extractor{}, yaml.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex   = codegraph.ProvenanceExtracted
		inf  = codegraph.ProvenanceInferred
		pets = "src/main/java/com/shop/web/PetController.java::route:"
		api  = "src/main/java/com/shop/api/PetsApi.java::route:"
		ord  = "src/main/java/com/shop/jaxrs/OrderResource.java::route:"
		show = "api/openapi.yaml::/paths/~1pets~1{petId}/get"
	)
	g.WantNodes(t, map[string]string{
		// Spring: a class prefix, a bare @PostMapping, method arrays and /**.
		pets + "GET /api/pets/{id}":            "route",
		pets + "POST /api/pets":                "route",
		pets + "GET /api/pets/{id}/photo":      "route",
		pets + "PUT /api/pets/{id}/photo":      "route",
		pets + "GET /api/pets/files/{rest...}": "route",
		// openapi-generator's interface under its base-path default.
		api + "GET /v1/pets/{petId}": "route",
		// JAX-RS with a regex parameter, and Micronaut.
		ord + "GET /orders/{id}": "route",
		ord + "POST /orders":     "route",
		"src/main/java/com/shop/mn/StockController.java::route:GET /stock/{sku}": "route",
	})
	g.WantEdges(t, map[string]string{
		pets + "GET /api/pets/{id} -references-> com.shop.web.PetController.get":    ex,
		ord + "GET /orders/{id} -references-> com.shop.jaxrs.OrderResource.get":     ex,
		api + "GET /v1/pets/{petId} -references-> com.shop.api.PetsApi.showPetById": ex,
		// OpenAPI: @Operation's operationId, the route by method and path,
		// and @Schema's name.
		"com.shop.api.PetsApi.showPetById -implements-> " + show:                     ex,
		api + "GET /v1/pets/{petId} -implements-> " + show:                           inf,
		"com.shop.model.Pet -references-> api/openapi.yaml::/components/schemas/Pet": ex,
		// Requests: a Feign client, RestTemplate with a base URL, WebClient
		// and MockMvc in a test.
		"com.shop.client.PetClient.get -calls-> " + pets + "GET /api/pets/{id}":           inf,
		"com.shop.client.Gateway.pet -calls-> " + pets + "GET /api/pets/{id}":             inf,
		"com.shop.client.Gateway.order -calls-> " + ord + "POST /orders":                  inf,
		"com.shop.web.PetControllerTest.getsAPet -calls-> " + pets + "GET /api/pets/{id}": inf,
	})
	// A Feign client declares requests, not routes; a DELETE reaches no
	// route.
	for k := range g.Nodes {
		if strings.Contains(k, "PetClient.java::route:") {
			t.Errorf("client interface declared a route: %s", k)
		}
	}
	for k := range g.Edges {
		if strings.HasPrefix(k, "com.shop.client.Gateway.remove ") && strings.Contains(k, "::route:") {
			t.Errorf("unexpected edge %s", k)
		}
	}
}
