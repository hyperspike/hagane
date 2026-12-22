package protobuf_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
)

// TestHTTPAnnotations: google.api.http bindings are routes implementing
// their rpcs, and requests reach the rpcs through them.
func TestHTTPAnnotations(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/http", protobuf.Extractor{}, typescript.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex   = codegraph.ProvenanceExtracted
		inf  = codegraph.ProvenanceInferred
		file = "proto/shop/v1/pets.proto::"
		svc  = file + "PetService."
	)
	g.WantNodes(t, map[string]string{
		file + "route:GET /v1/pets/{name}":                "route",
		file + "route:GET /v1/shelves/{shelf}/pets/{pet}": "route",
		file + "route:POST /v1/pets":                      "route",
		file + "route:POST /v1/pets/{name}:cancel":        "route",
		file + "route:HEAD /v1/files/{path...}":           "route",
	})
	g.WantEdges(t, map[string]string{
		file + "route:GET /v1/pets/{name} -implements-> " + svc + "GetPet":                ex,
		file + "route:GET /v1/shelves/{shelf}/pets/{pet} -implements-> " + svc + "GetPet": ex,
		file + "route:POST /v1/pets -implements-> " + svc + "CreatePet":                   ex,
		file + "route:HEAD /v1/files/{path...} -implements-> " + svc + "Files":            ex,
		"web/pets.ts::getPet -calls-> " + file + "route:GET /v1/pets/{name}":              inf,
		"web/pets.ts::createPet -calls-> " + file + "route:POST /v1/pets":                 inf,
	})
}
