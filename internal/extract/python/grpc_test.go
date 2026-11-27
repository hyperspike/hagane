package python

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/protobuf"
)

// TestGRPC: grpcio-tools stubs and servicers link to their rpcs exactly,
// and servicer subclasses and stub calls by name.
func TestGRPC(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/grpc", Extractor{}, protobuf.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex  = codegraph.ProvenanceExtracted
		inf = codegraph.ProvenanceInferred
		rpc = "proto/shop/v1/pets.proto::PetService."
		gen = "shop/pets_pb2_grpc.py::"
	)
	g.WantEdges(t, map[string]string{
		// Generated code: the stub's attributes and the servicer's methods.
		gen + "PetServiceStub.GetPet -references-> " + rpc + "GetPet":         ex,
		gen + "PetServiceStub.ListPets -references-> " + rpc + "ListPets":     ex,
		gen + "PetServiceServicer.GetPet -implements-> " + rpc + "GetPet":     ex,
		gen + "PetServiceServicer.ListPets -implements-> " + rpc + "ListPets": ex,
		// A servicer subclass and stub calls, through a variable and an
		// attribute.
		"shop/server.py::Pets.GetPet -implements-> " + rpc + "GetPet": inf,
		"shop/client.py::fetch -calls-> " + rpc + "GetPet":            inf,
		"shop/client.py::Watcher.watch -calls-> " + rpc + "ListPets":  inf,
	})
	g.NoEdges(t, "shop/server.py::Pets.helper -implements-> "+rpc+"helper")
}
