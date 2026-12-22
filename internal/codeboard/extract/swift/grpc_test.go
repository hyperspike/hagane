package swift

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
)

// TestGRPC: grpc-swift providers (a class and an extension) and grpc-swift
// and Connect-Swift clients link to their rpcs.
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
		"Sources/Pets/Server.swift::PetProvider.getPet -implements-> " + rpc + "GetPet": inf,
		"Sources/Pets/Server.swift::PetsV2.listPets -implements-> " + rpc + "ListPets":  inf,
		"Sources/Pets/Client.swift::fetch -calls-> " + rpc + "GetPet":                   inf,
		"Sources/Pets/Client.swift::Watcher.watch -calls-> " + rpc + "ListPets":         inf,
	})
}
