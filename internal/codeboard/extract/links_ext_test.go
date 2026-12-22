package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/markdown"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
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

// TestConfigKeys: a YAML config file and a document link to the viper keys
// code reads, and only those.
func TestConfigKeys(t *testing.T) {
	g := extracttest.RunAll(t, "golang/testdata/viper", golang.Extractor{}, yaml.Extractor{}, markdown.Extractor{})
	inf := codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"e2e/server.yaml -configures-> cfg:vault.crl_refresh":     inf,
		"e2e/server.yaml -configures-> cfg:log.level":             inf,
		"README.md::settings -references-> cfg:vault.crl_refresh": inf,
	})
	g.NoEdges(t, "e2e/server.yaml -configures-> cfg:unread.key", "e2e/server.yaml -configures-> cfg:unread")
	if n, f := g.Nodes["cfg:vault.crl_refresh"], g.NodeFile["cfg:vault.crl_refresh"]; n.Kind != extract.ConfigKind || f != extract.ConfigPath {
		t.Errorf("key node %+v in %s", n, f)
	}
	if _, ok := g.Nodes["cfg:unread.key"]; ok {
		t.Error("a key no code reads became a node")
	}
}
