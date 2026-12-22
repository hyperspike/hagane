package extract

import "github.com/hyperspike/hagane/internal/codeboard/codegraph"

// MarkReexports sets attrs.reexports on each file's node from byFile, its
// [alias, target] pairs (docs/decisions/reference-graphs.md): the paths a
// package makes public under other names, which the reference worker
// resolves its users' paths through.
func MarkReexports(files []codegraph.File, byFile map[string][][2]string) {
	for i := range files {
		pairs := byFile[files[i].Path]
		if len(pairs) == 0 {
			continue
		}
		for j := range files[i].Nodes {
			n := &files[i].Nodes[j]
			if n.Kind != "file" || n.Key != files[i].Path {
				continue
			}
			attrs := make(map[string]any, len(n.Attrs)+1)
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
