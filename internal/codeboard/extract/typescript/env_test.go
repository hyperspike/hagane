package typescript

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

func TestEnv(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/env")
	g.WantEdges(t, map[string]string{
		"config.ts::url -references-> env:APP_URL":           ex,
		"config.ts::token -references-> env:APP_TOKEN":       ex,
		"config.ts::viteMode -references-> env:VITE_MODE":    ex,
		"config.ts::load -references-> env:APP_DEBUG":        ex,
		"config.ts::load -references-> env:APP_PORT":         ex,
		"config.ts::load -references-> env:APP_HOST":         ex,
		"config.ts::exportChild -configures-> env:APP_CHILD": ex,
		"config.ts::exportChild -configures-> env:APP_OLD":   ex,
		"config.ts::deno -references-> env:DENO_VAR":         ex,
	})
	g.NoEdges(t, "config.ts::computed -references-> env:name")
}
