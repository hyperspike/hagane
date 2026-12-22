package typescript

import (
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
)

// Entry points across files: after every file is parsed, linkEntries
// resolves the constants in entry specs and joins commands to parents in
// other modules (entrypoints.go), giving each entry and command node its
// final key. Nodes are declared, with provisional keys, while their file
// is parsed, since their references come from its syntax tree.

// fileEntries is what linkEntries needs of one file.
type fileEntries struct {
	rel   string
	mod   *resolve.Module
	table *constTable
	// yargs is set when the file imports yargs: its command modules are
	// commands even when nothing loads them.
	yargs bool
	items []*epItem // in declaration order
	// cmdExports are the commander commands the file exports or its
	// functions return, by name; modules its yargs command modules.
	cmdExports map[string]*cmdObj
	modules    map[string]*cmdObj
	links      []cmdLink
	dirs       []dirLink
}

// epItem is an entry or command node of the file.
type epItem struct {
	def   *resolve.Def
	kind  string
	spec  specExpr
	label string
	cmd   *cmdObj
}

// cmdLink adds the command the name path names in file (a yargs module
// when yargs is set) to parent.
type cmdLink struct {
	parent *cmdObj
	file   string
	path   []string
	yargs  bool
}

// dirLink adds the yargs command modules of dir to parent.
type dirLink struct {
	parent  *cmdObj
	dir     string
	recurse bool
}

type cmdEdge struct {
	file, src, dst string
	line           int
}

// maxCmdPaths caps the paths of one command reached through several
// parents.
const maxCmdPaths = 16

// linkEntries gives the entry and command nodes their final keys,
// qualified names and command parents. It returns the nodes' names by
// key, each provisional key's final keys (none for a node dropped, more
// than one for a command reached by several paths), and the contains
// edges from parent commands in other files.
func linkEntries(fes []*fileEntries) (names map[string]string, rename map[string][]string, edges []cmdEdge) {
	slices.SortFunc(fes, func(a, b *fileEntries) int { return strings.Compare(a.rel, b.rel) })
	byRel := map[string]*fileEntries{}
	cr := constResolver{}
	for _, fe := range fes {
		byRel[fe.rel] = fe
		cr[fe.rel] = fe.table
	}
	// Parents in other files.
	xp := map[*cmdObj][]*cmdObj{}
	join := func(parent, child *cmdObj) {
		if child == nil || child == parent || child.parent != nil || child.name == "" || slices.Contains(xp[child], parent) {
			return
		}
		xp[child] = append(xp[child], parent)
	}
	for _, fe := range fes {
		for _, l := range fe.links {
			join(l.parent, findCmd(byRel, l.file, l.path, l.yargs, 0))
		}
		for _, d := range fe.dirs {
			for _, m := range fes {
				if !cmdDirFile(m.rel, d.dir, d.recurse) {
					continue
				}
				c := m.modules[""]
				if c == nil {
					c = m.modules["default"]
				}
				join(d.parent, c)
			}
		}
	}
	// A command module nothing loads, in a file without yargs, is none.
	dropMemo := map[*cmdObj]bool{}
	var dropped func(o *cmdObj, depth int) bool
	dropped = func(o *cmdObj, depth int) bool {
		if v, ok := dropMemo[o]; ok {
			return v
		}
		v := false
		switch {
		case depth > 64:
		case o.parent != nil:
			v = dropped(o.parent, depth+1)
		case o.module:
			v = len(xp[o]) == 0 && !o.fe.yargs
		}
		dropMemo[o] = v
		return v
	}
	memo := map[*cmdObj][]string{}
	visiting := map[*cmdObj]bool{}
	var paths func(o *cmdObj) []string
	paths = func(o *cmdObj) []string {
		if ps, ok := memo[o]; ok {
			return ps
		}
		if visiting[o] {
			return nil
		}
		visiting[o] = true
		var parents []*cmdObj
		if o.parent != nil {
			parents = append(parents, o.parent)
		}
		parents = append(parents, xp[o]...)
		var out []string
		if len(parents) == 0 {
			out = []string{o.name}
		}
		for _, p := range parents {
			for _, pp := range paths(p) {
				out = append(out, joinWords(pp, o.name))
			}
		}
		visiting[o] = false
		slices.Sort(out)
		out = slices.Compact(out)
		if len(out) > maxCmdPaths {
			out = out[:maxCmdPaths]
		}
		memo[o] = out
		return out
	}
	names, rename = map[string]string{}, map[string][]string{}
	defs := map[*cmdObj]map[string]*resolve.Def{}
	for _, fe := range fes {
		used := map[string]int{}
		unique := func(key string) string {
			used[key]++
			if n := used[key]; n > 1 {
				key += "#" + strconv.Itoa(n)
			}
			return key
		}
		drop := map[*resolve.Def]bool{}
		for _, it := range fe.items {
			old := it.def.Key
			if it.cmd == nil {
				spec := cr.render(fe.rel, it.spec)
				key := unique(fe.rel + "::" + it.kind + ":" + spec + " " + it.label)
				it.def.Key, it.def.Name, it.def.Qualified = key, key, spec
				names[key] = clipName(it.label)
				rename[old] = []string{key}
				continue
			}
			o := it.cmd
			var ps []string
			if !dropped(o, 0) {
				for _, p := range paths(o) {
					if p != "" {
						ps = append(ps, p)
					}
				}
			}
			if len(ps) == 0 {
				drop[it.def] = true
				rename[old] = nil
				continue
			}
			defs[o] = map[string]*resolve.Def{}
			for i, p := range ps {
				d := it.def
				if i > 0 {
					c := *it.def
					c.Uses = slices.Clone(it.def.Uses)
					c.Attrs = maps.Clone(it.def.Attrs)
					d = &c
					fe.mod.Defs = append(fe.mod.Defs, d)
				}
				key := unique(fe.rel + "::" + extract.CommandKind + ":" + p)
				d.Key, d.Name, d.Qualified, d.Parent = key, key, p, nil
				names[key] = clipName(o.name)
				rename[old] = append(rename[old], key)
				defs[o][p] = d
			}
		}
		if len(drop) > 0 {
			fe.mod.Defs = slices.DeleteFunc(fe.mod.Defs, func(d *resolve.Def) bool { return drop[d] })
		}
	}
	// Parents: in the file, the nearest named command up the chain; in
	// other files, contains edges.
	named := func(o *cmdObj) *cmdObj {
		for i := 0; o != nil && i < 64; o, i = o.parent, i+1 {
			if o.name != "" {
				return o
			}
		}
		return nil
	}
	for _, fe := range fes {
		for _, it := range fe.items {
			o := it.cmd
			if o == nil || defs[o] == nil {
				continue
			}
			for _, p := range slices.Sorted(maps.Keys(defs[o])) {
				d := defs[o][p]
				pp := strings.TrimSuffix(strings.TrimSuffix(p, o.name), " ")
				if q := named(o.parent); q != nil {
					d.Parent = defs[q][pp]
				}
				for _, x := range xp[o] {
					if q := named(x); q != nil {
						if pd := defs[q][pp]; pd != nil {
							edges = append(edges, cmdEdge{file: q.fe.rel, src: pd.Key, dst: d.Key, line: d.StartLine})
						}
					}
				}
			}
		}
	}
	return names, rename, edges
}

func joinWords(a, b string) string {
	switch {
	case b == "":
		return a
	case a == "":
		return b
	}
	return a + " " + b
}

// render is a spec's text, each part its constant's value when that
// resolves.
func (cr constResolver) render(file string, s specExpr) string {
	var b strings.Builder
	for _, p := range s {
		if p.v != nil {
			if v, ok := cr.str(file, p.v, nil, 0); ok {
				b.WriteString(v)
				continue
			}
		}
		b.WriteString(p.text)
	}
	out := b.String()
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

// findCmd is the command a name path names in file: a commander command
// it exports or a function of it returns, or a yargs command module,
// through its imports and export * re-exports.
func findCmd(byRel map[string]*fileEntries, file string, p []string, yargs bool, depth int) *cmdObj {
	fe := byRel[file]
	if fe == nil || depth > maxConstDepth {
		return nil
	}
	tbl := fe.cmdExports
	if yargs {
		tbl = fe.modules
	}
	if o := tbl[strings.Join(p, ".")]; o != nil {
		return o
	}
	if len(p) == 0 {
		return nil
	}
	if li, ok := fe.table.imports[p[0]]; ok {
		return findCmd(byRel, li.target, append(append([]string{}, li.names...), p[1:]...), yargs, depth+1)
	}
	for _, s := range fe.table.stars {
		if o := findCmd(byRel, s, p, yargs, depth+1); o != nil {
			return o
		}
	}
	return nil
}

// cmdDirFile reports whether commandDir(dir) loads the file rel.
func cmdDirFile(rel, dir string, recurse bool) bool {
	switch path.Ext(rel) {
	case ".js", ".cjs", ".mjs", ".ts", ".cts", ".mts":
	default:
		return false
	}
	if strings.HasSuffix(rel, ".d.ts") {
		return false
	}
	if recurse {
		return dir == "." || strings.HasPrefix(rel, dir+"/")
	}
	return path.Dir(rel) == dir
}

// renameRefs moves refs from entry and command nodes' provisional keys
// to their final ones.
func renameRefs(refs []extract.Ref, rename map[string][]string) []extract.Ref {
	if len(rename) == 0 {
		return refs
	}
	out := make([]extract.Ref, 0, len(refs))
	for _, r := range refs {
		keys, ok := rename[r.Src]
		if !ok {
			out = append(out, r)
			continue
		}
		for _, k := range keys {
			r.Src = k
			out = append(out, r)
		}
	}
	return out
}

// commandEdges adds the contains edges from parent commands to
// subcommands in other files, between nodes the resolver kept.
func commandEdges(files []codegraph.File, edges []cmdEdge) []codegraph.File {
	if len(edges) == 0 {
		return files
	}
	idx := map[string]int{}
	keys := map[string]bool{}
	for i, f := range files {
		idx[f.Path] = i
		for _, n := range f.Nodes {
			keys[n.Key] = true
		}
	}
	touched := map[int]bool{}
	for _, e := range edges {
		i, ok := idx[e.file]
		if !ok || !keys[e.src] || !keys[e.dst] || e.src == e.dst {
			continue
		}
		if slices.ContainsFunc(files[i].Edges, func(x codegraph.Edge) bool {
			return x.Src == e.src && x.Dst == e.dst && x.Kind == "contains"
		}) {
			continue
		}
		files[i].Edges = append(files[i].Edges, codegraph.Edge{Src: e.src, Dst: e.dst, Kind: "contains",
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: e.line})
		touched[i] = true
	}
	for i := range touched {
		slices.SortFunc(files[i].Edges, func(a, b codegraph.Edge) int {
			if x := strings.Compare(a.Src, b.Src); x != 0 {
				return x
			}
			if x := strings.Compare(a.Dst, b.Dst); x != 0 {
				return x
			}
			return strings.Compare(a.Kind, b.Kind)
		})
	}
	return files
}
