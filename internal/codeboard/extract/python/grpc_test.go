package python

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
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

// TestGRPCCopies: a servicer of a service copied into four protos, none
// nearest, links to every copy, ambiguous.
func TestGRPCCopies(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/grpc-copies", Extractor{}, protobuf.Extractor{})
	want := map[string]string{}
	for _, dir := range []string{"", "a/", "b/", "c/"} {
		want["app/server.py::Greeter.SayHello -implements-> "+dir+"protos/helloworld.proto::Greeter.SayHello"] = codegraph.ProvenanceAmbiguous
	}
	g.WantEdges(t, want)
}
