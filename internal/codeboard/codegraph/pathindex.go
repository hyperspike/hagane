package codegraph

import (
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Ecosystems whose uses resolve by path, not node key (migration 00037):
// a Rust use names "value::Value", which the crate's graph knows by its
// qualified name, serde_json::value::Value, or by a re-export
// (serde_json::Value). The reference worker resolves tenants' uses this
// way, and advisory matching a dependency graph's uses of another.

// PathEcosystem says how one ecosystem's graphs name their declarations.
type PathEcosystem struct {
	Eco string
	// sep separates a path's segments.
	Sep string
	// paths are the paths a node answers to; alias normalizes a
	// re-export's side.
	Paths func(r db.ReferenceGraphIndexRow) []string
	Alias func(string) string
}

// stripCrate drops the crate's own name in front of a qualified name:
// "serde_json::value::Value" is "value::Value" to the crate's users, and
// its root glob "serde_json::*" is "*".
func stripCrate(q string) string {
	first, rest, ok := strings.Cut(q, "::")
	if !ok || first == "" {
		return ""
	}
	return rest
}

// PathEcosystems are the ecosystems whose uses resolve by path.
var PathEcosystems = []PathEcosystem{
	{Eco: "cargo", Sep: "::",
		Paths: func(r db.ReferenceGraphIndexRow) []string { return []string{r.Path, stripCrate(r.QualifiedName)} },
		Alias: stripCrate},
	// npm: a declaration is "file:<its key>" ("file:index.d.ts::Button"),
	// and package.json's node maps the package's subpaths to their entry
	// files (".::*" is "file:index.d.ts::*"), extractNPM.
	{Eco: "npm", Sep: "::",
		Paths: func(r db.ReferenceGraphIndexRow) []string { return []string{"file:" + r.Key} },
		Alias: func(s string) string { return s }},
	// PyPI: a declaration's dotted qualified name, with its module
	// ("requests.sessions.Session"); __init__ files list what their
	// package re-exports ("requests.Session", "requests.*").
	{Eco: "pypi", Sep: ".",
		Paths: func(r db.ReferenceGraphIndexRow) []string { return []string{r.QualifiedName} },
		Alias: func(s string) string { return s }},
	// Maven: Java's and Kotlin's keys are package-qualified
	// ("org.slf4j.LoggerFactory.getLogger"), as tenants' uses name them.
	{Eco: "maven", Sep: ".",
		Paths: func(r db.ReferenceGraphIndexRow) []string { return []string{r.Key} },
		Alias: func(s string) string { return s }},
	// NuGet: C# keys are file-based, so a declaration answers to its
	// qualified name ("Newtonsoft.Json.JsonConvert.SerializeObject").
	{Eco: "nuget", Sep: ".",
		Paths: func(r db.ReferenceGraphIndexRow) []string { return []string{r.QualifiedName} },
		Alias: func(s string) string { return s }},
}

// PathEcosystemOf is eco's PathEcosystem, if its uses resolve by path.
func PathEcosystemOf(eco string) (PathEcosystem, bool) {
	for _, pe := range PathEcosystems {
		if pe.Eco == eco {
			return pe, true
		}
	}
	return PathEcosystem{}, false
}

// PathIndex maps the paths a package's users write to its graph's nodes.
type PathIndex struct {
	sep     string
	paths   map[string]uuid.UUID
	aliases [][2]string // re-exports, stripped; a glob ends in sep+"*"
}

// Kinds a path names before others of the same path (a type before an
// impl block of it, a module's items before the module).
var pathKindRank = map[string]int{"struct": 0, "enum": 0, "trait": 0, "union": 0, "type_alias": 0, "function": 0,
	"constant": 0, "variable": 0, "macro": 0, "class": 0, "interface": 0, "method": 1, "field": 1}

// NewPathIndex indexes a dependency graph's nodes (ReferenceGraphIndex)
// by the paths pe's users write.
func NewPathIndex(pe PathEcosystem, rows []db.ReferenceGraphIndexRow) *PathIndex {
	ix := &PathIndex{sep: pe.Sep, paths: map[string]uuid.UUID{}}
	rank := map[string]int{}
	for _, r := range rows {
		if list, ok := r.Reexports.([]any); ok {
			for _, p := range list {
				pair, ok := p.([]any)
				if !ok || len(pair) != 2 {
					continue
				}
				a, _ := pair[0].(string)
				b, _ := pair[1].(string)
				if a, b = pe.Alias(a), pe.Alias(b); a != "" && b != "" {
					ix.aliases = append(ix.aliases, [2]string{a, b})
				}
			}
		}
		if r.Kind == "file" || r.Kind == "package" {
			continue
		}
		for _, q := range pe.Paths(r) {
			if q == "" {
				continue
			}
			k, ok := pathKindRank[r.Kind]
			if !ok {
				k = 2
			}
			if prev, seen := rank[q]; !seen || k < prev {
				ix.paths[q], rank[q] = r.ID, k
			}
		}
	}
	return ix
}

// Resolve finds target's node, through re-exports up to a few deep.
func (ix *PathIndex) Resolve(target string) (uuid.UUID, bool) { return ix.resolveDepth(target, 0) }

func (ix *PathIndex) resolveDepth(t string, depth int) (uuid.UUID, bool) {
	if id, ok := ix.paths[t]; ok {
		return id, true
	}
	if depth >= 6 {
		return uuid.Nil, false
	}
	for _, a := range ix.aliases {
		from, to := a[0], a[1]
		var next string
		switch {
		case from == "*" || strings.HasSuffix(from, ix.sep+"*"):
			pf := strings.TrimSuffix(strings.TrimSuffix(from, "*"), ix.sep)
			pt := strings.TrimSuffix(strings.TrimSuffix(to, "*"), ix.sep)
			rest := t
			if pf != "" {
				r, ok := strings.CutPrefix(t, pf+ix.sep)
				if !ok {
					continue
				}
				rest = r
			}
			next = rest
			if pt != "" {
				next = pt + ix.sep + rest
			}
		case t == from:
			next = to
		case strings.HasPrefix(t, from+ix.sep):
			next = to + strings.TrimPrefix(t, from)
		default:
			continue
		}
		if next == t || next == "" {
			continue
		}
		if id, ok := ix.resolveDepth(next, depth+1); ok {
			return id, true
		}
	}
	return uuid.Nil, false
}
