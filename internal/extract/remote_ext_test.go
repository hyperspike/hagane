package extract_test

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/golang"
	"vouchersecurity.com/codeboard/internal/extract/protobuf"
	"vouchersecurity.com/codeboard/internal/extract/typescript"
)

// TestRemoteCalls: a Go client calling through the generated Twirp client
// and a TypeScript fetch of the Twirp route both reach the Go handler.
func TestRemoteCalls(t *testing.T) {
	g := extracttest.RunAll(t, "golang/testdata/twirp", golang.Extractor{}, protobuf.Extractor{}, typescript.Extractor{})
	inf := codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"client::Fetch -calls-> server::Pets.GetPet":       inf,
		"web/pets.ts::getPet -calls-> server::Pets.GetPet": inf,
	})
}
