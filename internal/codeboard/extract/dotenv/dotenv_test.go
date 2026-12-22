package dotenv_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/dotenv"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// TestDotenv: environment files set the variables they assign, by name
// only.
func TestDotenv(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", dotenv.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	ex := codegraph.ProvenanceExtracted
	g.WantEdges(t, map[string]string{
		".env.example -configures-> env:DATABASE_URL": ex,
		".env.example -configures-> env:API_KEY":      ex,
		".env.example -configures-> env:SPACED":       ex,
		"deploy/app.env -configures-> env:LOG_LEVEL":  ex,
	})
	g.NoEdges(t, ".env.example -configures-> env:COMMENTED")
	if _, ok := g.Nodes["README.envy"]; ok {
		t.Error("README.envy is not an environment file")
	}
	b, _ := json.Marshal(g.Files)
	for _, v := range []string{"p4ssw0rd-value", "sk-not-real-value", "debug", "again"} {
		if strings.Contains(string(b), v) {
			t.Errorf("value %q reached the extraction", v)
		}
	}
}

func TestIsEnvFile(t *testing.T) {
	for name, want := range map[string]bool{".env": true, ".env.example": true, ".env.production.local": true,
		"app.env": true, ".envrc": false, "env": false, "environment.yaml": false, ".env-template": false} {
		if got := dotenv.IsEnvFile(name); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
