package typescript

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

// TestOpenAPI: a Vue/TypeScript client, an OpenAPI document and a Go
// server generated with oapi-codegen, linked end to end.
func TestOpenAPI(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/openapi", golang.Extractor{}, Extractor{}, yaml.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		spec   = "api/openapi.yaml::"
		list   = spec + "/paths/~1pets/get"
		create = spec + "/paths/~1pets/post"
		show   = spec + "/paths/~1pets~1{petId}/get"
		photo  = spec + "/paths/~1pets~1{petId}~1photo/get"
		pet    = spec + "/components/schemas/Pet"
		newPet = spec + "/components/schemas/NewPet"
	)
	g.WantEdges(t, map[string]string{
		// oapi-codegen: the documented interface methods and the type that
		// implements the interface.
		"gen::ServerInterface.ListPets -implements-> " + list:    ex,
		"gen::ServerInterface.CreatePet -implements-> " + create: ex,
		"gen::ServerInterface.ShowPetById -implements-> " + show: ex,
		"server::petStore.ShowPetById -implements-> " + show:     ex,
		"server::petStore.ListPets -implements-> " + list:        ex,
		// Generated routes (BaseURL + literal) and a hand-written route
		// with the servers' base path implement their operations.
		"gen::route:GET /pets -implements-> " + list:                                         inf,
		"gen::route:GET /pets/{petId} -implements-> " + show:                                 inf,
		"gen::route:GET /pets/{petId} -references-> gen::ServerInterfaceWrapper.ShowPetById": ex,
		"server::route:GET /api/v1/pets/{id}/photo -implements-> " + photo:                   inf,
		// stdhttp's concatenated Go 1.22 pattern and gorilla's Methods.
		"server::route:DELETE /pets/{petId} -implements-> " + spec + "/paths/~1pets~1{petId}/delete": inf,
		"server::route:POST /pets -implements-> " + create:                                           inf,
		// Generated models reference their schemas.
		"gen::Pet -references-> " + pet:       ex,
		"gen::NewPet -references-> " + newPet: ex,
		// TypeScript: openapi-typescript's components type, an orval model,
		// an openapi-fetch request and orval request functions, each
		// reaching the operation and the Go route.
		"web/src/pets.ts::Pet -references-> " + pet:                     ex,
		"web/src/gen/model/newPet.ts::NewPet -references-> " + newPet:   inf,
		"web/src/pets.ts::getPet -calls-> " + show:                      inf,
		"web/src/pets.ts::getPet -calls-> gen::route:GET /pets/{petId}": inf,
		"web/src/gen/pets.ts::listPets -calls-> " + list:                inf,
		"web/src/gen/pets.ts::createPet -calls-> " + create:             inf,
	})
	// The wrapper's methods take no petId, so it does not implement the
	// interface; a POST never matches a GET operation.
	g.NoEdges(t,
		"gen::ServerInterfaceWrapper.ShowPetById -implements-> "+show,
		"web/src/gen/pets.ts::createPet -calls-> "+list,
	)
}
