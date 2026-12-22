package golang_test

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/golang"
	"vouchersecurity.com/codeboard/internal/extract/protobuf"
	"vouchersecurity.com/codeboard/internal/extract/typescript"
)

// TestTwirp: Twirp's PathPrefix constant and service interface link to the
// protobuf rpcs; servers implement them, the generated client and callers
// reach them, and its HTTP routes serve front-end requests.
func TestTwirp(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/twirp", golang.Extractor{}, protobuf.Extractor{}, typescript.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex   = codegraph.ProvenanceExtracted
		gen  = "rpc/pets::"
		get  = "proto/shop/v1/pets.proto::PetService.GetPet"
		list = "proto/shop/v1/pets.proto::PetService.ListPets"
	)
	g.WantEdges(t, map[string]string{
		gen + "PetServicePathPrefix -references-> " + get:            ex,
		gen + "PetServicePathPrefix -references-> " + list:           ex,
		gen + "PetService.GetPet -references-> " + get:               ex,
		gen + "petServiceProtobufClient.GetPet -references-> " + get: ex,
		"server::Pets.GetPet -implements-> " + get:                   ex,
		"server::Pets.ListPets -implements-> " + list:                ex,
		"client::Fetch -calls-> " + gen + "PetService.GetPet":        ex,
		// Twirp's HTTP route, which a front-end request reaches.
		gen + "route:POST /twirp/shop.v1.PetService/GetPet -implements-> " + get:                          ex,
		gen + "PetServicePathPrefix -references-> " + gen + "route:POST /twirp/shop.v1.PetService/GetPet": ex,
		"web/pets.ts::getPet -calls-> " + gen + "route:POST /twirp/shop.v1.PetService/GetPet":             codegraph.ProvenanceInferred,
	})
	g.NoEdges(t, gen+"petServiceProtobufClient.GetPet -implements-> "+get)
}
