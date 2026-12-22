package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cfamily"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
	"github.com/hyperspike/hagane/internal/codeboard/extract/sql"
)

// TestGeneratedFrom: generated files link to what they are generated
// from, by their headers and by go:generate.
func TestGeneratedFrom(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/genfrom", golang.Extractor{}, protobuf.Extractor{}, sql.Extractor{}, cfamily.Extractor{})
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	gf := " -" + extract.GeneratedFrom + "-> "
	g.WantEdges(t, map[string]string{
		// Headers: a protoc path relative to an import root, an sqlc one
		// relative to the file.
		"gen/shop/v1/cart.pb.go" + gf + "proto/shop/v1/cart.proto": inf,
		"db/query.sql.go" + gf + "db/query.sql":                    ex,
		// bpf2go's outputs, and what directives name.
		"gateway/policy_bpfel.go" + gf + "gateway/bpf/policy.c": ex,
		"gateway/policy_bpfeb.go" + gf + "gateway/bpf/policy.c": ex,
		"gateway/gen.go -references-> gateway/bpf/policy.c":     ex,
		"gateway/gen.go -references-> gateway/store.go":         ex,
	})
	g.NoEdges(t, "gateway/other_bpfel.go"+gf+"gateway/bpf/policy.c")
}
