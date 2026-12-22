package csharp

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
)

// TestGRPC: Grpc.Tools services and clients link to their rpcs.
func TestGRPC(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/grpc", Extractor{}, protobuf.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		inf = codegraph.ProvenanceInferred
		rpc = "proto/shop/v1/pets.proto::PetService."
		svc = "Services/PetsService.cs::Shop.Services.PetsService."
		cl  = "Services/PetsClient.cs::Shop.Services.PetsClient."
	)
	g.WantEdges(t, map[string]string{
		svc + "GetPet -implements-> " + rpc + "GetPet":     inf,
		svc + "ListPets -implements-> " + rpc + "ListPets": inf,
		cl + "Get -calls-> " + rpc + "GetPet":              inf,
		cl + "Stream -calls-> " + rpc + "ListPets":         inf,
	})
}
