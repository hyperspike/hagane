package cfamily

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
)

// TestGRPC: gRPC C++ services (in-class and out-of-line methods) and stubs
// (a member, a member's async() API and a local) link to their rpcs.
func TestGRPC(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/grpc", Extractor{}, protobuf.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		inf = codegraph.ProvenanceInferred
		rpc = "proto/shop/v1/pets.proto::PetService."
	)
	g.WantEdges(t, map[string]string{
		"src/server.cc::PetServiceImpl.GetPet -implements-> " + rpc + "GetPet":     inf,
		"src/server.cc::PetServiceImpl.ListPets -implements-> " + rpc + "ListPets": inf,
		"src/client.cc::PetClient.Get -calls-> " + rpc + "GetPet":                  inf,
		"src/client.cc::PetClient.Get -calls-> " + rpc + "ListPets":                inf,
		"src/client.cc::OneShot -calls-> " + rpc + "GetPet":                        inf,
	})
}
