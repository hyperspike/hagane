package java

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// TestKotlinHTTP: Spring routes in Kotlin, Ktor's routing DSL and client,
// and Retrofit interfaces in Kotlin and Java.
func TestKotlinHTTP(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/kthttp", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex   = codegraph.ProvenanceExtracted
		inf  = codegraph.ProvenanceInferred
		pets = "src/main/kotlin/com/pets/web/PetController.kt::route:"
		ktor = "src/main/kotlin/com/pets/ktor/Server.kt::route:"
	)
	g.WantNodes(t, map[string]string{
		pets + "GET /api/pets/{id}":       "route",
		pets + "POST /api/pets":           "route",
		pets + "GET /api/pets/{id}/photo": "route",
		pets + "PUT /api/pets/{id}/photo": "route",
		ktor + "GET /health":              "route",
		ktor + "GET /v1/orders":           "route",
		ktor + "GET /v1/orders/{id}":      "route",
		ktor + "POST /v1/orders":          "route",
		ktor + "GET /stock/{sku}":         "route", // in an extension of Route
	})
	g.WantEdges(t, map[string]string{
		pets + "GET /api/pets/{id} -references-> com.pets.web.PetController.get": ex,
		"com.pets.web.PetController.get -calls-> com.pets.web.PetStore.find":     ex,
		// A Ktor route belongs to its function and calls what its lambda
		// calls.
		"com.pets.ktor.Application.module -contains-> " + ktor + "GET /v1/orders/{id}": ex,
		ktor + "GET /v1/orders/{id} -calls-> com.pets.ktor.loadOrder":                  ex,
		ktor + "GET /stock/{sku} -calls-> com.pets.ktor.countStock":                    ex,
		// Requests: Retrofit in Kotlin and Java, Ktor's client with a base
		// URL, a request builder and a full URL.
		"com.pets.client.PetApi.pet -calls-> " + pets + "GET /api/pets/{id}":         inf,
		"com.pets.legacy.StockApi.stock -calls-> " + ktor + "GET /stock/{sku}":       inf,
		"com.pets.client.OrderClient.order -calls-> " + ktor + "GET /v1/orders/{id}": inf,
		"com.pets.client.OrderClient.place -calls-> " + ktor + "POST /v1/orders":     inf,
		"com.pets.client.OrderClient.health -calls-> " + ktor + "GET /health":        inf,
	})
	for k := range g.Nodes {
		if strings.Contains(k, "Clients.kt::route:") || strings.Contains(k, "StockApi.java::route:") {
			t.Errorf("client declares a route: %s", k)
		}
	}
	for _, e := range g.Edges {
		if strings.HasPrefix(e.Src, "com.pets.client.OrderClient.notAUrl") && e.Kind == "calls" && strings.Contains(e.Dst, "::route:") {
			t.Errorf("map.get is a request: %+v", e)
		}
	}
}
