package extract

import (
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Configuration keys are graph nodes of kind ConfigKind, one per dotted key
// ("vault.crl_refresh"), keyed ConfigKey(name): the keys a configuration
// library such as Go's viper reads. Like environment variables they belong
// to no source file: Link puts every key some edge targets into one
// synthetic file, ConfigPath.
//
// Code links to a key with an edge to ConfigKey(name): EnvReads where it
// reads one (viper.GetDuration("vault.crl_refresh")), EnvSets where it
// sets one (viper.SetDefault). Configuration files and documents link to
// keys through Ref.ConfigKey, which resolves only to a key code linked, so
// every nested key of every YAML file does not become a node: a YAML file
// setting vault: {crl_refresh: 5m} configures it, a Markdown code span
// `vault.crl_refresh` references it. Keys are case-insensitive, as in
// viper, and stored lower case.
const (
	ConfigPath   = ".codeboard/config"
	ConfigKind   = "config_key"
	configPrefix = "cfg:"
	maxConfigLen = 255
)

// configName is one or more dot-separated segments of letters, digits, _
// and -.
var configName = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

// configMention is how prose names a key: two or more lower-case
// segments, starting with a letter. File names (config.yaml) match too;
// only keys code reads resolve.
var configMention = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z0-9_-]+)+$`)

// ConfigKey is the node key of configuration key name.
func ConfigKey(name string) string { return configPrefix + strings.ToLower(name) }

// ConfigName reports whether s can name a configuration key.
func ConfigName(s string) bool {
	return len(s) <= maxConfigLen && configName.MatchString(strings.ToLower(s))
}

// ConfigMention returns the key a code span in prose may name: dotted,
// lower case, two or more segments.
func ConfigMention(span string) (string, bool) {
	s := strings.TrimSpace(span)
	if len(s) > maxConfigLen || !configMention.MatchString(s) {
		return "", false
	}
	return s, true
}

// configFile is the synthetic file holding a node for every key an edge in
// files targets, or ok false when there are none.
func configFile(files []codegraph.File) (codegraph.File, bool) {
	seen := map[string]bool{}
	var names []string
	for _, f := range files {
		if f.Path == ConfigPath {
			return codegraph.File{}, false
		}
		for _, e := range f.Edges {
			name, ok := strings.CutPrefix(e.Dst, configPrefix)
			if ok && !seen[name] && ConfigName(name) {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return codegraph.File{}, false
	}
	slices.Sort(names)
	out := codegraph.File{Path: ConfigPath, Nodes: make([]codegraph.Node, len(names))}
	for i, n := range names {
		out.Nodes[i] = codegraph.Node{Key: ConfigKey(n), Kind: ConfigKind, Name: n, QualifiedName: n}
	}
	return out, true
}
