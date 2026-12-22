// Package x86asm extracts x86 assembly in NASM and MASM syntax (`.asm`,
// `.nasm`, and the `.inc` and `.mac` files they include) into the code
// graph. Each file's dialect is guessed from its directives (`section`,
// `global`, `%macro` against `PROC`, `.MODEL`, `PUBLIC`), since both use
// `.asm`.
//
// Nodes are keyed by file (`boot/start.asm::_start`): a `function` per
// MASM PROC and per code label that is global or called, a `label` per
// other code label, a `variable` per data label, a `constant` per EQU, a
// `macro` per %macro or MACRO, and a `struct` with `field`s per struc or
// STRUCT. Local labels (`.loop`, `@@`, labels inside a PROC) belong to
// their label or PROC. Summaries are the `;` comments above.
//
// Edges: `calls` for call, INVOKE, a jmp to another label (a tail call)
// and macro invocations; `references` for conditional branches and
// operands naming symbols (`[table + rax*8]`, `dd handler`); `imports` for
// %include and INCLUDE. Names resolve in the file, then the files it
// includes, then through `extern` to another file's `global` (extracted
// when unique), then to C: a global `defines` the C prototype of its name
// and a call to an extern the C definition (extract.Ref.CSymbol). MASM
// names fall back to a case-insensitive match. Data values, strings and
// constants' values are never read into the graph. See
// docs/decisions/extraction-coverage.md.
package x86asm

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the NASM and MASM extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "x86asm" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, refs, w, err := x.ExtractRefs(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	return extract.Link(opts, files, refs), w, nil
}

const (
	maxFile      = 4 << 20
	maxInclude   = 16
	confCertain  = 100
	confUnique   = 60
	confAmbig    = 25
	maxAmbiguous = 3
)

func isSource(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".asm", ".nasm":
		return true
	}
	return false
}

func isInclude(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".inc", ".mac":
		return true
	}
	return false
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var srcs, incs []string
	if err := extract.WalkFiles(fsys, opts, func(n string) bool { return isSource(n) || isInclude(n) },
		func(rel string) error {
			if isSource(rel) {
				srcs = append(srcs, rel)
			} else {
				incs = append(incs, rel)
			}
			return nil
		}); err != nil {
		return nil, nil, nil, err
	}
	if len(srcs) == 0 {
		return nil, nil, nil, nil
	}
	c := &corpus{byPath: map[string]*file{}, all: append(slices.Clone(srcs), incs...), counts: map[string]int{}, src: map[string]string{}}
	var warnings []string
	read := func(rel string) {
		if c.byPath[rel] != nil {
			return
		}
		src, err := fs.ReadFile(fsys, rel)
		switch {
		case err != nil:
			warnings = append(warnings, rel+": "+err.Error())
			return
		case len(src) > maxFile:
			warnings = append(warnings, fmt.Sprintf("%s: skipped, larger than %d bytes", rel, maxFile))
			return
		case !utf8.Valid(src):
			src = []byte(strings.ToValidUTF8(string(src), "?"))
		}
		lang := dialect(string(src))
		if lang == "" {
			lang = c.majority()
		}
		f := scan(rel, string(src), lang, nil)
		c.byPath[rel] = f
		c.files = append(c.files, f)
		c.src[rel] = string(src)
	}
	// Each dialect's count of sources that state it, for files that do
	// not.
	for _, p := range srcs {
		if src, err := fs.ReadFile(fsys, p); err == nil && len(src) <= maxFile {
			if d := dialect(string(src)); d != "" {
				c.counts[d]++
			}
		}
	}
	for _, p := range srcs {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		read(p)
	}
	// .inc files beside the sources, and any a source includes.
	asmDirs := map[string]bool{}
	for _, p := range srcs {
		asmDirs[path.Dir(p)] = true
	}
	for _, p := range incs {
		if asmDirs[path.Dir(p)] {
			read(p)
		}
	}
	for i := 0; i < len(c.files); i++ {
		f := c.files[i]
		for _, in := range f.includes {
			if t, _ := c.resolveInclude(f, in.path); t != "" && isInclude(t) {
				read(t)
			}
		}
	}
	// Macros that declare procedures (DOS's `procedure`): with any, the
	// files are read again so their invocations declare them.
	decls := map[string]*declMacro{}
	for _, f := range c.files {
		for _, x := range f.order {
			if x.kind == kMacro && x.decl != nil && (x.decl.proc >= 0 || x.decl.end >= 0) {
				if k := declKey(f.lang, x.name); decls[k] == nil {
					decls[k] = x.decl
				}
			}
		}
	}
	if len(decls) > 0 {
		for i, f := range c.files {
			g := scan(f.rel, c.src[f.rel], f.lang, decls)
			c.files[i], c.byPath[f.rel] = g, g
		}
	}
	c.src = nil
	slices.SortFunc(c.files, func(a, b *file) int { return strings.Compare(a.rel, b.rel) })
	out, refs := c.link()
	return out, refs, warnings, nil
}

type corpus struct {
	files  []*file
	byPath map[string]*file
	all    []string // every source and include path
	counts map[string]int
	src    map[string]string // until the second pass
	// globals maps exported names to their symbols, and lower to the
	// lower-cased names (for MASM).
	globals, lower map[string][]*sym
}

// majority is the dialect most sources state; NASM on a tie.
func (c *corpus) majority() string {
	if c.counts[masm] > c.counts[nasm] {
		return masm
	}
	return nasm
}

// resolveInclude finds an included path: relative to the including file,
// then to the repository root, then by unique path suffix (inferred).
func (c *corpus) resolveInclude(f *file, p string) (string, bool) {
	p = strings.ReplaceAll(p, "\\", "/")
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "%") || strings.Contains(p, "$") {
		return "", false
	}
	has := func(t string) bool { return slices.Contains(c.all, t) }
	for _, base := range []string{path.Dir(f.rel), "."} {
		t := path.Join(base, p)
		if !strings.HasPrefix(t, "../") && has(t) {
			return t, true
		}
	}
	var match []string
	suffix := "/" + strings.TrimPrefix(path.Clean(p), "./")
	for _, t := range c.all {
		if strings.HasSuffix("/"+t, suffix) || (f.lang == masm && strings.HasSuffix(strings.ToLower("/"+t), strings.ToLower(suffix))) {
			match = append(match, t)
		}
	}
	if len(match) == 1 {
		return match[0], false
	}
	return "", false
}

// visible are the files whose symbols f sees: itself, then what it
// includes, transitively.
func (c *corpus) visible(f *file) []*file {
	out := []*file{f}
	for i := 0; i < len(out) && len(out) < maxInclude*maxInclude; i++ {
		for _, in := range out[i].includes {
			if t, _ := c.resolveInclude(out[i], in.path); t != "" {
				if g := c.byPath[t]; g != nil && !slices.Contains(out, g) {
					out = append(out, g)
				}
			}
		}
	}
	return out
}

type edge struct {
	src, dst, kind, prov string
	conf, line           int
}

// lookup resolves a name seen from f: in the visible files, extracted;
// failing that, a global of another file that f declares extern (or, in
// MASM, may reach through PROTO and EXTERNDEF), extracted when unique.
func (c *corpus) lookup(f *file, vis []*file, name string) ([]*sym, string) {
	if xs, prov := c.lookupName(f, vis, name); len(xs) > 0 {
		return xs, prov
	}
	// A member access, pt.x or POINT.x: the symbol before the dot.
	if i := strings.IndexByte(name, '.'); i > 0 {
		return c.lookupName(f, vis, name[:i])
	}
	return nil, ""
}

func (c *corpus) lookupName(f *file, vis []*file, name string) ([]*sym, string) {
	for _, g := range vis {
		if x := g.syms[name]; x != nil {
			return []*sym{x}, codegraph.ProvenanceExtracted
		}
	}
	if f.lang == masm {
		for _, g := range vis {
			if g.fold == nil {
				g.fold = map[string]*sym{}
				for _, x := range g.order {
					if k := strings.ToLower(x.name); g.fold[k] == nil {
						g.fold[k] = x
					}
				}
			}
			if x := g.fold[strings.ToLower(name)]; x != nil {
				return []*sym{x}, codegraph.ProvenanceExtracted
			}
		}
	}
	if _, ok := f.externs[name]; !ok && (f.lang != masm || !c.externFold(f, name)) {
		return nil, ""
	}
	cands := c.globals[name]
	if len(cands) == 0 && f.lang == masm {
		cands = c.lower[strings.ToLower(name)]
	}
	cands = nearest(f.rel, slices.DeleteFunc(slices.Clone(cands), func(x *sym) bool { return x.file == f }))
	switch {
	case len(cands) == 1:
		return cands, codegraph.ProvenanceExtracted
	case len(cands) > 1 && len(cands) <= maxAmbiguous:
		return cands, codegraph.ProvenanceAmbiguous
	}
	return nil, ""
}

func (c *corpus) externFold(f *file, name string) bool {
	for n := range f.externs {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

// link resolves every file's uses and emits the graph.
func (c *corpus) link() ([]codegraph.File, []extract.Ref) {
	c.globals, c.lower = map[string][]*sym{}, map[string][]*sym{}
	for _, f := range c.files {
		for n := range f.globals {
			if x := f.syms[n]; x != nil {
				x.global = true
			}
		}
		for _, x := range f.order {
			if x.global && (x.kind == kCode || x.kind == kFunc || x.kind == kData) {
				c.globals[x.name] = append(c.globals[x.name], x)
				c.lower[strings.ToLower(x.name)] = append(c.lower[strings.ToLower(x.name)], x)
			}
		}
	}
	edges := map[*file][]edge{}
	var refs []extract.Ref
	type pendingEdge struct {
		f    *file
		u    use
		dsts []*sym
		prov string
	}
	var pend []pendingEdge
	for _, f := range c.files {
		vis := c.visible(f)
		for _, in := range f.includes {
			if t, exact := c.resolveInclude(f, in.path); t != "" {
				prov, conf := codegraph.ProvenanceExtracted, confCertain
				if !exact {
					prov, conf = codegraph.ProvenanceInferred, confUnique
				}
				if c.byPath[t] != nil {
					edges[f] = append(edges[f], edge{f.rel, t, "imports", prov, conf, in.line})
				} else {
					refs = append(refs, extract.Ref{Src: f.rel, Kind: "imports", Line: in.line, Path: t, Inferred: !exact})
				}
			}
		}
		// MASM struct instances: `pt POINT <>` is data of a struct type.
		for i, u := range f.uses {
			if u.kind != 'd' || i+1 >= len(f.uses) || f.syms[u.name] != nil {
				continue
			}
			if ds, _ := c.lookup(f, vis, f.uses[i+1].name); len(ds) == 1 && ds[0].kind == kStruct {
				x := &sym{key: f.rel + "::" + u.name, name: u.name, kind: kData, line: u.line, end: u.line, sig: ds[0].name, file: f}
				if nameRe.MatchString(u.name) {
					f.syms[u.name] = x
					f.order = append(f.order, x)
				}
			}
		}
		for _, u := range f.uses {
			if u.kind == 'd' {
				continue
			}
			dsts, prov := c.lookup(f, vis, u.name)
			if len(dsts) == 0 {
				// An extern no assembly file defines: a C function.
				if _, ok := f.externs[u.name]; ok && (u.kind == 'c' || u.kind == 'j') {
					refs = append(refs, extract.Ref{Src: u.src, Kind: "calls", Line: u.line, CSymbol: u.name})
				}
				continue
			}
			if u.kind == 'c' {
				for _, d := range dsts {
					d.called = true
				}
			}
			pend = append(pend, pendingEdge{f, u, dsts, prov})
		}
	}
	for _, p := range pend {
		for _, d := range p.dsts {
			kind := ""
			switch p.u.kind {
			case 'c':
				kind = "calls"
				if d.kind != kCode && d.kind != kFunc {
					kind = "references" // through a pointer variable
				}
			case 'j':
				kind = "references"
				if d.kind == kCode || d.kind == kFunc {
					kind = "calls" // a tail call
				}
			case 'm':
				if d.kind != kMacro {
					continue
				}
				kind = "calls"
			case 'b', 'r', 't':
				if d.kind == kMacro {
					continue
				}
				kind = "references"
			}
			prov, conf := p.prov, confCertain
			if prov == codegraph.ProvenanceAmbiguous {
				conf = confAmbig
			}
			edges[p.f] = append(edges[p.f], edge{p.u.src, d.key, kind, prov, conf, p.u.line})
		}
	}
	out := make([]codegraph.File, 0, len(c.files))
	for _, f := range c.files {
		cf := codegraph.File{Path: f.rel, Language: f.lang}
		cf.Nodes = append(cf.Nodes, codegraph.Node{Key: f.rel, Kind: "file", Name: path.Base(f.rel), StartLine: 1, EndLine: max(f.lines, 1)})
		seen := map[string]bool{f.rel: true}
		for _, x := range f.order {
			if seen[x.key] || x.name == "" {
				continue
			}
			kind := x.kind
			if kind == kCode && (x.global || x.called) {
				kind = kFunc
			}
			if len(cf.Nodes) >= codegraph.MaxNodesPerFile {
				break
			}
			seen[x.key] = true
			end := min(max(x.end, x.line), max(f.lines, 1))
			cf.Nodes = append(cf.Nodes, codegraph.Node{Key: x.key, Kind: kind, Name: x.name, QualifiedName: x.name,
				Signature: clip(x.sig, 300), Summary: clip(x.summary, 1000), StartLine: min(x.line, end), EndLine: end})
			parent := f.rel
			if x.parent != "" {
				parent = x.parent
			}
			cf.Edges = append(cf.Edges, codegraph.Edge{Src: parent, Dst: x.key, Kind: "contains",
				Provenance: codegraph.ProvenanceExtracted, Confidence: confCertain, Line: x.line})
			if x.global && kind == kFunc {
				refs = append(refs, extract.Ref{Src: x.key, Kind: "defines", Line: x.line, CSymbol: x.name})
			}
		}
		best := map[[3]string]edge{}
		for _, e := range edges[f] {
			if e.src == e.dst || !seen[e.src] && e.src != f.rel {
				continue
			}
			id := [3]string{e.src, e.dst, e.kind}
			if prev, ok := best[id]; ok && (prev.conf > e.conf || prev.conf == e.conf && prev.line <= e.line) {
				continue
			}
			best[id] = e
		}
		for _, e := range best {
			cf.Edges = append(cf.Edges, codegraph.Edge{Src: e.src, Dst: e.dst, Kind: e.kind, Provenance: e.prov,
				Confidence: e.conf, Line: e.line})
		}
		slices.SortFunc(cf.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
		slices.SortFunc(cf.Edges, func(a, b codegraph.Edge) int {
			if x := strings.Compare(a.Src, b.Src); x != 0 {
				return x
			}
			if x := strings.Compare(a.Dst, b.Dst); x != 0 {
				return x
			}
			return strings.Compare(a.Kind, b.Kind)
		})
		out = append(out, cf)
	}
	return out, refs
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// nearest are the candidates in the nearest directory up from rel that
// holds any: a copy of a program in each version's tree links within its
// own.
func nearest(rel string, cands []*sym) []*sym {
	if len(cands) <= 1 {
		return cands
	}
	for dir := path.Dir(rel); ; dir = path.Dir(dir) {
		var in []*sym
		for _, x := range cands {
			if d := path.Dir(x.file.rel); dir == "." || d == dir || strings.HasPrefix(d, dir+"/") {
				in = append(in, x)
			}
		}
		if len(in) > 0 || dir == "." {
			return in
		}
	}
}
