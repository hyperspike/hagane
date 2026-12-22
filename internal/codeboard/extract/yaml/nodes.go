package yaml

import (
	"strings"

	goyaml "go.yaml.in/yaml/v3"
)

// Helpers over yaml.Node trees. Aliases are followed a bounded number of
// times, and merge keys (<<) a bounded depth, so a hostile document cannot
// make extraction exponential.

const (
	maxAlias = 8
	maxMerge = 4
)

// deref follows aliases.
func deref(n *goyaml.Node) *goyaml.Node {
	for i := 0; n != nil && n.Kind == goyaml.AliasNode; i++ {
		if i == maxAlias {
			return nil
		}
		n = n.Alias
	}
	return n
}

type pair struct{ k, v *goyaml.Node }

// pairs are a mapping's entries with scalar keys, merged keys after its
// own.
func pairs(m *goyaml.Node) []pair { return mergedPairs(m, 0) }

func mergedPairs(m *goyaml.Node, depth int) []pair {
	m = deref(m)
	if m == nil || m.Kind != goyaml.MappingNode || depth > maxMerge {
		return nil
	}
	var own, merged []pair
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if k.Kind != goyaml.ScalarNode {
			continue
		}
		if k.Value == "<<" && k.ShortTag() == "!!merge" {
			if s := deref(v); s != nil && s.Kind == goyaml.SequenceNode {
				for _, it := range s.Content {
					merged = append(merged, mergedPairs(it, depth+1)...)
				}
			} else {
				merged = append(merged, mergedPairs(v, depth+1)...)
			}
			continue
		}
		own = append(own, pair{k, v})
	}
	if len(merged) == 0 {
		return own
	}
	seen := map[string]bool{}
	for _, p := range own {
		seen[p.k.Value] = true
	}
	for _, p := range merged {
		if !seen[p.k.Value] {
			seen[p.k.Value] = true
			own = append(own, p)
		}
	}
	return own
}

// get is the value of key in mapping m, or nil.
func get(m *goyaml.Node, key string) *goyaml.Node {
	for _, p := range pairs(m) {
		if p.k.Value == key {
			return deref(p.v)
		}
	}
	return nil
}

// path walks keys from m.
func getPath(m *goyaml.Node, keys ...string) *goyaml.Node {
	for _, k := range keys {
		if m = get(m, k); m == nil {
			return nil
		}
	}
	return m
}

// str is a non-null scalar's value.
func str(n *goyaml.Node) (string, bool) {
	n = deref(n)
	if n == nil || n.Kind != goyaml.ScalarNode || n.ShortTag() == "!!null" {
		return "", false
	}
	return n.Value, true
}

// strOf is the scalar at key, or "".
func strOf(m *goyaml.Node, key string) string {
	s, _ := str(get(m, key))
	return s
}

// items are a sequence's entries, or a lone value as one entry.
func items(n *goyaml.Node) []*goyaml.Node {
	n = deref(n)
	switch {
	case n == nil:
		return nil
	case n.Kind == goyaml.SequenceNode:
		out := make([]*goyaml.Node, 0, len(n.Content))
		for _, it := range n.Content {
			if it = deref(it); it != nil {
				out = append(out, it)
			}
		}
		return out
	}
	return []*goyaml.Node{n}
}

// names are the scalars of a scalar or sequence, or a mapping's keys, with
// their lines.
func names(n *goyaml.Node) []pending {
	n = deref(n)
	var out []pending
	if n != nil && n.Kind == goyaml.MappingNode {
		for _, p := range pairs(n) {
			out = append(out, pending{name: p.k.Value, line: p.k.Line})
		}
		return out
	}
	for _, it := range items(n) {
		if s, ok := str(it); ok && s != "" {
			out = append(out, pending{name: s, line: it.Line})
		}
	}
	return out
}

// endLine is the last line n's subtree spans, without following aliases.
func endLine(n *goyaml.Node) int {
	end := 0
	var walk func(n *goyaml.Node, depth int)
	walk = func(n *goyaml.Node, depth int) {
		if n == nil || depth > maxDepth {
			return
		}
		l := n.Line
		if n.Kind == goyaml.ScalarNode && n.Style&(goyaml.LiteralStyle|goyaml.FoldedStyle) != 0 {
			l += strings.Count(strings.TrimRight(n.Value, "\n"), "\n") + 1
		}
		end = max(end, l)
		for _, c := range n.Content {
			walk(c, depth+1)
		}
	}
	walk(n, 0)
	return end
}

// walkPairs calls fn for every mapping entry under n, depth first, without
// following aliases; fn returns false to skip the entry's value.
func walkPairs(n *goyaml.Node, fn func(k, v *goyaml.Node) bool) {
	var walk func(n *goyaml.Node, depth int)
	walk = func(n *goyaml.Node, depth int) {
		if n == nil || depth > maxDepth {
			return
		}
		switch n.Kind {
		case goyaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				if k.Kind == goyaml.ScalarNode && !fn(k, v) {
					continue
				}
				walk(v, depth+1)
			}
		case goyaml.SequenceNode:
			for _, c := range n.Content {
				walk(c, depth+1)
			}
		}
	}
	walk(n, 0)
}

// words is a command given as a sequence of strings or one string, split
// on spaces.
func words(n *goyaml.Node) []string {
	n = deref(n)
	if n == nil {
		return nil
	}
	if s, ok := str(n); ok {
		return strings.Fields(s)
	}
	var out []string
	for _, it := range items(n) {
		if s, ok := str(it); ok {
			out = append(out, s)
		}
	}
	return out
}
