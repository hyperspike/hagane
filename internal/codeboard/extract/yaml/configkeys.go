package yaml

import (
	"strings"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Configuration keys a plain YAML document sets (extract.ConfigKey): a
// document that is not a Kubernetes object or one of the formats above,
// such as a viper config file (vault: {crl_refresh: 5m}), configures the
// dotted path of each mapping key, vault and vault.crl_refresh. The refs
// resolve only to keys code reads, so a document no program reads adds
// nothing.

const (
	maxConfigDepth = 8
	maxConfigRefs  = 4000
)

func (d *doc) configKeys(root *goyaml.Node) {
	n := 0
	var walk func(m *goyaml.Node, prefix string, depth int)
	walk = func(m *goyaml.Node, prefix string, depth int) {
		if m == nil || m.Kind != goyaml.MappingNode || depth > maxConfigDepth {
			return
		}
		for _, p := range pairs(m) {
			k := strings.ToLower(p.k.Value)
			if !extract.ConfigName(k) || n >= maxConfigRefs {
				continue
			}
			n++
			d.refs = append(d.refs, extract.Ref{Src: d.rel, Kind: extract.EnvSets, Line: p.k.Line, ConfigKey: prefix + k})
			walk(deref(p.v), prefix+k+".", depth+1)
		}
	}
	walk(root, "", 0)
}
