// Package asn1 extracts ASN.1 module notation (X.680; `.asn`, `.asn1`)
// into the code graph: a node per module and per type, value, value set,
// information object class, object and object set assignment, with the
// module's imports and the references between assignments.
//
// The parser is hand-written and structural: it lexes the notation, finds
// module headers and splits each body into assignments at `::=`, which is
// enough for names, kinds, signatures and references without a full
// grammar. Constraints, tagging and X.208 macros are not interpreted;
// macro definitions are skipped. Files without a module header, such as
// the Linux kernel's, are read as one list of assignments.
//
// IMPORTS resolve to modules by name across the corpus, preferring an OID
// match when both sides state one. A reference resolves to a local
// assignment or, through its import, to the module that defines it, and
// otherwise gives no edge. See docs/decisions/extraction-coverage.md.
package asn1

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

const (
	// MaxSource is the largest file parsed; larger ones are skipped with a
	// warning.
	MaxSource    = 4 << 20
	maxSummary   = 1000
	maxSignature = 300
	confCertain  = 100
	confAmbig    = 25
	maxAmbiguous = 3
	// maxAlias bounds how many class aliases (A ::= B ::= CLASS) are
	// followed.
	maxAlias = 8
)

// Extractor is the ASN.1 extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "asn1" }

func isASN1(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext == ".asn" || ext == ".asn1"
}

// Extract implements extract.Extractor.
func (Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, isASN1, func(rel string) error { paths = append(paths, rel); return nil }); err != nil {
		return nil, nil, err
	}
	var (
		parsed   []*parsedFile
		warnings []string
	)
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		src, err := fs.ReadFile(fsys, rel)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		if len(src) > MaxSource {
			warnings = append(warnings, fmt.Sprintf("%s: skipped, larger than %d bytes", rel, MaxSource))
			continue
		}
		parsed = append(parsed, parse(rel, src))
	}
	c := newCorpus(parsed)
	c.resolveImports()
	c.classify()
	files := make([]codegraph.File, 0, len(parsed))
	for _, f := range parsed {
		files = append(files, c.emit(f))
	}
	slices.SortFunc(files, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
	return files, warnings, nil
}

type corpus struct {
	files   []*parsedFile
	modules map[string][]*module // by name, in path order
}

func newCorpus(files []*parsedFile) *corpus {
	c := &corpus{files: files, modules: map[string][]*module{}}
	for _, f := range files {
		for _, m := range f.modules {
			if m.name != "" {
				c.modules[m.name] = append(c.modules[m.name], m)
			}
		}
	}
	return c
}

// resolveImports finds each import's module: by name, narrowed by OID when
// both sides state one, then to the modules that define every imported
// symbol. One is extracted; two or three are ambiguous; more are dropped.
func (c *corpus) resolveImports() {
	for _, f := range c.files {
		for _, m := range f.modules {
			for _, imp := range m.imports {
				var cands []*module
				for _, t := range c.modules[imp.module] {
					if t != m {
						cands = append(cands, t)
					}
				}
				if imp.oid != "" {
					if same := filter(cands, func(t *module) bool { return t.oid == imp.oid }); len(same) > 0 {
						cands = same
					}
				}
				if len(cands) > 1 {
					if def := filter(cands, func(t *module) bool { return definesAll(t, imp.symbols) }); len(def) > 0 {
						cands = def
					}
				}
				if len(cands) > maxAmbiguous {
					continue
				}
				imp.targets, imp.amb = cands, len(cands) > 1
			}
		}
	}
}

func filter(ms []*module, keep func(*module) bool) []*module {
	var out []*module
	for _, m := range ms {
		if keep(m) {
			out = append(out, m)
		}
	}
	return out
}

func definesAll(m *module, symbols []string) bool {
	for _, s := range symbols {
		if m.byName[s] == nil && m.importOf[s] == nil {
			return false
		}
	}
	return true
}

// lookup resolves a reference in m: a local assignment, else the imported
// one through its module (following re-exports). ambiguous is set when the
// import was ambiguous or several modules define the name.
func (c *corpus) lookup(m *module, name string) (targets []*assignment, ambiguous bool) {
	return c.find(m, name, map[*module]bool{})
}

func (c *corpus) find(m *module, name string, seen map[*module]bool) ([]*assignment, bool) {
	if seen[m] {
		return nil, false
	}
	seen[m] = true
	if a := m.byName[name]; a != nil {
		return []*assignment{a}, false
	}
	imp := m.importOf[name]
	if imp == nil {
		return nil, false
	}
	return c.through(imp.targets, imp.amb, name, seen)
}

func (c *corpus) through(mods []*module, amb bool, name string, seen map[*module]bool) ([]*assignment, bool) {
	var out []*assignment
	for _, t := range mods {
		r, a := c.find(t, name, seen)
		out = append(out, r...)
		amb = amb || a
	}
	if len(out) > maxAmbiguous {
		return nil, false
	}
	return out, amb || len(out) > 1
}

// external resolves Mod.name written in m. ok is false when Mod names no
// module, so the caller treats Mod as an ordinary reference.
func (c *corpus) external(m *module, mod, name string) (targets []*assignment, ambiguous, ok bool) {
	if imp := m.fromModule[mod]; imp != nil {
		t, a := c.through(imp.targets, imp.amb, name, map[*module]bool{})
		return t, a, true
	}
	mods := c.modules[mod]
	if len(mods) == 0 {
		return nil, false, false
	}
	if len(mods) > maxAmbiguous {
		return nil, false, true
	}
	t, a := c.through(mods, len(mods) > 1, name, map[*module]bool{})
	return t, a, true
}

// classify sets each assignment's kind. Case and governor give the form;
// a class is a CLASS definition or an alias of one, and a governor that is
// a class makes an object or object set.
func (c *corpus) classify() {
	var all []*assignment
	for _, f := range c.files {
		for _, m := range f.modules {
			for _, a := range m.assigns {
				all = append(all, a)
				if a.gov == a.eq {
					a.kind = "type"
					if r := f.at(a.eq + 1); r.is("CLASS") || r.is("TYPE-IDENTIFIER") || r.is("ABSTRACT-SYNTAX") {
						a.kind = "class"
					}
				}
			}
		}
	}
	for range maxAlias {
		changed := false
		for _, a := range all {
			if a.kind != "type" {
				continue
			}
			if a.alias() {
				if c.isClass(a.mod, a.eq+1, a.end, 0, 0) {
					a.kind, changed = "class", true
				}
			}
		}
		if !changed {
			break
		}
	}
	for _, a := range all {
		if a.gov == a.eq {
			continue
		}
		upper := a.name[0] >= 'A' && a.name[0] <= 'Z'
		class := c.isClass(a.mod, a.gov, a.eq, a.eq+1, a.end)
		switch {
		case class && upper:
			a.kind = "object_set"
		case class:
			a.kind = "object"
		case upper:
			a.kind = "value_set"
		default:
			a.kind = "value"
		}
	}
}

// alias reports whether a's right-hand side is only a reference,
// `Name`, `Name{...}` or `Mod.Name`.
func (a *assignment) alias() bool {
	f := a.mod.file
	switch n := a.end - a.eq - 1; {
	case n == 1:
		return true
	case n == 3 && f.toks[a.eq+2].is("."):
		return true
	case n > 2 && f.toks[a.eq+2].is("{"):
		return f.match(a.eq+2, a.end) == a.end-1
	}
	return false
}

// isClass reports whether the governor or alias in [j, hi) names an
// information object class. An unresolved all-capitals name counts when
// the right-hand side [lo, end) sets fields (&id), as only objects do.
func (c *corpus) isClass(m *module, j, hi, lo, end int) bool {
	toks := m.file.toks
	t := toks[j]
	if t.is("TYPE-IDENTIFIER") || t.is("ABSTRACT-SYNTAX") {
		return true
	}
	if !t.upper() {
		return false
	}
	var targets []*assignment
	resolved := false
	if j+2 < hi && toks[j+1].is(".") && toks[j+2].ref() {
		var ok bool
		targets, _, ok = c.external(m, t.text, toks[j+2].text)
		resolved = ok
		t = toks[j+2]
		j += 2
	}
	if !resolved {
		targets, _ = c.lookup(m, t.text)
	}
	if j+1 < hi && toks[j+1].is(".") {
		return false // a field of a class is a type or value
	}
	for _, a := range targets {
		if a.kind == "class" {
			return true
		}
	}
	if len(targets) > 0 || !allCaps(t.text) {
		return false
	}
	for k := lo; k < end; k++ {
		if toks[k].kind == tField {
			return true
		}
	}
	return false
}

func (m *module) key(name string) string {
	if m.name == "" {
		return m.file.path + "::" + name
	}
	return m.file.path + "::" + m.name + "." + name
}

func (m *module) qual(name string) string {
	if m.name == "" {
		return name
	}
	return m.name + "." + name
}

type emitter struct {
	file  codegraph.File
	keys  map[string]bool
	edges map[[3]string]codegraph.Edge
}

func (e *emitter) node(n codegraph.Node) {
	if e.keys[n.Key] {
		return
	}
	e.keys[n.Key] = true
	e.file.Nodes = append(e.file.Nodes, n)
}

func (e *emitter) edge(src, dst, kind string, amb bool, line int) {
	if src == dst {
		return
	}
	prov, conf := codegraph.ProvenanceExtracted, confCertain
	if amb {
		prov, conf = codegraph.ProvenanceAmbiguous, confAmbig
	}
	id := [3]string{src, dst, kind}
	if prev, ok := e.edges[id]; ok && (prev.Confidence > conf || prev.Confidence == conf && prev.Line <= line) {
		return
	}
	e.edges[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: prov, Confidence: conf, Line: line}
}

// emit builds a file's nodes and edges.
func (c *corpus) emit(f *parsedFile) codegraph.File {
	e := &emitter{file: codegraph.File{Path: f.path, Language: "asn1"}, keys: map[string]bool{}, edges: map[[3]string]codegraph.Edge{}}
	e.node(codegraph.Node{Key: f.path, Kind: "file", Name: path.Base(f.path), StartLine: 1, EndLine: f.lines})
	for _, m := range f.modules {
		owner := f.path
		if m.name != "" {
			owner = f.path + "::" + m.name
			n := codegraph.Node{Key: owner, Kind: "module", Name: m.name, QualifiedName: m.name, StartLine: m.line,
				EndLine: max(m.endLine, m.line), Signature: m.sig, Summary: m.summary}
			if m.oid != "" || m.tags != "" {
				n.Attrs = map[string]any{}
				if m.oid != "" {
					n.Attrs["oid"] = m.oid
				}
				if m.tags != "" {
					n.Attrs["tags"] = m.tags
				}
			}
			e.node(n)
			e.edge(f.path, owner, "contains", false, m.line)
			for _, imp := range m.imports {
				for _, t := range imp.targets {
					e.edge(owner, t.file.path+"::"+t.name, "imports", imp.amb, imp.line)
				}
			}
		}
		for _, a := range m.assigns {
			key := m.key(a.name)
			n := codegraph.Node{Key: key, Kind: a.kind, Name: a.name, QualifiedName: m.qual(a.name), StartLine: a.line,
				EndLine: max(a.endLine, a.line), Signature: a.sig, Summary: a.summary}
			if len(a.params) > 0 {
				n.Attrs = map[string]any{"parameters": a.params}
			}
			e.node(n)
			e.edge(owner, key, "contains", false, a.line)
			c.references(e, a, key)
		}
	}
	for _, ed := range e.edges {
		e.file.Edges = append(e.file.Edges, ed)
	}
	slices.SortFunc(e.file.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(e.file.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		if x := strings.Compare(a.Dst, b.Dst); x != 0 {
			return x
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return e.file
}

// references adds an edge from a to each assignment its parameters,
// governor and right-hand side name. Component names, named numbers,
// dummy parameters, field names and WITH SYNTAX words are not references.
func (c *corpus) references(e *emitter, a *assignment, key string) {
	m := a.mod
	toks := m.file.toks
	dummy := map[string]bool{}
	for _, p := range a.params {
		dummy[p] = true
	}
	add := func(targets []*assignment, amb bool, line int) {
		for _, t := range targets {
			e.edge(key, t.mod.key(t.name), "references", amb, line)
		}
	}
	for i := a.lhs + 1; i < a.end; i++ {
		t := toks[i]
		if i == a.eq || !t.ref() || dummy[t.text] {
			if t.is("WITH") && i+2 < a.end && toks[i+1].is("SYNTAX") && toks[i+2].is("{") {
				if j := m.file.match(i+2, a.end); j > 0 {
					i = j
				}
			}
			continue
		}
		var prev, next token
		if i > 0 {
			prev = toks[i-1]
		}
		if i+1 < len(toks) {
			next = toks[i+1]
		}
		if prev.is(".") || prev.is("@") {
			continue
		}
		if t.upper() && next.is(".") && i+2 < a.end && toks[i+2].ref() {
			if targets, amb, ok := c.external(m, t.text, toks[i+2].text); ok {
				add(targets, amb, t.line)
				i += 2
				continue
			}
		}
		if t.lower() {
			if next.is("(") || next.is("<") {
				continue // named number or bit, or a selection type
			}
			if (prev.is("{") || prev.is(",") || prev.is("[[")) && typeStart(next) && !valueWords[next.text] {
				continue // component name
			}
		}
		targets, amb := c.lookup(m, t.text)
		add(targets, amb, t.line)
	}
}
