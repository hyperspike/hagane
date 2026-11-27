package typescript

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/protobuf"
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
