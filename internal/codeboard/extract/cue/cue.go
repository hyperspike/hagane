// Package cue extracts CUE into the code graph without evaluating it:
// a `package` node per package (the files of a directory with the same
// package clause, plus those in ancestor directories up to the module
// root), a `definition` per #Name and a `field` per regular field, nested
// as the structs are, keyed by file (`deploy/svc.cue::#Service.port`).
// Imports, references to definitions and fields, embeddings (inherits)
// and `cue get go` output (linked to the Go type) are edges. Values never
// leave the client: a field's signature is only its kind. See
// docs/decisions/extraction-coverage.md.
package cue

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the CUE extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "cue" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

const (
	maxFile  = 4 << 20
	maxNodes = 4000 // per file: large data files stop adding fields
	maxDepth = 12
)

var (
	moduleRe     = regexp.MustCompile(`(?m)^\s*module:\s*"([^"@]+)(?:@[^"]*)?"`)
	goModRe      = regexp.MustCompile(`(?m)^module\s+(\S+)`)
	versionSfx   = regexp.MustCompile(`@v[0-9]+$`)
	experimentRe = regexp.MustCompile(`@experiment\([^)]*\)`)
)

// file is a parsed .cue file.
type file struct {
	rel, dir, pkg string
	ast           *ast.File
	out           codegraph.File
	keys          map[string]int // node key -> index in out.Nodes
	top           map[string][]string
	imports       map[string]string // local name -> package key
	root          string            // module root, or "" outside a module
}

type state struct {
	fsys     fs.FS
	files    []*file
	byDir    map[string][]*file
	modules  map[string]string // module root -> module path
	goMods   map[string]string // Go module path -> directory
	pkgKeys  map[string]bool
	refs     []extract.Ref
	edges    map[[3]string]bool
	warnings []string
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	s := &state{fsys: extract.FSOf(opts), byDir: map[string][]*file{}, modules: map[string]string{},
		goMods: map[string]string{}, pkgKeys: map[string]bool{}, edges: map[[3]string]bool{}}
	var paths, goMods []string
	if err := extract.WalkFiles(s.fsys, opts, func(n string) bool { return strings.HasSuffix(n, ".cue") || n == "go.mod" },
		func(rel string) error {
			if path.Base(rel) == "go.mod" {
				goMods = append(goMods, rel)
			} else {
				paths = append(paths, rel)
			}
			return nil
		}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	for _, g := range goMods {
		if src, err := fs.ReadFile(s.fsys, g); err == nil {
			if m := goModRe.FindSubmatch(src); m != nil {
				s.goMods[string(m[1])] = path.Dir(g)
			}
		}
	}
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		if path.Base(path.Dir(p)) == "cue.mod" && path.Base(p) == "module.cue" {
			if src, err := fs.ReadFile(s.fsys, p); err == nil {
				if m := moduleRe.FindSubmatch(src); m != nil {
					s.modules[path.Dir(path.Dir(p))] = string(m[1])
				}
			}
		}
	}
	for _, p := range paths {
		src, err := fs.ReadFile(s.fsys, p)
		if err != nil {
			s.warnings = append(s.warnings, p+": "+err.Error())
			continue
		}
		f := &file{rel: p, dir: path.Dir(p), keys: map[string]int{}, top: map[string][]string{}, imports: map[string]string{}}
		lines := strings.Count(string(src), "\n")
		if len(src) > 0 && src[len(src)-1] != '\n' {
			lines++
		}
		f.out = codegraph.File{Path: p, Language: "cue", Nodes: []codegraph.Node{{Key: p, Kind: "file", Name: path.Base(p),
			StartLine: 1, EndLine: max(lines, 1)}}}
		f.keys[p] = 0
		s.files = append(s.files, f)
		if len(src) > maxFile {
			s.warnings = append(s.warnings, p+": skipped: too large")
			continue
		}
		af, err := parser.ParseFile(p, src, parser.ParseComments)
		if err != nil && strings.Contains(err.Error(), "experiment") && experimentRe.Match(src) {
			// An experiment newer than this parser fails the whole file;
			// blanked out, the rest still parses (positions unchanged).
			blank := experimentRe.ReplaceAllFunc(src, func(b []byte) []byte { return []byte(strings.Repeat(" ", len(b))) })
			if af2, err2 := parser.ParseFile(p, blank, parser.ParseComments); af2 != nil && (af == nil || len(af2.Decls) > len(af.Decls)) {
				af, err = af2, err2
			}
		}
		if err != nil {
			s.warnings = append(s.warnings, p+": "+firstLine(err.Error()))
		}
		if af == nil {
			continue
		}
		f.ast = af
		f.pkg = af.PackageName()
		f.root = s.moduleRoot(f.dir)
		s.byDir[f.dir] = append(s.byDir[f.dir], f)
		s.declare(f)
	}
	s.packages()
	for _, f := range s.files {
		if f.ast != nil {
			s.link(f)
		}
	}
	out := make([]codegraph.File, 0, len(s.files))
	for _, f := range s.files {
		slices.SortFunc(f.out.Edges, func(a, b codegraph.Edge) int {
			return strings.Compare(a.Src+"\x00"+a.Dst+"\x00"+a.Kind, b.Src+"\x00"+b.Dst+"\x00"+b.Kind)
		})
		out = append(out, f.out)
	}
	return out, s.refs, s.warnings, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

// moduleRoot is the nearest ancestor of dir holding cue.mod, or "".
func (s *state) moduleRoot(dir string) string {
	for d := dir; ; d = path.Dir(d) {
		if _, ok := s.modules[d]; ok {
			return d
		}
		if fi, err := fs.Stat(s.fsys, path.Join(d, "cue.mod")); err == nil && fi.IsDir() {
			s.modules[d] = ""
			return d
		}
		if d == "." || d == "/" || d == "" {
			return ""
		}
	}
}

func (s *state) edge(f *file, src, dst, kind string, line int, prov string) {
	if src == dst || s.edges[[3]string{src, dst, kind}] {
		return
	}
	s.edges[[3]string{src, dst, kind}] = true
	conf := 100
	if prov != codegraph.ProvenanceExtracted {
		conf = 80
	}
	f.out.Edges = append(f.out.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: prov, Confidence: conf, Line: line})
}

// labelName is a field label's name: identifiers and string labels;
// pattern constraints and interpolations have none.
func labelName(l ast.Label) string {
	switch l := l.(type) {
	case *ast.Ident:
		return l.Name
	case *ast.BasicLit:
		if l.Kind == token.STRING {
			if n, _, err := ast.LabelName(l); err == nil {
				return n
			}
		}
	}
	return ""
}

func line(n ast.Node) int {
	if n == nil || !n.Pos().IsValid() {
		return 0
	}
	return n.Pos().Line()
}

func endLine(n ast.Node) int {
	if n == nil || !n.End().IsValid() {
		return line(n)
	}
	return max(n.End().Line(), line(n))
}

// doc is the comment block before n.
func doc(n ast.Node) string {
	var parts []string
	for _, g := range ast.Comments(n) {
		if g.Position == 0 && !g.Line {
			parts = append(parts, strings.TrimSpace(g.Text()))
		}
	}
	return clip(strings.Join(parts, "\n"), 2000)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// kindOf is a value's kind, the only part of a value that is extracted.
func kindOf(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.StructLit:
		return "struct"
	case *ast.ListLit:
		return "list"
	case *ast.BinaryExpr:
		if a, b := kindOf(e.X), kindOf(e.Y); a == b || b == "" {
			return a
		} else if a == "" {
			return b
		}
		return ""
	case *ast.Ident, *ast.SelectorExpr, *ast.IndexExpr, *ast.CallExpr, *ast.Comprehension:
		return ""
	}
	return "scalar"
}

// structs are the struct literals a value unifies (`#A & {...}`), so
// their fields nest under the field.
func structs(e ast.Expr) []*ast.StructLit {
	switch e := e.(type) {
	case *ast.StructLit:
		return []*ast.StructLit{e}
	case *ast.BinaryExpr:
		if e.Op == token.AND {
			return append(structs(e.X), structs(e.Y)...)
		}
	case *ast.ParenExpr:
		return structs(e.X)
	}
	return nil
}

// declare adds a node per definition and field.
func (s *state) declare(f *file) {
	s.decls(f, f.ast.Decls, f.rel, "", 0)
}

func (s *state) decls(f *file, decls []ast.Decl, parent, prefix string, depth int) {
	for _, d := range decls {
		fd, ok := d.(*ast.Field)
		if !ok {
			continue
		}
		s.field(f, fd, parent, prefix, depth)
	}
}

func (s *state) field(f *file, fd *ast.Field, parent, prefix string, depth int) {
	name := labelName(fd.Label)
	if name == "" || strings.HasPrefix(name, "_") || depth > maxDepth {
		return
	}
	kind := "field"
	if _, ok := fd.Label.(*ast.Ident); ok && strings.HasPrefix(name, "#") {
		kind = "definition"
	}
	qual := name
	if prefix != "" {
		qual = prefix + "." + name
	}
	key := f.rel + "::" + qual
	if i, ok := f.keys[key]; ok {
		// a: b: 1 and a: c: 2 declare a once.
		f.out.Nodes[i].EndLine = max(f.out.Nodes[i].EndLine, endLine(fd))
	} else {
		if len(f.out.Nodes) >= maxNodes {
			return
		}
		f.keys[key] = len(f.out.Nodes)
		f.out.Nodes = append(f.out.Nodes, codegraph.Node{Key: key, Kind: kind, Name: clip(name, 200), QualifiedName: clip(qual, 1000),
			Signature: kindOf(fd.Value), Summary: doc(fd), StartLine: line(fd), EndLine: endLine(fd)})
		s.edge(f, parent, key, "contains", line(fd), codegraph.ProvenanceExtracted)
	}
	if prefix == "" {
		f.top[name] = appendUnique(f.top[name], key)
	}
	for _, st := range structs(fd.Value) {
		s.decls(f, st.Elts, key, qual, depth+1)
	}
}

func appendUnique(xs []string, x string) []string {
	if slices.Contains(xs, x) {
		return xs
	}
	return append(xs, x)
}

// pkgKey is a package's node key: its directory and name.
func pkgKey(dir, name string) string { return dir + ":" + name }

// packages adds a package node per directory and package name, in its
// first file, containing its files.
func (s *state) packages() {
	dirs := make([]string, 0, len(s.byDir))
	for d := range s.byDir {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	for _, d := range dirs {
		seen := map[string]*file{}
		for _, f := range s.byDir[d] {
			if f.pkg == "" || f.pkg == "_" {
				continue
			}
			home, ok := seen[f.pkg]
			if !ok {
				home = f
				seen[f.pkg] = f
				k := pkgKey(d, f.pkg)
				qual := ""
				if f.root != "" && s.modules[f.root] != "" {
					qual = path.Join(s.modules[f.root], strings.TrimPrefix(strings.TrimPrefix(d, f.root), "/"))
					if path.Base(qual) != f.pkg {
						qual += ":" + f.pkg
					}
				}
				l := 0
				for _, d := range f.ast.Decls {
					if p, ok := d.(*ast.Package); ok {
						l = line(p)
					}
				}
				f.keys[k] = len(f.out.Nodes)
				f.out.Nodes = append(f.out.Nodes, codegraph.Node{Key: k, Kind: "package", Name: f.pkg, QualifiedName: qual,
					Summary: doc(f.ast), StartLine: l, EndLine: l})
				s.pkgKeys[k] = true
			}
			s.edge(home, pkgKey(d, f.pkg), f.rel, "contains", 0, codegraph.ProvenanceExtracted)
		}
	}
}

// scope is the package scope of f: top-level names in the files of its
// directory with its package, and in ancestor directories up to the
// module root.
func (s *state) scope(f *file) map[string][]string {
	out := map[string][]string{}
	add := func(g *file) {
		for n, ks := range g.top {
			for _, k := range ks {
				out[n] = appendUnique(out[n], k)
			}
		}
	}
	if f.pkg == "" || f.pkg == "_" {
		add(f)
		return out
	}
	for d := f.dir; ; d = path.Dir(d) {
		for _, g := range s.byDir[d] {
			if g.pkg == f.pkg {
				add(g)
			}
		}
		if f.root == "" || d == f.root || d == "." {
			break
		}
	}
	return out
}

// importDir resolves an import path to a directory and package name.
func (s *state) importDir(f *file, ip string) (dir, name string, ok bool) {
	ip, name, _ = strings.Cut(ip, ":")
	ip = versionSfx.ReplaceAllString(ip, "")
	if name == "" {
		name = path.Base(ip)
	}
	first, _, _ := strings.Cut(ip, "/")
	if !strings.Contains(first, ".") || f.root == "" {
		return "", "", false // the standard library
	}
	if mod := s.modules[f.root]; mod != "" && (ip == mod || strings.HasPrefix(ip, mod+"/")) {
		return path.Join(f.root, strings.TrimPrefix(ip, mod)), name, true
	}
	for _, sub := range []string{"gen", "pkg", "usr"} {
		d := path.Join(f.root, "cue.mod", sub, ip)
		if _, ok := s.byDir[d]; ok {
			return d, name, true
		}
	}
	return "", "", false
}

// link adds imports, references and the Go links of f.
func (s *state) link(f *file) {
	for spec := range f.ast.ImportSpecs() {
		ip, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		dir, name, ok := s.importDir(f, ip)
		if !ok {
			continue
		}
		local := name
		if spec.Name != nil {
			local = spec.Name.Name
		}
		k := pkgKey(dir, name)
		f.imports[local] = k
		if s.pkgKeys[k] {
			s.edge(f, f.rel, k, "imports", line(spec), codegraph.ProvenanceExtracted)
		} else {
			s.refs = append(s.refs, extract.Ref{Src: f.rel, Kind: "imports", Line: line(spec), Path: dir})
		}
	}
	pkg := s.scope(f)
	scopes := []map[string][]string{pkg}
	s.walkDecls(f, f.ast.Decls, f.rel, "", scopes, 0)
	s.goLinks(f)
}

// local is the scope of a struct: its fields by name, in this file.
func local(f *file, decls []ast.Decl, prefix string) map[string][]string {
	m := map[string][]string{}
	for _, d := range decls {
		switch d := d.(type) {
		case *ast.Field:
			if n := labelName(d.Label); n != "" {
				q := n
				if prefix != "" {
					q = prefix + "." + n
				}
				if _, ok := f.keys[f.rel+"::"+q]; ok {
					m[n] = []string{f.rel + "::" + q}
				} else {
					m[n] = nil // declared, but not a node (hidden)
				}
			}
		case *ast.LetClause:
			m[d.Ident.Name] = nil
		case *ast.Alias:
			m[d.Ident.Name] = nil
		}
	}
	return m
}

func (s *state) walkDecls(f *file, decls []ast.Decl, owner, prefix string, scopes []map[string][]string, depth int) {
	if depth > maxDepth {
		return
	}
	if prefix != "" {
		scopes = append(scopes, local(f, decls, prefix))
	}
	for _, d := range decls {
		switch d := d.(type) {
		case *ast.Field:
			// A hidden field is no node: its references are its owner's.
			n := labelName(d.Label)
			key, qual := owner, prefix+"."+n
			if prefix == "" {
				qual = n
			}
			if _, ok := f.keys[f.rel+"::"+qual]; ok && n != "" {
				key = f.rel + "::" + qual
			}
			// #A & {...} extends #A (inherits); x: #A is a reference.
			s.value(f, d.Value, key, qual, scopes, depth, len(structs(d.Value)) > 0)
		case *ast.EmbedDecl:
			// { #A, x: 1 } embeds #A.
			s.refsIn(f, d.Expr, owner, scopes, "inherits")
		case *ast.LetClause:
			s.refsIn(f, d.Expr, owner, scopes, "references")
		}
	}
}

// value records the references of a field's value; with extends,
// operands of & that name a definition are inherits.
func (s *state) value(f *file, e ast.Expr, key, qual string, scopes []map[string][]string, depth int, extends bool) {
	switch e := e.(type) {
	case *ast.StructLit:
		s.walkDecls(f, e.Elts, key, qual, scopes, depth+1)
		return
	case *ast.BinaryExpr:
		if e.Op == token.AND {
			s.value(f, e.X, key, qual, scopes, depth, extends)
			s.value(f, e.Y, key, qual, scopes, depth, extends)
			return
		}
	case *ast.ParenExpr:
		s.value(f, e.X, key, qual, scopes, depth, extends)
		return
	case *ast.Ident, *ast.SelectorExpr:
		if dsts := s.resolve(f, e, scopes); len(dsts) > 0 {
			kind := "references"
			if extends && isDef(e) {
				kind = "inherits"
			}
			for _, d := range dsts {
				s.edge(f, key, d, kind, line(e), codegraph.ProvenanceExtracted)
			}
		}
		return
	}
	s.refsIn(f, e, key, scopes, "references")
}

// isDef reports a reference to a definition (#A, pkg.#A).
func isDef(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Ident:
		return strings.HasPrefix(e.Name, "#")
	case *ast.SelectorExpr:
		return strings.HasPrefix(labelName(e.Sel), "#")
	}
	return false
}

// refsIn records every reference inside e, skipping names bound inside
// it (comprehension variables, lets).
func (s *state) refsIn(f *file, e ast.Expr, key string, scopes []map[string][]string, kind string) {
	if e == nil {
		return
	}
	bound := map[string][]string{}
	ast.Walk(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ForClause:
			if n.Key != nil {
				bound[n.Key.Name] = nil
			}
			if n.Value != nil {
				bound[n.Value.Name] = nil
			}
		case *ast.LetClause:
			bound[n.Ident.Name] = nil
		case *ast.Field:
			if n := labelName(n.Label); n != "" {
				bound[n] = nil
			}
		}
		return true
	}, nil)
	sc := append(slices.Clone(scopes), bound)
	ast.Walk(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Field:
			// Only values reference.
			ast.Walk(n.Value, func(m ast.Node) bool { return s.refNode(f, m, key, sc, kind) }, nil)
			return false
		}
		return s.refNode(f, n, key, sc, kind)
	}, nil)
}

func (s *state) refNode(f *file, n ast.Node, key string, sc []map[string][]string, kind string) bool {
	switch n := n.(type) {
	case *ast.SelectorExpr:
		if dsts := s.resolve(f, n, sc); len(dsts) > 0 {
			for _, d := range dsts {
				s.edge(f, key, d, kind, line(n), codegraph.ProvenanceExtracted)
			}
			return false
		}
	case *ast.Ident:
		for _, d := range s.resolve(f, n, sc) {
			s.edge(f, key, d, kind, line(n), codegraph.ProvenanceExtracted)
		}
	}
	return true
}

// resolve finds the nodes an identifier or pkg.#Name selector names.
func (s *state) resolve(f *file, e ast.Expr, scopes []map[string][]string) []string {
	switch e := e.(type) {
	case *ast.Ident:
		for i := len(scopes) - 1; i >= 0; i-- {
			if ks, ok := scopes[i][e.Name]; ok {
				return ks
			}
		}
	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		if !ok {
			return nil
		}
		for i := len(scopes) - 1; i >= 0; i-- {
			if _, ok := scopes[i][x.Name]; ok {
				return nil // a field, not an import
			}
		}
		pk, ok := f.imports[x.Name]
		if !ok {
			return nil
		}
		dir, name, _ := strings.Cut(pk, ":")
		sel := labelName(e.Sel)
		var out []string
		for _, g := range s.byDir[dir] {
			if g.pkg == name {
				out = append(out, g.top[sel]...)
			}
		}
		return out
	}
	return nil
}

// goLinks links definitions generated by `cue get go` (under
// cue.mod/gen/<import path>) to the Go type they came from.
func (s *state) goLinks(f *file) {
	if f.root == "" {
		return
	}
	gen := path.Join(f.root, "cue.mod", "gen") + "/"
	if !strings.HasPrefix(f.dir+"/", gen) {
		return
	}
	ip := strings.TrimPrefix(f.dir, strings.TrimSuffix(gen, "/"))
	ip = strings.TrimPrefix(ip, "/")
	dir, best := "", ""
	for mod, d := range s.goMods {
		if (ip == mod || strings.HasPrefix(ip, mod+"/")) && len(mod) > len(best) {
			dir, best = path.Join(d, strings.TrimPrefix(ip, mod)), mod
		}
	}
	if dir == "" {
		return
	}
	for name, keys := range f.top {
		if !strings.HasPrefix(name, "#") {
			continue
		}
		for _, k := range keys {
			n := f.out.Nodes[f.keys[k]]
			s.refs = append(s.refs, extract.Ref{Src: k, Kind: "references", Line: n.StartLine, Path: dir,
				Fragment: strings.TrimPrefix(name, "#"), Exact: true})
		}
	}
}
