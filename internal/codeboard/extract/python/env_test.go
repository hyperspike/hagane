package python

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

func TestEnv(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/env")
	g.WantEdges(t, map[string]string{
		"settings.py::TOKEN -references-> env:APP_TOKEN":        ex,
		"settings.py::Config.url -references-> env:APP_URL":     ex,
		"settings.py::Config.debug -references-> env:APP_DEBUG": ex,
		"settings.py::export -configures-> env:APP_CHILD":       ex,
		"settings.py::export -configures-> env:APP_OLD":         ex,
		"settings.py::test_url -configures-> env:APP_URL":       ex,
	})
	g.NoEdges(t, "settings.py::computed -references-> env:name")
}
