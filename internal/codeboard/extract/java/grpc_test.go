package java

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
)

// TestGRPC: grpc-java services, stubs and generated descriptors link to
// their rpcs.
func TestGRPC(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/grpc", Extractor{}, protobuf.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex  = codegraph.ProvenanceExtracted
		inf = codegraph.ProvenanceInferred
		rpc = "proto/shop/v1/pets.proto::PetService."
	)
	g.WantEdges(t, map[string]string{
		"com.shop.PetServer.getPet -implements-> " + rpc + "GetPet":               inf,
		"com.shop.PetServer.listPets -implements-> " + rpc + "ListPets":           inf,
		"com.shop.PetClient.get -calls-> " + rpc + "GetPet":                       inf,
		"com.shop.PetClient.stream -calls-> " + rpc + "ListPets":                  inf,
		"com.shop.PetServiceGrpc.getGetPetMethod -references-> " + rpc + "GetPet": ex,
	})
}
