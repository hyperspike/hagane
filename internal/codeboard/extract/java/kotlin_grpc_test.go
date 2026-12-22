package java

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
)

// TestKotlinGRPC: grpc-kotlin services and stubs, grpc-java stubs from
// Kotlin and Connect-Kotlin clients link to their rpcs.
func TestKotlinGRPC(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/ktgrpc", Extractor{}, protobuf.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		inf = codegraph.ProvenanceInferred
		rpc = "proto/shop/v1/pets.proto::PetService."
	)
	g.WantEdges(t, map[string]string{
		"com.shop.PetServer.getPet -implements-> " + rpc + "GetPet":     inf,
		"com.shop.PetServer.listPets -implements-> " + rpc + "ListPets": inf,
		"com.shop.PetClient.get -calls-> " + rpc + "GetPet":             inf, // through withDeadlineAfter
		"com.shop.PetClient.blocking -calls-> " + rpc + "ListPets":      inf,
		"com.shop.Pets.one -calls-> " + rpc + "GetPet":                  inf, // Connect-Kotlin
	})
}
