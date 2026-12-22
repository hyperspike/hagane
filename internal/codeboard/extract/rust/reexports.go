package rust

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Re-exports (docs/decisions/reference-graphs.md): `pub use` makes an item
// public under another path, and crates' documented paths mostly go
// through one (serde_json::Value is defined as serde_json::value::Value).
// Each module file's node lists its re-exports in attrs.reexports as
// [alias, target] pairs of qualified paths, a glob as "m::*" for
// "n::*", so a dependency's graph resolves the paths its users write.

// qualifiedPrefix is the qualified path of the module file: its crate and
// module path, as declarations' qualified names start.
func (t *tree) qualifiedPrefix(file string) string {
	n := t.nodes[file]
	if n == nil || n.crate == "" {
		return ""
	}
	p := n.crate
	for _, s := range n.modPath {
		p += "::" + s
	}
	return p
}

// reexport records `pub use` in file of rest (a path inside module file
// from) as local, or of everything in it for a glob.
func (t *tree) reexport(file, from string, rest []string, local string, star bool) {
	alias, target := t.qualifiedPrefix(file), t.qualifiedPrefix(from)
	if alias == "" || target == "" {
		return
	}
	if len(rest) > 0 {
		target += "::" + strings.Join(rest, "::")
	}
	switch {
	case star:
		alias, target = alias+"::*", target+"::*"
	case local != "":
		alias += "::" + local
	default:
		return
	}
	if alias == target {
		return
	}
	if t.reexports == nil {
		t.reexports = map[string][][2]string{}
	}
	t.reexports[file] = append(t.reexports[file], [2]string{alias, target})
}

// markReexports sets attrs.reexports on the module files' nodes.
func (t *tree) markReexports(files []codegraph.File) {
	for i := range files {
		pairs, ok := t.reexports[files[i].Path]
		if !ok {
			continue
		}
		for j := range files[i].Nodes {
			n := &files[i].Nodes[j]
			if n.Kind != "file" || n.Key != files[i].Path {
				continue
			}
			attrs := map[string]any{}
			for k, v := range n.Attrs {
				attrs[k] = v
			}
			list := make([]any, 0, len(pairs))
			for _, p := range pairs {
				list = append(list, []any{p[0], p[1]})
			}
			attrs["reexports"] = list
			n.Attrs = attrs
		}
	}
}
