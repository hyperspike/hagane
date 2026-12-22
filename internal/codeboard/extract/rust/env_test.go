package rust

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

func TestEnv(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/env")
	g.WantEdges(t, map[string]string{
		"src/lib.rs::url -references-> env:APP_URL":                  ex,
		"src/lib.rs::token -references-> env:APP_TOKEN":              ex,
		"src/lib.rs::BUILT_WITH -references-> env:CARGO_PKG_VERSION": ex,
		"src/lib.rs::optional -references-> env:APP_BUILD_TAG":       ex,
		"src/lib.rs::export -configures-> env:APP_CHILD":             ex,
	})
	g.NoEdges(t, "src/lib.rs::computed -references-> env:name")
}
