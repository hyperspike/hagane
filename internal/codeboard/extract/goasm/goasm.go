// Package goasm extracts Go assembly (`.s` files in Go package
// directories) into the code graph: a `function` per TEXT symbol
// (`internal/simd/sum_amd64.s::Sum`) that `defines` the bodyless Go
// declaration it implements, a `variable` per GLOBL symbol, calls (CALL,
// JMP and their equivalents) and references to the package's Go functions
// and assembly symbols and to other corpus packages' functions. DATA lines
// are never read, so table contents stay on the client. See
// docs/decisions/extraction-coverage.md.
package goasm

import (
	"bufio"
	"context"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the Go assembly extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "goasm" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

const maxFile = 4 << 20

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var asm, gomods []string
	goDirs := map[string]string{} // directory -> one of its Go files
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		return strings.HasSuffix(name, ".s") || strings.HasSuffix(name, ".go") || name == "go.mod"
	}, func(rel string) error {
		switch {
		case strings.HasSuffix(rel, ".s"):
			asm = append(asm, rel)
		case path.Base(rel) == "go.mod":
			gomods = append(gomods, rel)
		default:
			if d := path.Dir(rel); goDirs[d] == "" && !strings.HasSuffix(rel, "_test.go") {
				goDirs[d] = rel
			}
		}
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	asm = slices.DeleteFunc(asm, func(p string) bool { return goDirs[path.Dir(p)] == "" })
	if len(asm) == 0 {
		return nil, nil, nil, nil
	}
	c := &corpus{fsys: fsys, modules: modules(fsys, gomods), pkgNames: map[string]string{}, symbols: map[string]map[string]string{}}
	for d, f := range goDirs {
		c.pkgNames[d] = packageName(fsys, f)
	}
	var (
		files    []*file
		warnings []string
	)
	for _, p := range asm {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		src, err := fs.ReadFile(fsys, p)
		if err != nil {
			warnings = append(warnings, p+": "+err.Error())
			continue
		}
		if len(src) > maxFile {
			warnings = append(warnings, p+": skipped: too large")
			continue
		}
		files = append(files, c.parse(p, string(src)))
	}
	var out []codegraph.File
	var refs []extract.Ref
	for _, f := range files {
		c.link(f)
		out = append(out, f.finish())
		refs = append(refs, f.refs...)
	}
	return out, refs, warnings, nil
}

type corpus struct {
	fsys     fs.FS
	modules  map[string]string // module path -> directory
	pkgNames map[string]string // directory -> package name
	// symbols are each package's assembly symbols: dir -> name -> key.
	symbols map[string]map[string]string
}

// modules reads the module path of each go.mod.
func modules(fsys fs.FS, gomods []string) map[string]string {
	out := map[string]string{}
	for _, m := range gomods {
		b, err := fs.ReadFile(fsys, m)
		if err != nil {
			continue
		}
		for _, ln := range strings.Split(string(b), "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(ln), "module "); ok {
				out[strings.Trim(strings.TrimSpace(rest), `"`)] = path.Dir(m)
				break
			}
		}
	}
	return out
}

var pkgRe = regexp.MustCompile(`(?m)^package\s+([A-Za-z_][A-Za-z0-9_]*)`)

func packageName(fsys fs.FS, rel string) string {
	f, err := fsys.Open(rel)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if m := pkgRe.FindStringSubmatch(sc.Text()); m != nil {
			return m[1]
		}
	}
	return ""
}

// dirOf is the corpus directory of an import path, through the go.mod
// files: longest module path first.
func (c *corpus) dirOf(importPath string) (string, bool) {
	best := ""
	for mod := range c.modules {
		if (importPath == mod || strings.HasPrefix(importPath, mod+"/")) && len(mod) > len(best) {
			best = mod
		}
	}
	if best == "" {
		return "", false
	}
	return path.Join(c.modules[best], strings.TrimPrefix(strings.TrimPrefix(importPath, best), "/")), true
}

var goarches = map[string]bool{"386": true, "amd64": true, "arm": true, "arm64": true, "loong64": true, "mips": true,
	"mipsle": true, "mips64": true, "mips64le": true, "ppc64": true, "ppc64le": true, "riscv64": true, "s390x": true,
	"wasm": true}

var (
	// TEXT ·Sum(SB), NOSPLIT, $0-32 (also pkg·Sum, a∕b·Sum, ·helper<>)
	textRe = regexp.MustCompile(`^\s*(TEXT|GLOBL)\s+([^\s(]*)\(SB\)(.*)$`)
	// ·name(SB) operands, optionally with an offset: ·table+8(SB).
	symRe = regexp.MustCompile(`([A-Za-z0-9_./∕]*)·([A-Za-z_][A-Za-z0-9_]*)(<>)?(?:<ABI\w*>)?(?:[+-]\d+)?\(SB\)`)
	// abiRe is an ABI selector, part of a symbol's syntax: ·f<ABIInternal>.
	abiRe     = regexp.MustCompile(`<ABI\w*>$`)
	includeRe = regexp.MustCompile(`^\s*#include\s+"([^"]+)"`)
	buildRe   = regexp.MustCompile(`^//go:build\s+(.*)$`)
	// calls are the branch-and-link and tail-call mnemonics of every
	// architecture Go assembles for.
	calls = map[string]bool{"CALL": true, "JMP": true, "BL": true, "B": true, "BR": true, "JAL": true, "CALLQ": true}
)

type use struct {
	src, pkg, name string
	static, call   bool
	line           int
}

type file struct {
	rel, dir string
	nodes    []codegraph.Node
	edges    map[[3]string]codegraph.Edge
	refs     []extract.Ref
	uses     []use
	texts    []string // TEXT function keys, for defines
}

func (c *corpus) parse(rel, src string) *file {
	dir := path.Dir(rel)
	lines := strings.Split(src, "\n")
	f := &file{rel: rel, dir: dir, edges: map[[3]string]codegraph.Edge{}}
	fileNode := codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: max(len(lines)-1, 1)}
	if arch := archOf(rel); arch != "" {
		fileNode.Attrs = map[string]any{"goarch": arch}
	}
	f.nodes = append(f.nodes, fileNode)
	syms := c.symbols[dir]
	if syms == nil {
		syms = map[string]string{}
		c.symbols[dir] = syms
	}
	cur := rel
	curIdx := -1
	var comment []string
	for i, ln := range lines {
		n := i + 1
		t := strings.TrimSpace(ln)
		if m := buildRe.FindStringSubmatch(t); m != nil && fileNode.Attrs == nil {
			for _, w := range strings.FieldsFunc(m[1], func(r rune) bool { return r == ' ' || r == '|' || r == '&' || r == '(' || r == ')' }) {
				if goarches[w] {
					f.nodes[0].Attrs = map[string]any{"goarch": w}
					break
				}
			}
		}
		if strings.HasPrefix(t, "//") {
			comment = append(comment, strings.TrimSpace(strings.TrimPrefix(t, "//")))
			continue
		}
		if m := includeRe.FindStringSubmatch(t); m != nil {
			switch m[1] {
			case "textflag.h", "funcdata.h", "go_asm.h", "go_tls.h", "asm_amd64.h", "asm_ppc64x.h":
			default:
				f.refs = append(f.refs, extract.Ref{Src: rel, Kind: "imports", Line: n, Path: path.Join(dir, m[1])})
			}
			comment = nil
			continue
		}
		if m := textRe.FindStringSubmatch(t); m != nil {
			pkg, name, static := splitSym(m[2])
			if name == "" || !c.own(dir, pkg) {
				comment = nil
				continue
			}
			kind := "function"
			if m[1] == "GLOBL" {
				kind = "variable"
			}
			nd := codegraph.Node{Key: rel + "::" + name, Kind: kind, Name: name, StartLine: n, EndLine: n,
				Signature: strings.Join(strings.Fields(t), " "), Summary: strings.TrimSpace(strings.Join(comment, "\n"))}
			if static {
				nd.Attrs = map[string]any{"static": true}
			}
			comment = nil
			if slices.ContainsFunc(f.nodes, func(x codegraph.Node) bool { return x.Key == nd.Key }) {
				continue // the same symbol again (#ifdef branches): the first
			}
			// The same symbol in another architecture's file is another
			// node, in that file; the package index keeps the first.
			if _, seen := syms[name]; !seen && !static {
				syms[name] = nd.Key
			}
			f.nodes = append(f.nodes, nd)
			f.edge(rel, nd.Key, "contains", n)
			if kind == "function" {
				cur, curIdx = nd.Key, len(f.nodes)-1
				if !static {
					f.texts = append(f.texts, nd.Key)
				}
			}
			continue
		}
		comment = nil
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "DATA") {
			continue
		}
		if curIdx >= 0 {
			f.nodes[curIdx].EndLine = n
		}
		code, _, _ := strings.Cut(t, "//")
		words := strings.Fields(code)
		if len(words) > 0 && strings.HasSuffix(words[0], ":") {
			words = words[1:] // a label; its instruction may follow
		}
		mnemonic := ""
		if len(words) > 0 {
			mnemonic = words[0]
		}
		for _, sm := range symRe.FindAllStringSubmatch(code, -1) {
			f.uses = append(f.uses, use{src: cur, pkg: sm[1], name: sm[2], static: sm[3] != "",
				call: calls[strings.ToUpper(mnemonic)], line: n})
		}
	}
	return f
}

// archOf is the GOARCH a file name ends with (sum_amd64.s).
func archOf(rel string) string {
	base := strings.TrimSuffix(path.Base(rel), ".s")
	parts := strings.Split(base, "_")
	if len(parts) > 1 && goarches[parts[len(parts)-1]] {
		return parts[len(parts)-1]
	}
	return ""
}

// splitSym splits pkg·name<> into its package part, name and whether it
// is file-local.
func splitSym(s string) (pkg, name string, static bool) {
	i := strings.LastIndex(s, "·")
	if i < 0 {
		return "", "", false
	}
	pkg, name = s[:i], abiRe.ReplaceAllString(s[i+len("·"):], "")
	if strings.HasSuffix(name, "<>") {
		name, static = strings.TrimSuffix(name, "<>"), true
	}
	if strings.ContainsAny(name, "+-") {
		name, _, _ = strings.Cut(name, "+")
	}
	return strings.ReplaceAll(pkg, "∕", "/"), name, static
}

// own reports a symbol of the package in dir: no package part, or the
// package's own name.
func (c *corpus) own(dir, pkg string) bool {
	return pkg == "" || pkg == c.pkgNames[dir]
}

func (f *file) has(key string) bool {
	return slices.ContainsFunc(f.nodes, func(x codegraph.Node) bool { return x.Key == key })
}

func (f *file) edge(src, dst, kind string, line int) {
	if src == dst {
		return
	}
	id := [3]string{src, dst, kind}
	if _, ok := f.edges[id]; ok {
		return
	}
	f.edges[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: codegraph.ProvenanceExtracted,
		Confidence: 100, Line: line}
}

// link resolves defines, calls and references once every file's symbols
// are known.
func (c *corpus) link(f *file) {
	for _, k := range f.texts {
		name := k[strings.LastIndex(k, "::")+2:]
		f.refs = append(f.refs, extract.Ref{Src: k, Kind: "defines", Path: f.dir, Fragment: name, Exact: true})
	}
	for _, u := range f.uses {
		kind := "references"
		if u.call {
			kind = "calls"
		}
		pkg := strings.ReplaceAll(u.pkg, "∕", "/")
		if c.own(f.dir, pkg) {
			// A static symbol of this file, an assembly symbol of the
			// package, else a Go declaration of the package.
			if u.static || f.has(f.rel+"::"+u.name) {
				f.edge(u.src, f.rel+"::"+u.name, kind, u.line)
				continue
			}
			if k, ok := c.symbols[f.dir][u.name]; ok {
				f.edge(u.src, k, kind, u.line)
				continue
			}
			f.refs = append(f.refs, extract.Ref{Src: u.src, Kind: kind, Line: u.line, Path: f.dir, Fragment: u.name, Exact: true})
			continue
		}
		if d, ok := c.dirOf(pkg); ok {
			if k, ok := c.symbols[d][u.name]; ok {
				f.edge(u.src, k, kind, u.line)
				continue
			}
			f.refs = append(f.refs, extract.Ref{Src: u.src, Kind: kind, Line: u.line, Path: d, Fragment: u.name, Exact: true})
		}
	}
}

func (f *file) finish() codegraph.File {
	out := codegraph.File{Path: f.rel, Language: "goasm", Nodes: f.nodes}
	for _, e := range f.edges {
		out.Edges = append(out.Edges, e)
	}
	slices.SortFunc(out.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(out.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		if x := strings.Compare(a.Dst, b.Dst); x != 0 {
			return x
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return out
}
