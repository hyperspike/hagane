package csharp

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

// TestHTTP: ASP.NET Core controllers and minimal APIs, client requests
// (Refit, HttpClient) and OpenAPI anchors.
func TestHTTP(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/http", Extractor{}, yaml.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex   = codegraph.ProvenanceExtracted
		inf  = codegraph.ProvenanceInferred
		pets = "Controllers/PetsController.cs::route:"
		prog = "Program.cs::route:"
		ctl  = "Controllers/PetsController.cs::Shop.Controllers.PetsController."
		spec = "api/openapi.yaml::/paths/"
	)
	g.WantNodes(t, map[string]string{
		// [controller], a constraint, a bare [HttpPost], [action] without
		// Async, an absolute template with [AcceptVerbs] and an optional
		// parameter, and a catch-all.
		pets + "GET /api/Pets/{id}":            "route",
		pets + "POST /api/Pets":                "route",
		pets + "GET /api/Pets/Search":          "route",
		pets + "GET /legacy/pets/{id}":         "route",
		pets + "HEAD /legacy/pets/{id}":        "route",
		pets + "GET /api/Pets/files/{path...}": "route",
		pets + "DELETE /api/Pets/{id}":         "route",
		// Minimal APIs: nested MapGroup variables and MapMethods.
		prog + "GET /api/v2/orders/{id}": "route",
		prog + "POST /api/v2/orders":     "route",
		prog + "GET /ping":               "route",
		prog + "HEAD /ping":              "route",
	})
	g.WantEdges(t, map[string]string{
		pets + "GET /api/Pets/{id} -references-> " + ctl + "Get":                    ex,
		pets + "GET /api/Pets/Search -references-> " + ctl + "SearchAsync":          ex,
		prog + "GET /api/v2/orders/{id} -calls-> Program.cs::OrderStore.Find":       ex,
		prog + "POST /api/v2/orders -references-> Program.cs::Handlers.CreateOrder": ex,
		// OpenAPI: [SwaggerOperation], .WithName, a route name, and an
		// NJsonSchema DTO.
		ctl + "Delete -implements-> " + spec + "~1pets~1{id}/delete":                             ex,
		prog + "GET /api/v2/orders/{id} -implements-> " + spec + "~1orders~1{id}/get":            ex,
		ctl + "Get -implements-> " + spec + "~1pets~1{id}/get":                                   inf,
		"Models/Pet.cs::Shop.Models.Pet -references-> api/openapi.yaml::/components/schemas/Pet": inf,
		// Requests: Refit, a relative URI, a base URL concatenation and
		// HttpRequestMessage; routes match case-insensitively.
		"Clients/IPetsApi.cs::Shop.Clients.IPetsApi.GetPet -calls-> " + pets + "GET /api/Pets/{id}":             inf,
		"Clients/OrderClient.cs::Shop.Clients.OrderClient.Get -calls-> " + prog + "GET /api/v2/orders/{id}":     inf,
		"Clients/OrderClient.cs::Shop.Clients.OrderClient.Create -calls-> " + prog + "POST /api/v2/orders":      inf,
		"Clients/OrderClient.cs::Shop.Clients.OrderClient.RemovePet -calls-> " + pets + "DELETE /api/Pets/{id}": inf,
	})
}
