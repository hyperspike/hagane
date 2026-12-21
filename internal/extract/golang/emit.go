package golang

import (
	"bytes"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/complexity"
	"vouchersecurity.com/codeboard/internal/extract/vite"
)

// Edge confidence. Type-checked facts are certain; interface satisfaction is
// computed from method sets that may involve types from outside the corpus,
// which are only approximated.
const (
	certain      = 100
	implementsOK = 90
	maxSignature = 400
	maxSummary   = 2000
)

type edgeID struct{ src, dst, kind string }

type emitter struct {
	s *state
	// dynamic counts, per file, calls through function values whose
	// target the type checker cannot know (codegraph.AttrUnresolvedCalls).
	dynamic map[string]int
	ids     map[string]string // import path -> key prefix
	recs    map[string]*codegraph.File
	keyFile map[string]string // node key -> file path
	edges   map[edgeID]codegraph.Edge
	// fields maps the named fields of each package's top-level struct
	// types to their keys, built on first use per package.
	fields  map[*types.Var]string
	indexed map[*types.Package]bool
	// wrappers caches envWrapper by function position (-1: not one);
	// byFile maps token files to their ASTs, built on first use.
	wrappers map[token.Pos]int
	byFile   map[*token.File]*ast.File
	// rpcs are refs from generated RPC code to protobuf rpcs (rpc.go);
	// embeds are refs from //go:embed variables to their files
	// (embed.go).
	rpcs, embeds []extract.Ref
	// api are refs from OpenAPI-generated code to operations and schemas
	// (openapi.go).
	api []extract.Ref
	// gorm collects GORM models across units (gorm.go), xorm xorm's
	// (xorm.go).
	gorm *gormState
	xorm *xormState
	// sql are references from declarations to the tables their SQL string
	// constants name (sqlrefs.go).
	sql []extract.Ref
	// policy are refs from string literals to Rego rules and Cedar
	// actions (extract.PolicyRefs).
	policy []extract.Ref
	// metrics are the Prometheus metrics the code defines (metrics.go).
	metrics []extract.Ref
	// fixtures are the testdata files and directories tests name
	// (fixtures.go).
	fixtures []extract.Ref
	// deps are imports of packages outside the corpus, which resolve to
	// the dependency providing them (docs/decisions/package-manifests.md).
	deps []extract.Ref
	// ext are uses of symbols in third-party packages, indexed by extSeen
	// (external.go).
	ext     []extract.Ref
	extSeen map[extID]int
	vite    []vite.Project // read on the first unmatched go:embed
	// mounts maps a function's key to the prefix its router is mounted at
	// (routes.go).
	mounts map[string]string
	// groups caches each unit's Kubernetes API group and version
	// ("shop.io/v1", or "" for none; kube.go).
	groups map[string]string
	// vip collects viper configuration reads and settings (viper.go).
	vip *viperState
	// otel collects OpenTelemetry instruments (otel.go).
	otel *otelState
	// cob collects cobra commands (cobra.go).
	cob *cobraState
	mcp *mcpState
	// cmds are the program command lines code runs (cobra.go).
	cmds []extract.Ref
	// anon are calls through methods of interfaces with no name, which have
	// no node of their own (dispatch.go).
	anon []anonCall
	// mux collects routers, their routes and middleware (middleware.go).
	mux *muxState
	// consumerFields caches each unit's message consumers kept on struct
	// fields (entrypoints.go).
	consumerFields map[*unit]*fieldConsumers
}

func newEmitter(s *state) *emitter {
	e := &emitter{s: s, ids: map[string]string{}, recs: map[string]*codegraph.File{}, keyFile: map[string]string{},
		fields: map[*types.Var]string{}, indexed: map[*types.Package]bool{},
		edges: map[edgeID]codegraph.Edge{}, wrappers: map[token.Pos]int{}, groups: map[string]string{}}
	for ip, p := range s.pkgs {
		e.ids[ip] = dirID(p.dir)
		e.ids[ip+"_test"] = dirID(p.dir) + "_test"
	}
	return e
}

func (e *emitter) line(p token.Pos) int { return e.s.fset.Position(p).Line }

func (e *emitter) rec(rel string) *codegraph.File {
	r, ok := e.recs[rel]
	if !ok {
		r = &codegraph.File{Path: rel, Language: "go"}
		e.recs[rel] = r
	}
	return r
}

// node adds a node to the record of the file it is defined in. A key seen
// before (invalid code: duplicate declarations) is reported and skipped.
func (e *emitter) node(rel string, n codegraph.Node) bool {
	if prev, dup := e.keyFile[n.Key]; dup {
		if prev != rel || n.Kind != "package" {
			e.s.warnf("%s: duplicate declaration %s (first in %s); skipped", rel, n.Key, prev)
		}
		return false
	}
	n.Signature = clip(n.Signature, maxSignature)
	n.Summary = clip(n.Summary, maxSummary)
	e.keyFile[n.Key] = rel
	r := e.rec(rel)
	r.Nodes = append(r.Nodes, n)
	return true
}

func (e *emitter) edge(src, dst, kind string, line int, provenance string, confidence int) {
	if src == "" || dst == "" || src == dst {
		return
	}
	id := edgeID{src, dst, kind}
	if prev, ok := e.edges[id]; ok && (prev.Line == 0 || prev.Line <= line) {
		return
	}
	e.edges[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: provenance, Confidence: confidence, Line: line}
}

func (e *emitter) extracted(src, dst, kind string, line int) {
	e.edge(src, dst, kind, line, codegraph.ProvenanceExtracted, certain)
}

// keyOf is the graph key of a package-level object or method declared in
// the corpus; ok is false for anything else (locals, fields, objects from
// outside the corpus).
func (e *emitter) keyOf(obj types.Object) (string, bool) {
	if isNilObject(obj) || obj.Pkg() == nil {
		return "", false
	}
	id, ok := e.ids[obj.Pkg().Path()]
	if !ok {
		return "", false
	}
	scope := obj.Pkg().Scope()
	switch o := obj.(type) {
	case *types.Func:
		f := o.Origin()
		if recv := f.Signature().Recv(); recv != nil {
			tn := recvTypeName(recv.Type())
			if tn == "" {
				return "", false
			}
			return id + "::" + tn + "." + f.Name(), true
		}
		if f.Name() == "init" || f.Parent() != scope {
			return "", false
		}
		return id + "::" + f.Name(), true
	case *types.TypeName, *types.Const:
		if o.Parent() != scope || o.Name() == "_" {
			return "", false
		}
		return id + "::" + o.Name(), true
	case *types.Var:
		if o.IsField() {
			return e.fieldKey(o.Origin(), id)
		}
		if o.Parent() != scope || o.Name() == "_" {
			return "", false
		}
		return id + "::" + o.Name(), true
	}
	return "", false
}

// isNilObject reports a nil object, including a typed nil: go/types
// records one for a name declared twice in a package (invalid code, which
// must not stop the extraction).
func isNilObject(obj types.Object) bool {
	switch o := obj.(type) {
	case nil:
		return true
	case *types.TypeName:
		return o == nil
	case *types.Func:
		return o == nil
	case *types.Var:
		return o == nil
	case *types.Const:
		return o == nil
	}
	return false
}

// fieldKey is the key of a named field of a top-level struct type
// (pkg::Type.Field); id is the field's package key prefix. Embedded fields
// and fields of unnamed or local struct types have no node.
func (e *emitter) fieldKey(f *types.Var, id string) (string, bool) {
	pkg := f.Pkg()
	if !e.indexed[pkg] {
		e.indexed[pkg] = true
		scope := pkg.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() || name == "_" {
				continue
			}
			st, ok := tn.Type().Underlying().(*types.Struct)
			if !ok {
				continue
			}
			for i := range st.NumFields() {
				if fld := st.Field(i); !fld.Embedded() && fld.Name() != "_" {
					e.fields[fld] = id + "::" + name + "." + fld.Name()
				}
			}
		}
	}
	k, ok := e.fields[f]
	return k, ok
}

func recvTypeName(t types.Type) string {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	if n, ok := t.(*types.Named); ok {
		return n.Origin().Obj().Name()
	}
	return ""
}

func (e *emitter) emitUnit(u *unit) {
	if len(u.files) == 0 {
		return
	}
	pkgName := u.files[0].Name.Name
	order := make([]int, len(u.paths))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return strings.Compare(u.paths[a], u.paths[b]) })

	pkgKey := u.id
	e.node(u.paths[order[0]], codegraph.Node{Key: pkgKey, Kind: "package", Name: pkgName, QualifiedName: u.importPath,
		Summary: packageDoc(u.files)})
	for _, i := range order {
		rel, f := u.paths[i], u.files[i]
		test := strings.HasSuffix(rel, "_test.go")
		var attrs map[string]any
		if test {
			attrs = map[string]any{"test": true}
		}
		if std := e.stdImports(f); len(std) > 0 {
			if attrs == nil {
				attrs = map[string]any{}
			}
			attrs[codegraph.AttrStdImports] = std
		}
		// "// Code generated ... DO NOT EDIT." marks sqlc, protoc and
		// similar output: real code, but not where people make changes.
		if ast.IsGenerated(f) {
			if attrs == nil {
				attrs = map[string]any{}
			}
			attrs["generated"] = true
		}
		e.node(rel, codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1,
			EndLine: e.line(f.FileEnd), Attrs: attrs})
		e.extracted(pkgKey, rel, "contains", 0)
		for _, imp := range f.Imports {
			ip, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if _, inCorpus := e.s.pkgs[ip]; inCorpus {
				if dst, ok := e.ids[ip]; ok {
					e.extracted(rel, dst, "imports", e.line(imp.Pos()))
				}
			} else if first, _, _ := strings.Cut(ip, "/"); strings.Contains(first, ".") {
				// Outside the corpus and not the standard library: the
				// required module providing it (extract.Ref.Dependency).
				e.deps = append(e.deps, extract.Ref{Src: rel, Kind: "imports", Line: e.line(imp.Pos()), Dependency: extract.EcoGo + ":" + ip})
			}
		}
		e.emitFile(u, rel, f, pkgName, attrs)
	}
	e.gormUnit(u)
	e.xormUnit(u)
}

// Bounds on a file's AttrStdImports, so it stays well under the server's
// attrs limit (16 KiB, which fails the whole ingest) whatever a file
// imports: the standard library has about 300 packages and no path near
// 64 bytes.
const (
	maxStdImports   = 128
	maxStdImportLen = 64
)

// stdImports lists f's standard library imports as "path:line", in
// source order, each path once (codegraph.AttrStdImports). An import path
// whose first element has no dot and is not in the corpus is the standard
// library's, as for dependencies above; cgo's "C" is not a package.
func (e *emitter) stdImports(f *ast.File) []string {
	var out []string
	seen := map[string]bool{}
	for _, imp := range f.Imports {
		ip, err := strconv.Unquote(imp.Path.Value)
		if err != nil || ip == "C" || ip == "" || len(ip) > maxStdImportLen || seen[ip] || len(out) == maxStdImports {
			continue
		}
		seen[ip] = true
		if _, inCorpus := e.s.pkgs[ip]; inCorpus {
			continue
		}
		if first, _, _ := strings.Cut(ip, "/"); strings.Contains(first, ".") {
			continue
		}
		out = append(out, ip+":"+strconv.Itoa(e.line(imp.Pos())))
	}
	return out
}

// declSpan maps a source range to the key of the declaration covering it,
// for attaching rationale comments.
type declSpan struct {
	pos, end token.Pos
	key      string
}

func (e *emitter) emitFile(u *unit, rel string, f *ast.File, pkgName string, attrs map[string]any) {
	info := u.info
	var spans []declSpan
	inits := 0
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			fn, _ := info.Defs[d.Name].(*types.Func)
			key, recvName := "", receiverName(d)
			switch {
			case d.Recv == nil && d.Name.Name == "init":
				inits++
				key = u.id + "::init@" + path.Base(rel) + "#" + strconv.Itoa(inits)
			case fn != nil:
				key, _ = e.keyOf(fn)
			}
			if key == "" {
				// Unresolvable receiver (invalid code): fall back to the
				// declaration's own text.
				key = u.id + "::" + strings.TrimPrefix(recvName+"."+d.Name.Name, ".")
			}
			kind, qualified := "function", pkgName+"."+d.Name.Name
			if d.Recv != nil {
				kind, qualified = "method", pkgName+"."+recvName+"."+d.Name.Name
			}
			fattrs := attrs
			if strings.HasSuffix(rel, "_test.go") {
				fattrs = goTestAttrs(f, d, u.suites(), attrs)
			}
			fattrs = complexity.Go(d.Body).Attrs(fattrs)
			if !e.node(rel, codegraph.Node{Key: key, Kind: kind, Name: d.Name.Name, QualifiedName: qualified,
				StartLine: e.line(d.Pos()), EndLine: e.line(d.End()), Signature: render(e.s.fset, &ast.FuncDecl{Recv: d.Recv, Name: d.Name, Type: d.Type}),
				Summary: doc(d.Doc), Attrs: fattrs}) {
				continue
			}
			e.extracted(rel, key, "contains", e.line(d.Pos()))
			if d.Recv != nil {
				e.extracted(u.id+"::"+recvName, key, "method", e.line(d.Pos()))
			}
			e.refs(info, d.Type, key)
			if d.Recv != nil {
				e.refs(info, d.Recv, key)
			}
			if d.Body != nil {
				e.refs(info, d.Body, key)
				e.paramInvocations(info, d, rel, key)
				e.conversions(info, d, key)
				if strings.HasSuffix(rel, "_test.go") {
					e.fixtureRefs(info, d.Body, key, path.Dir(rel))
				}
				e.emitRoutes(u, rel, d, key, attrs)
				e.emitEntries(u, rel, f, d, key, attrs)
			}
			spans = append(spans, declSpan{docStart(d.Doc, d.Pos()), d.End(), key})
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch sp := spec.(type) {
				case *ast.TypeSpec:
					if key := e.emitType(u, rel, d, sp, pkgName, attrs); key != "" {
						spans = append(spans, declSpan{docStart(firstDoc(sp.Doc, d), sp.Pos()), sp.End(), key})
					}
				case *ast.ValueSpec:
					if key := e.emitValue(u, rel, d, sp, pkgName, attrs); key != "" {
						spans = append(spans, declSpan{docStart(firstDoc(sp.Doc, d), sp.Pos()), sp.End(), key})
						e.emitEntryValues(u, rel, f, sp, key, attrs)
					}
				}
			}
		}
	}
	e.emitRationale(rel, f, spans)
}

func (e *emitter) emitType(u *unit, rel string, d *ast.GenDecl, sp *ast.TypeSpec, pkgName string, attrs map[string]any) string {
	tn, _ := u.info.Defs[sp.Name].(*types.TypeName)
	key, ok := e.keyOf(tn)
	if !ok {
		return ""
	}
	kind := "type"
	switch {
	case sp.Assign.IsValid():
		kind = "type_alias"
	default:
		switch sp.Type.(type) {
		case *ast.StructType:
			kind = "struct"
		case *ast.InterfaceType:
			kind = "interface"
		}
	}
	sig := render(e.s.fset, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{Name: sp.Name, TypeParams: sp.TypeParams, Assign: sp.Assign, Type: sp.Type}}})
	if kind == "struct" || kind == "interface" {
		if i := strings.Index(sig, "{"); i > 0 {
			sig = strings.TrimSpace(sig[:i])
		}
	}
	if !e.node(rel, codegraph.Node{Key: key, Kind: kind, Name: sp.Name.Name, QualifiedName: pkgName + "." + sp.Name.Name,
		StartLine: e.line(sp.Pos()), EndLine: e.line(sp.End()), Signature: sig, Summary: doc(firstDoc(sp.Doc, d)), Attrs: attrs}) {
		return ""
	}
	e.schemaRef(key, firstDoc(sp.Doc, d), e.line(sp.Pos()))
	if kind == "struct" {
		e.apiType(u, key, sp.Name.Name)
	}
	e.extracted(rel, key, "contains", e.line(sp.Pos()))
	if sp.TypeParams != nil {
		e.refs(u.info, sp.TypeParams, key)
	}
	switch t := sp.Type.(type) {
	case *ast.StructType:
		for _, fld := range t.Fields.List {
			if len(fld.Names) == 0 {
				if dst := e.namedKey(u.info, fld.Type); dst != "" {
					e.extracted(key, dst, "embeds", e.line(fld.Pos()))
					continue
				}
			}
			e.refs(u.info, fld.Type, key)
			if kind == "struct" {
				e.emitFields(u, rel, key, pkgName+"."+sp.Name.Name, fld, attrs)
			}
		}
	case *ast.InterfaceType:
		for _, m := range t.Methods.List {
			ft, isMethod := m.Type.(*ast.FuncType)
			if len(m.Names) == 0 || !isMethod {
				if dst := e.namedKey(u.info, m.Type); dst != "" {
					e.extracted(key, dst, "embeds", e.line(m.Pos()))
				} else {
					e.refs(u.info, m.Type, key)
				}
				continue
			}
			for _, name := range m.Names {
				mk := key + "." + name.Name
				if e.node(rel, codegraph.Node{Key: mk, Kind: "method", Name: name.Name,
					QualifiedName: pkgName + "." + sp.Name.Name + "." + name.Name, StartLine: e.line(m.Pos()), EndLine: e.line(m.End()),
					Signature: name.Name + strings.TrimPrefix(render(e.s.fset, ft), "func"), Summary: doc(m.Doc), Attrs: attrs}) {
					e.extracted(key, mk, "method", e.line(m.Pos()))
					e.extracted(rel, mk, "contains", e.line(m.Pos()))
					e.refs(u.info, ft, mk)
				}
			}
		}
	default:
		e.refs(u.info, sp.Type, key)
	}
	return key
}

// emitFields records the named fields of one struct field list entry.
func (e *emitter) emitFields(u *unit, rel, owner, qualified string, fld *ast.Field, attrs map[string]any) {
	summary := doc(fld.Doc)
	if summary == "" {
		summary = doc(fld.Comment)
	}
	for _, name := range fld.Names {
		v, _ := u.info.Defs[name].(*types.Var)
		if v == nil {
			continue
		}
		fk, ok := e.keyOf(v)
		if !ok {
			continue
		}
		if e.node(rel, codegraph.Node{Key: fk, Kind: "field", Name: name.Name, QualifiedName: qualified + "." + name.Name,
			StartLine: e.line(fld.Pos()), EndLine: e.line(fld.End()),
			Signature: name.Name + " " + render(e.s.fset, fld.Type), Summary: summary, Attrs: attrs}) {
			e.extracted(owner, fk, "contains", e.line(name.Pos()))
			e.extracted(rel, fk, "contains", e.line(name.Pos()))
			e.refs(u.info, fld.Type, fk)
		}
	}
}

func (e *emitter) emitValue(u *unit, rel string, d *ast.GenDecl, sp *ast.ValueSpec, pkgName string, attrs map[string]any) string {
	kind := "variable"
	if d.Tok == token.CONST {
		kind = "constant"
	}
	first := ""
	for _, name := range sp.Names {
		key, ok := e.keyOf(u.info.Defs[name])
		if !ok {
			continue
		}
		sig := render(e.s.fset, &ast.GenDecl{Tok: d.Tok, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{name}, Type: sp.Type}}})
		if obj := u.info.Defs[name]; sp.Type == nil && obj != nil && validType(obj.Type()) {
			// No declared type: show the inferred one, qualified like source.
			sig += " " + types.TypeString(obj.Type(), types.RelativeTo(u.pkg))
		}
		if e.node(rel, codegraph.Node{Key: key, Kind: kind, Name: name.Name, QualifiedName: pkgName + "." + name.Name,
			StartLine: e.line(sp.Pos()), EndLine: e.line(sp.End()), Signature: sig, Summary: doc(firstDoc(sp.Doc, d)), Attrs: attrs}) {
			e.extracted(rel, key, "contains", e.line(name.Pos()))
			if first == "" {
				first = key
			}
		}
	}
	if first != "" {
		if d.Tok == token.VAR {
			e.emitEmbeds(rel, d, sp, first)
		}
		if sp.Type != nil {
			e.refs(u.info, sp.Type, first)
		}
		for _, v := range sp.Values {
			e.refs(u.info, v, first)
		}
		e.conversions(u.info, sp, first)
	}
	return first
}

// namedKey is the key of the corpus type a (possibly pointer or
// instantiated) type expression names, for embedding.
func (e *emitter) namedKey(info *types.Info, x ast.Expr) string {
	for {
		switch t := x.(type) {
		case *ast.StarExpr:
			x = t.X
			continue
		case *ast.IndexExpr:
			x = t.X
			continue
		case *ast.IndexListExpr:
			x = t.X
			continue
		case *ast.SelectorExpr:
			x = t.Sel
			continue
		case *ast.Ident:
			k, _ := e.keyOf(info.Uses[t])
			return k
		}
		return ""
	}
}

// refs records calls and references from src to corpus declarations used in
// n. A function used as a call's callee is a call; any other use is a
// reference.
func (e *emitter) refs(info *types.Info, n ast.Node, src string) {
	callees := map[*ast.Ident]bool{}
	ast.Inspect(n, func(x ast.Node) bool {
		if c, ok := x.(*ast.CallExpr); ok {
			if id := calleeIdent(c.Fun); id != nil {
				callees[id] = true
			}
		}
		return true
	})
	ast.Inspect(n, func(x ast.Node) bool {
		id, ok := x.(*ast.Ident)
		if !ok {
			return true
		}
		obj := info.Uses[id]
		dst, ok := e.keyOf(obj)
		if !ok {
			if callees[id] {
				e.anonymousCall(obj, src, e.line(id.Pos()))
				if _, isVar := obj.(*types.Var); isVar {
					e.dynamicCall(src)
				}
			}
			return true
		}
		kind := "references"
		if _, isFunc := obj.(*types.Func); isFunc && callees[id] {
			kind = "calls"
		} else if callees[id] && isFuncField(obj) {
			// A call through a function-typed field (cobra's c.RunE(c,
			// args)): what a caller stores there runs here, which callback
			// summaries need (docs/decisions/reference-graphs.md).
			kind = "invokes"
		}
		e.extracted(src, dst, kind, e.line(id.Pos()))
		return true
	})
	e.externalRefs(info, n, src, callees)
	e.envRefs(info, n, src)
	e.viperRefs(info, n, src)
	e.cobraRefs(info, n, src)
	e.mcpRefs(info, n, src)
	e.commandLines(info, n, src)
	e.metricDefs(info, n, src)
	e.sqlRefs(info, n, src)
	ast.Inspect(n, func(x ast.Node) bool {
		if lit, ok := x.(*ast.BasicLit); ok && lit.Kind == token.STRING && len(lit.Value) < 300 {
			if v, err := strconv.Unquote(lit.Value); err == nil {
				e.policy = append(e.policy, extract.PolicyRefs(src, v, e.line(lit.Pos()))...)
			}
		}
		return true
	})
}

func calleeIdent(x ast.Expr) *ast.Ident {
	for {
		switch t := x.(type) {
		case *ast.ParenExpr:
			x = t.X
		case *ast.IndexExpr:
			x = t.X
		case *ast.IndexListExpr:
			x = t.X
		case *ast.SelectorExpr:
			return t.Sel
		case *ast.Ident:
			return t
		default:
			return nil
		}
	}
}

// rationaleRe matches graphify's rationale markers at the start of a
// comment line.
var rationaleRe = regexp.MustCompile(`^(NOTE|WHY|HACK|IMPORTANT)(\([^)]*\))?:\s*(.+)`)

// emitRationale turns NOTE:/WHY:/HACK:/IMPORTANT: comments into rationale
// nodes linked to the declaration they sit in or document.
func (e *emitter) emitRationale(rel string, f *ast.File, spans []declSpan) {
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(c.Text, "/*"), "*/"), "//"))
			for i, ln := range strings.Split(text, "\n") {
				m := rationaleRe.FindStringSubmatch(strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(ln), "*")))
				if m == nil {
					continue
				}
				line := e.line(c.Pos()) + i
				key := rel + "#L" + strconv.Itoa(line)
				target := rel
				for _, sp := range spans {
					if c.Pos() >= sp.pos && c.Pos() <= sp.end {
						target = sp.key
						break
					}
				}
				if e.node(rel, codegraph.Node{Key: key, Kind: "rationale", Name: clip(m[1]+": "+m[3], 120),
					StartLine: line, EndLine: line, Summary: strings.TrimSpace(cg.Text())}) {
					e.extracted(key, target, "rationale_for", line)
					e.extracted(rel, key, "contains", line)
				}
			}
		}
	}
}

// emitImplements links corpus types to the corpus interfaces they satisfy,
// using the library packages (as importers see them) so every type and
// interface comes from one consistent type-checking pass.
func (e *emitter) emitImplements(importPaths []string) {
	type named struct {
		key string
		t   types.Type
	}
	var concretes, ifaces []named
	for _, ip := range importPaths {
		tp := e.s.libs[ip]
		if tp == nil {
			continue
		}
		scope := tp.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			n, ok := tn.Type().(*types.Named)
			if !ok || n.TypeParams().Len() > 0 {
				continue
			}
			key, ok := e.keyOf(tn)
			if !ok {
				continue
			}
			if it, isIface := n.Underlying().(*types.Interface); isIface {
				if it.NumMethods() > 0 && it.IsMethodSet() {
					ifaces = append(ifaces, named{key, n})
				}
				continue
			}
			concretes = append(concretes, named{key, n})
		}
	}
	for _, c := range concretes {
		if !validType(c.t.Underlying()) {
			continue
		}
		// The pointer method set includes value-receiver methods.
		mset := types.NewMethodSet(types.NewPointer(c.t))
		for _, i := range ifaces {
			it := i.t.Underlying().(*types.Interface)
			if !satisfies(mset, it) {
				continue
			}
			e.edge(c.key, i.key, "implements", 0, codegraph.ProvenanceInferred, implementsOK)
			e.emitDispatch(mset, it)
		}
		e.matchAnonymous(mset)
	}
	e.emitAnonymousCalls()
}

// emitDispatch links each of it's methods to the method of mset that a
// call through it may run: an indirect_call, inferred. A caller of the
// interface method then depends on every implementation, so graph_affected
// on a method reaches what calls it through an interface (a test handing an
// extractor to extracttest.Run), and callers of the interface method see
// where the call can go. it is satisfied by mset (satisfies).
func (e *emitter) emitDispatch(mset *types.MethodSet, it *types.Interface) {
	for m := range it.Methods() {
		impl := mset.Lookup(m.Pkg(), m.Name()).Obj()
		from, ok1 := e.keyOf(m)
		to, ok2 := e.keyOf(impl)
		if ok1 && ok2 && from != to {
			e.edge(from, to, "indirect_call", 0, codegraph.ProvenanceInferred, implementsOK)
		}
	}
}

// satisfies is a conservative interface check. types.Implements answers
// true whenever a type involved is invalid (to avoid follow-on compiler
// errors), and types from outside the corpus are invalid here; so instead
// every interface method must be in the method set with an identical
// signature. Methods promoted through embedded types from outside the
// corpus are not in the method set, so such types never match.
func satisfies(mset *types.MethodSet, it *types.Interface) bool {
	for i := range it.NumMethods() {
		m := it.Method(i)
		sel := mset.Lookup(m.Pkg(), m.Name())
		if sel == nil {
			return false
		}
		f, ok := sel.Obj().(*types.Func)
		if !ok || !types.Identical(f.Type(), m.Type()) {
			return false
		}
	}
	return true
}

func validType(t types.Type) bool {
	b, ok := t.(*types.Basic)
	return !ok || b.Kind() != types.Invalid
}

// dynamicCall counts a call from src through a function value: a
// parameter, variable or field holding a function.
func (e *emitter) dynamicCall(src string) {
	if f, ok := e.keyFile[src]; ok {
		if e.dynamic == nil {
			e.dynamic = map[string]int{}
		}
		e.dynamic[f]++
	}
}

// files assembles the per-file records: each edge goes to the file that
// defines its source node, and edges to keys that were never emitted are
// dropped, except environment variables, whose nodes extract.Link adds.
func (e *emitter) files() []codegraph.File {
	for _, ed := range e.edges {
		srcFile, ok := e.keyFile[ed.Src]
		if !ok {
			continue
		}
		if _, ok := e.keyFile[ed.Dst]; !ok && !strings.HasPrefix(ed.Dst, extract.EnvKey("")) && !strings.HasPrefix(ed.Dst, extract.ConfigKey("")) {
			continue
		}
		r := e.recs[srcFile]
		r.Edges = append(r.Edges, ed)
	}
	out := make([]codegraph.File, 0, len(e.recs))
	for _, r := range e.recs {
		if v := e.dynamic[r.Path]; v > 0 {
			for i := range r.Nodes {
				if n := &r.Nodes[i]; n.Key == r.Path && n.Kind == "file" {
					n.Attrs = maps.Clone(n.Attrs)
					if n.Attrs == nil {
						n.Attrs = map[string]any{}
					}
					n.Attrs[codegraph.AttrUnresolvedCalls] = v
				}
			}
		}
		slices.SortFunc(r.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
		slices.SortFunc(r.Edges, func(a, b codegraph.Edge) int {
			if c := strings.Compare(a.Src, b.Src); c != 0 {
				return c
			}
			if c := strings.Compare(a.Dst, b.Dst); c != 0 {
				return c
			}
			return strings.Compare(a.Kind, b.Kind)
		})
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func receiverName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return ""
	}
	x := d.Recv.List[0].Type
	for {
		switch t := x.(type) {
		case *ast.StarExpr:
			x = t.X
		case *ast.ParenExpr:
			x = t.X
		case *ast.IndexExpr:
			x = t.X
		case *ast.IndexListExpr:
			x = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

func render(fset *token.FileSet, n ast.Node) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, n); err != nil {
		return ""
	}
	return strings.Join(strings.Fields(buf.String()), " ")
}

func doc(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	return strings.TrimSpace(cg.Text())
}

func firstDoc(spec *ast.CommentGroup, d *ast.GenDecl) *ast.CommentGroup {
	if spec != nil {
		return spec
	}
	if len(d.Specs) == 1 {
		return d.Doc
	}
	return nil
}

func docStart(cg *ast.CommentGroup, pos token.Pos) token.Pos {
	if cg != nil {
		return cg.Pos()
	}
	return pos
}

func packageDoc(files []*ast.File) string {
	for _, f := range files {
		if f.Doc != nil {
			return doc(f.Doc)
		}
	}
	return ""
}

// clip cuts s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
