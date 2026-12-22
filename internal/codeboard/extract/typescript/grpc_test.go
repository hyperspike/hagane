package typescript

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
)

// TestGRPC: ts-proto descriptors, grpc-js servers and server classes, and
// grpc-js, grpc-web and nice-grpc clients link to their rpcs.
func TestGRPC(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/grpc", Extractor{}, protobuf.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const rpc = "proto/shop/v1/pets.proto::PetService."
	g.WantEdges(t, map[string]string{
		"src/gen/pets.ts::PetServiceService -references-> " + rpc + "GetPet":   ex,
		"src/gen/pets.ts::PetServiceService -references-> " + rpc + "ListPets": ex,
		"src/server.ts::start -implements-> " + rpc + "GetPet":                 inf,
		"src/server.ts::start -implements-> " + rpc + "ListPets":               inf,
		"src/server.ts::LegacyPets.getPet -implements-> " + rpc + "GetPet":     inf,
		"src/client.ts::viaGrpcJs -calls-> " + rpc + "GetPet":                  inf,
		"src/client.ts::viaWeb -calls-> " + rpc + "ListPets":                   inf,
		"src/client.ts::viaNice -calls-> " + rpc + "GetPet":                    inf,
	})
}

// TestGRPCNearest: proto-loader clients and grpc-js static servers link to
// the copy of a proto nearest to them, not to every copy.
func TestGRPCNearest(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/grpc-nearest", Extractor{}, protobuf.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantEdges(t, map[string]string{
		"a/client.js::main -calls-> a/protos/pets.proto::PetService.GetPet":        inf,
		"b/server.js::main -implements-> b/protos/pets.proto::PetService.ListPets": inf,
		// A client given channel credentials, its package loaded elsewhere.
		"a/remote.js::remote -calls-> a/protos/pets.proto::PetService.ListPets":     inf,
		"a/remote.js::staticClient -calls-> a/protos/pets.proto::PetService.GetPet": inf,
	})
	g.NoEdges(t, "a/remote.js::notGrpc -calls-> a/protos/pets.proto::PetService.GetPet")
	g.NoEdges(t,
		"a/client.js::main -calls-> b/protos/pets.proto::PetService.GetPet",
		"b/server.js::main -implements-> a/protos/pets.proto::PetService.ListPets")
}
