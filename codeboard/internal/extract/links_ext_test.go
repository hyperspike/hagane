package extract_test

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/golang"
	"vouchersecurity.com/codeboard/internal/extract/markdown"
	"vouchersecurity.com/codeboard/internal/extract/protobuf"
	"vouchersecurity.com/codeboard/internal/extract/typescript"
	"vouchersecurity.com/codeboard/internal/extract/yaml"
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
