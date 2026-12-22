package rust

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
)

// TestGRPC: tonic service impls and clients link to their rpcs.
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
		"src/main.rs::<Pets as PetService>.get_pet -implements-> " + rpc + "GetPet":     inf,
		"src/main.rs::<Pets as PetService>.list_pets -implements-> " + rpc + "ListPets": inf,
		"src/client.rs::fetch -calls-> " + rpc + "GetPet":                               inf,
		"src/client.rs::Watcher.watch -calls-> " + rpc + "ListPets":                     inf,
	})
}
