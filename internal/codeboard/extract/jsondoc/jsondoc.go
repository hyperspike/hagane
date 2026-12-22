// Package jsondoc extracts JSON files into the code graph. Every `.json`
// file the YAML extractor does not claim (OpenAPI) gets a file node, so
// links into it resolve. Recognised files get more:
//
//   - package.json: the entry points (main, module, types, bin, exports)
//     are references, and so are the scripts its `scripts` run.
//   - tsconfig.json and jsconfig.json (and tsconfig.*.json): `extends` and
//     `references[].path` are imports. Comments and trailing commas are
//     accepted.
//   - JSON Schema (a top-level `$schema`): `$defs` and `definitions`
//     entries are `schema` nodes keyed by JSON Pointer
//     (`schemas/user.json::/$defs/Address`), and `$ref`s are references.
//
// See docs/decisions/extraction-coverage.md.
package jsondoc

import (
	"context"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

// Extractor is the JSON extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "json" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// maxParse bounds the files read for more than a file node: larger JSON is
// data or lock files.
const maxParse = 4 << 20

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		// Cedar's JSON schemas belong to the Cedar extractor.
		return strings.EqualFold(path.Ext(name), ".json") && !strings.HasSuffix(name, ".cedarschema.json")
	},
		func(rel string) error {
			paths = append(paths, rel)
			return nil
		}); err != nil {
		return nil, nil, nil, err
	}
	var (
		files []codegraph.File
		refs  []extract.Ref
	)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		st, err := fs.Stat(fsys, p)
		if err != nil {
			continue
		}
		var src []byte
		if st.Size() <= maxParse {
			if src, err = fs.ReadFile(fsys, p); err != nil {
				continue
			}
			if yaml.ClaimsJSON(src) {
				continue
			}
		}
		f, r := extractFile(p, src)
		files = append(files, f)
		refs = append(refs, r...)
	}
	return files, refs, nil, nil
}

type doc struct {
	rel, dir string
	f        codegraph.File
	refs     []extract.Ref
	defs     []span // schema nodes, for attributing $refs
}

type span struct {
	key        string
	start, end int // byte offsets
}

func extractFile(rel string, src []byte) (codegraph.File, []extract.Ref) {
	lines := strings.Count(string(src), "\n")
	if len(src) > 0 && src[len(src)-1] != '\n' {
		lines++
	}
	d := &doc{rel: rel, dir: path.Dir(rel), f: codegraph.File{Path: rel, Language: "json",
		Nodes: []codegraph.Node{{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: max(lines, 1)}}}}
	if src == nil {
		return d.f, nil
	}
	root, err := parseJSON(string(src))
	if err != nil || root.kind != 'o' {
		return d.f, nil
	}
	base := path.Base(rel)
	switch {
	case base == "package.json":
		d.packageJSON(root)
	case base == "tsconfig.json" || base == "jsconfig.json" || strings.HasPrefix(base, "tsconfig.") && strings.HasSuffix(base, ".json"):
		d.tsconfig(root)
	case root.get("$schema") != nil:
		d.schema(root)
	default:
		if db, ok := isDashboard(root); ok {
			d.dashboard(db)
		}
	}
	slices.SortFunc(d.f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(d.f.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		return strings.Compare(a.Dst, b.Dst)
	})
	return d.f, d.refs
}

// local joins a relative path to the file's directory; ok is false for
// URLs, absolute paths, package names and paths leaving the repository.
func (d *doc) local(p string, mustBeRelative bool) (string, bool) {
	if p == "" || strings.Contains(p, "://") || path.IsAbs(p) || strings.ContainsAny(p, "*?") {
		return "", false
	}
	if mustBeRelative && !strings.HasPrefix(p, "./") && !strings.HasPrefix(p, "../") {
		return "", false
	}
	t := path.Join(d.dir, p)
	if t == ".." || strings.HasPrefix(t, "../") {
		return "", false
	}
	return t, true
}

func (d *doc) ref(kind string, v *value, p, frag string) {
	d.refs = append(d.refs, extract.Ref{Src: d.rel, Kind: kind, Line: v.line, Path: p, Fragment: frag})
}

// packageJSON references a package's entry points and what its scripts
// run.
func (d *doc) packageJSON(root *value) {
	var leaves func(v *value)
	leaves = func(v *value) {
		switch v.kind {
		case 's':
			if t, ok := d.local(v.str, false); ok {
				d.ref("references", v, t, "")
			}
		case 'o':
			for _, k := range v.keys {
				leaves(v.obj[k])
			}
		case 'a':
			for _, x := range v.arr {
				leaves(x)
			}
		}
	}
	for _, k := range []string{"main", "module", "types", "typings", "bin", "exports", "browser"} {
		if v := root.get(k); v != nil {
			leaves(v)
		}
	}
	d.npmDependencies(root)
	if scripts := root.get("scripts"); scripts != nil {
		for _, k := range scripts.keys {
			s, ok := scripts.obj[k].text()
			if !ok {
				continue
			}
			d.refs = append(d.refs, extract.Ref{Src: d.rel, Kind: "references", Line: scripts.obj[k].line, Command: s})
			for _, t := range extract.CommandTargets(s) {
				if p, ok := d.local(t.Path, false); ok {
					d.ref("references", scripts.obj[k], p, "")
				}
			}
		}
	}
}

// tsconfig imports the configurations it extends and the projects it
// references.
func (d *doc) tsconfig(root *value) {
	ext := root.get("extends")
	var exts []*value
	switch {
	case ext == nil:
	case ext.kind == 'a':
		exts = ext.arr
	default:
		exts = []*value{ext}
	}
	for _, e := range exts {
		s, ok := e.text()
		if !ok {
			continue
		}
		if t, ok := d.local(s, true); ok {
			if !strings.HasSuffix(t, ".json") {
				t += ".json"
			}
			d.ref("imports", e, t, "")
		}
	}
	if refs := root.get("references"); refs != nil {
		for _, r := range refs.arr {
			s, ok := r.get("path").text()
			if !ok {
				continue
			}
			if t, ok := d.local(s, false); ok {
				if !strings.HasSuffix(t, ".json") {
					t = path.Join(t, "tsconfig.json")
				}
				d.ref("imports", r, t, "")
			}
		}
	}
}

// pointer escapes a JSON Pointer segment (RFC 6901).
func pointer(seg string) string {
	return strings.ReplaceAll(strings.ReplaceAll(seg, "~", "~0"), "/", "~1")
}

// schema records a JSON Schema's definitions and its $refs.
func (d *doc) schema(root *value) {
	if desc, ok := root.get("description").text(); ok {
		d.f.Nodes[0].Summary = clip(desc, 2000)
	} else if t, ok := root.get("title").text(); ok {
		d.f.Nodes[0].Summary = clip(t, 2000)
	}
	for _, defs := range []string{"$defs", "definitions"} {
		obj := root.get(defs)
		if obj == nil || obj.kind != 'o' {
			continue
		}
		for _, name := range obj.keys {
			v := obj.obj[name]
			key := d.rel + "::/" + defs + "/" + pointer(name)
			n := codegraph.Node{Key: key, Kind: "schema", Name: name, StartLine: v.line, EndLine: v.line}
			if desc, ok := v.get("description").text(); ok {
				n.Summary = clip(desc, 2000)
			} else if t, ok := v.get("title").text(); ok {
				n.Summary = clip(t, 2000)
			}
			if t, ok := v.get("type").text(); ok {
				n.Signature = t
			}
			d.f.Nodes = append(d.f.Nodes, n)
			d.f.Edges = append(d.f.Edges, codegraph.Edge{Src: d.rel, Dst: key, Kind: "contains",
				Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: v.line})
			d.defs = append(d.defs, span{key, v.start, end(v)})
		}
	}
	d.schemaRefs(root)
}

// end is the offset of a value's last nested value (an approximation of
// its end, enough to attribute $refs inside it).
func end(v *value) int {
	e := v.start
	for _, k := range v.keys {
		e = max(e, end(v.obj[k]))
	}
	for _, x := range v.arr {
		e = max(e, end(x))
	}
	return e
}

// schemaRefs references every $ref, from the innermost definition it
// sits in, else the file.
func (d *doc) schemaRefs(v *value) {
	switch v.kind {
	case 'o':
		for _, k := range v.keys {
			x := v.obj[k]
			if k == "$ref" {
				if s, ok := x.text(); ok {
					d.schemaRef(s, x)
				}
				continue
			}
			d.schemaRefs(x)
		}
	case 'a':
		for _, x := range v.arr {
			d.schemaRefs(x)
		}
	}
}

func (d *doc) schemaRef(s string, v *value) {
	src := d.rel
	best := -1
	for _, sp := range d.defs {
		if sp.start <= v.start && v.start <= sp.end && (best < 0 || sp.end-sp.start < best) {
			src, best = sp.key, sp.end-sp.start
		}
	}
	file, frag, _ := strings.Cut(s, "#")
	target := d.rel
	if file != "" {
		t, ok := d.local(file, false)
		if !ok {
			return
		}
		target = t
	}
	if frag == "" && file == "" {
		return
	}
	if target == d.rel {
		// Same document: the definition node, when the pointer names one.
		dst := d.rel + "::" + frag
		if dst == src || !slices.ContainsFunc(d.f.Nodes, func(n codegraph.Node) bool { return n.Key == dst }) ||
			slices.ContainsFunc(d.f.Edges, func(e codegraph.Edge) bool { return e.Src == src && e.Dst == dst && e.Kind == "references" }) {
			return
		}
		d.f.Edges = append(d.f.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: "references",
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: v.line})
		return
	}
	d.refs = append(d.refs, extract.Ref{Src: src, Kind: "references", Line: v.line, Path: target, Fragment: frag})
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// npmDependencies gives the package a node, which imports the packages it
// declares (docs/decisions/package-manifests.md): dependencies, and dev,
// peer and optional ones with their scope. package-lock.json pins their
// versions (internal/extract/manifest).
func (d *doc) npmDependencies(root *value) {
	src := d.rel
	if name, ok := root.get("name").text(); ok && extract.DependencyName(name) {
		src = d.rel + "::" + name
		line := root.get("name").line
		d.f.Nodes = append(d.f.Nodes, codegraph.Node{Key: src, Kind: "package", Name: name, QualifiedName: name,
			StartLine: line, EndLine: line, Attrs: map[string]any{"manifest": true}})
		d.f.Edges = append(d.f.Edges, codegraph.Edge{Src: d.rel, Dst: src, Kind: "contains", Provenance: codegraph.ProvenanceExtracted,
			Confidence: 100, Line: line})
	}
	for _, sec := range []struct{ key, scope string }{{"dependencies", ""}, {"devDependencies", extract.ScopeDev},
		{"peerDependencies", "peer"}, {"optionalDependencies", "optional"}} {
		deps := root.get(sec.key)
		if deps == nil || deps.kind != 'o' {
			continue
		}
		for _, name := range deps.keys {
			v := deps.obj[name]
			version, _ := v.text()
			if strings.HasPrefix(version, "file:") || strings.HasPrefix(version, "link:") || strings.HasPrefix(version, "workspace:") {
				continue // a local package, not a dependency
			}
			if !extract.DependencyName(name) {
				continue
			}
			d.refs = append(d.refs, extract.Ref{Src: src, Kind: "imports", Line: v.line, Dep: &extract.Dependency{
				Ecosystem: extract.EcoNPM, Name: name, Manifest: d.rel, Version: version, Scope: sec.scope}})
		}
	}
}
