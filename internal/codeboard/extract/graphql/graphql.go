// Package graphql extracts GraphQL into the code graph with
// vektah/gqlparser's parser: schema types, fields, enum members, unions,
// scalars and directives keyed by file and name
// (`schema/cart.graphqls::Cart.items`); named operations and fragments,
// whose selections reference the schema fields they select; operations
// embedded in gql and graphql tagged templates in TypeScript and
// JavaScript; and, with a gqlgen.yml, links from schema fields and types
// to the resolvers and models gqlgen generates. See
// docs/decisions/extraction-coverage.md.
package graphql

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the GraphQL extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "graphql" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

const (
	maxFile = 4 << 20
	// maxTokens bounds the parser's work on hostile input.
	maxTokens = 500_000
	maxDepth  = 32
)

func isGraphQL(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".graphql", ".graphqls", ".gql":
		return true
	}
	return false
}

func isScript(name string) bool {
	switch path.Ext(name) {
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".vue":
		return true
	}
	return false
}

// scriptLanguage is the language the TypeScript extractor gives a file,
// so embedded operations merge into its file.
func scriptLanguage(rel string) string {
	switch path.Ext(rel) {
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".vue":
		return "vue"
	}
	return "javascript"
}

// gqlTag finds gql`...`, graphql`...` and gql(`...`) templates.
var gqlTag = regexp.MustCompile("(?:\\bgql|\\bgraphql)(?:\\s*\\(\\s*|\\s*)`")

// file is one file being extracted.
type file struct {
	rel   string
	out   codegraph.File
	keys  map[string]bool
	edges map[[3]string]bool
	ops   []*opDoc // operation documents (a file, or each template)
	pend  []pending
	refs  []extract.Ref
}

// opDoc is a parsed operation document with the key prefix of its nodes.
type opDoc struct {
	doc  *ast.QueryDocument
	base int // lines before the document (an embedded template)
}

// typeDef is a schema type's declarations (definitions and extensions).
type typeDef struct {
	keys   []string
	fields map[string][]fieldDef
}

type fieldDef struct {
	key, typ string
}

type state struct {
	files []*file
	types map[string]*typeDef // type name -> declarations
	frags map[string][]string // fragment name -> keys
	roots map[ast.Operation]string
	dirs  map[string][]string // directive name -> keys
	// gqlgen is the corpus's gqlgen configurations.
	gqlgen   []*gqlgenConfig
	warnings []string
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths, scripts, configs, goMods []string
	if err := extract.WalkFiles(fsys, opts, func(n string) bool {
		return isGraphQL(n) || isScript(n) || n == "gqlgen.yml" || n == "gqlgen.yaml" || n == "go.mod"
	}, func(rel string) error {
		switch base := path.Base(rel); {
		case base == "gqlgen.yml" || base == "gqlgen.yaml":
			configs = append(configs, rel)
		case base == "go.mod":
			goMods = append(goMods, rel)
		case isGraphQL(rel):
			paths = append(paths, rel)
		default:
			scripts = append(scripts, rel)
		}
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	s := &state{types: map[string]*typeDef{}, frags: map[string][]string{}, dirs: map[string][]string{},
		roots: map[ast.Operation]string{ast.Query: "Query", ast.Mutation: "Mutation", ast.Subscription: "Subscription"}}
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		src, err := fs.ReadFile(fsys, p)
		if err != nil {
			s.warnings = append(s.warnings, p+": "+err.Error())
			continue
		}
		f := s.newFile(p, "graphql", string(src))
		if len(src) > maxFile {
			s.warnings = append(s.warnings, p+": skipped: too large")
			continue
		}
		s.document(f, string(src), 0)
	}
	if len(paths) > 0 || len(configs) > 0 {
		// Embedded operations matter only with a schema to resolve them
		// against, or none at all: a client of a remote API still names
		// its operations.
		for _, p := range scripts {
			if err := ctx.Err(); err != nil {
				return nil, nil, nil, err
			}
			src, err := fs.ReadFile(fsys, p)
			if err != nil || len(src) > maxFile || !gqlTag.Match(src) {
				continue
			}
			s.embedded(p, string(src))
		}
	}
	s.loadGqlgen(fsys, configs, goMods)
	var refs []extract.Ref
	out := make([]codegraph.File, 0, len(s.files))
	for _, f := range s.files {
		s.link(f)
		s.gqlgenLinks(f)
		refs = append(refs, f.refs...)
		slices.SortFunc(f.out.Edges, func(a, b codegraph.Edge) int {
			return strings.Compare(a.Src+"\x00"+a.Dst+"\x00"+a.Kind, b.Src+"\x00"+b.Dst+"\x00"+b.Kind)
		})
		out = append(out, f.out)
	}
	return out, refs, s.warnings, nil
}

func (s *state) newFile(rel, lang, src string) *file {
	lines := strings.Count(src, "\n")
	if len(src) > 0 && src[len(src)-1] != '\n' {
		lines++
	}
	f := &file{rel: rel, keys: map[string]bool{rel: true}, edges: map[[3]string]bool{},
		out: codegraph.File{Path: rel, Language: lang, Nodes: []codegraph.Node{{Key: rel, Kind: "file", Name: path.Base(rel),
			StartLine: 1, EndLine: max(lines, 1)}}}}
	s.files = append(s.files, f)
	return f
}

func (f *file) node(n codegraph.Node, parent string) bool {
	if f.keys[n.Key] || n.Name == "" {
		return false
	}
	f.keys[n.Key] = true
	n.Name = clip(n.Name, 200)
	n.Signature = clip(n.Signature, 400)
	n.Summary = clip(strings.TrimSpace(n.Summary), 2000)
	n.EndLine = max(n.EndLine, n.StartLine)
	f.out.Nodes = append(f.out.Nodes, n)
	f.edge(parent, n.Key, "contains", n.StartLine, codegraph.ProvenanceExtracted)
	return true
}

func (f *file) edge(src, dst, kind string, line int, prov string) {
	if src == dst || f.edges[[3]string{src, dst, kind}] {
		return
	}
	f.edges[[3]string{src, dst, kind}] = true
	conf := 100
	switch prov {
	case codegraph.ProvenanceInferred:
		conf = 60
	case codegraph.ProvenanceAmbiguous:
		conf = 25
	}
	f.out.Edges = append(f.out.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: prov, Confidence: conf, Line: line})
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

func line(p *ast.Position, base int) int {
	if p == nil {
		return 0
	}
	return p.Line + base
}

// document parses a .graphql file: a schema, else operations.
func (s *state) document(f *file, src string, base int) {
	sd, serr := parser.ParseSchemaWithLimit(&ast.Source{Name: f.rel, Input: src}, maxTokens)
	if serr == nil {
		s.schema(f, sd)
		return
	}
	qd, qerr := parser.ParseQueryWithTokenLimit(&ast.Source{Name: f.rel, Input: src}, maxTokens)
	if qerr == nil {
		s.operations(f, qd, base)
		return
	}
	s.warnings = append(s.warnings, f.rel+": "+firstLine(serr.Error()))
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

// ---- Schema ----

func kindOf(k ast.DefinitionKind) string {
	switch k {
	case ast.Object:
		return "type"
	case ast.Interface:
		return "interface"
	case ast.InputObject:
		return "input"
	case ast.Enum:
		return "enum"
	case ast.Union:
		return "union"
	case ast.Scalar:
		return "scalar"
	}
	return "type"
}

func keyword(k ast.DefinitionKind) string {
	switch k {
	case ast.Object:
		return "type"
	case ast.Interface:
		return "interface"
	case ast.InputObject:
		return "input"
	case ast.Enum:
		return "enum"
	case ast.Union:
		return "union"
	case ast.Scalar:
		return "scalar"
	}
	return ""
}

// typeText renders a type reference: [Item!]!.
func typeText(t *ast.Type) string {
	if t == nil {
		return ""
	}
	return t.String()
}

func (s *state) schema(f *file, sd *ast.SchemaDocument) {
	for _, sch := range append(slices.Clone(sd.Schema), sd.SchemaExtension...) {
		for _, ot := range sch.OperationTypes {
			s.roots[ot.Operation] = ot.Type
		}
	}
	for _, d := range sd.Directives {
		key := f.rel + "::@" + d.Name
		var args []string
		for _, a := range d.Arguments {
			args = append(args, a.Name+": "+typeText(a.Type))
		}
		sig := "directive @" + d.Name
		if len(args) > 0 {
			sig += "(" + strings.Join(args, ", ") + ")"
		}
		if f.node(codegraph.Node{Key: key, Kind: "directive", Name: "@" + d.Name, QualifiedName: "@" + d.Name, Signature: sig,
			Summary: d.Description, StartLine: line(d.Position, 0)}, f.rel) {
			s.dirs[d.Name] = append(s.dirs[d.Name], key)
			for _, a := range d.Arguments {
				f.pendType(key, "references", a.Type.Name(), line(a.Position, 0))
			}
		}
	}
	for _, ext := range []bool{false, true} {
		defs := sd.Definitions
		if ext {
			defs = sd.Extensions
		}
		for _, d := range defs {
			s.definition(f, d, ext)
		}
	}
}

func (s *state) definition(f *file, d *ast.Definition, ext bool) {
	key := f.rel + "::" + d.Name
	sig := keyword(d.Kind) + " " + d.Name
	if ext {
		sig = "extend " + sig
	}
	if len(d.Interfaces) > 0 {
		sig += " implements " + strings.Join(d.Interfaces, " & ")
	}
	if len(d.Types) > 0 {
		sig += " = " + strings.Join(d.Types, " | ")
	}
	end := line(d.Position, 0)
	for _, fd := range d.Fields {
		end = max(end, line(fd.Position, 0))
	}
	for _, ev := range d.EnumValues {
		end = max(end, line(ev.Position, 0))
	}
	if !f.node(codegraph.Node{Key: key, Kind: kindOf(d.Kind), Name: d.Name, QualifiedName: d.Name, Signature: sig,
		Summary: d.Description, StartLine: line(d.Position, 0), EndLine: end}, f.rel) {
		return
	}
	td := s.types[d.Name]
	if td == nil {
		td = &typeDef{fields: map[string][]fieldDef{}}
		s.types[d.Name] = td
	}
	td.keys = append(td.keys, key)
	l := line(d.Position, 0)
	if ext {
		// An extension extends its base type wherever it is declared.
		f.pendType(key, "inherits", d.Name, l)
	}
	for _, i := range d.Interfaces {
		f.pendType(key, "inherits", i, l)
	}
	for i, t := range d.Types {
		ln := l
		if i < len(d.TypePositions) {
			ln = line(d.TypePositions[i], 0)
		}
		f.pendType(key, "references", t, ln)
	}
	f.pendDirectives(key, d.Directives)
	for _, fd := range d.Fields {
		fk := key + "." + fd.Name
		var args []string
		for _, a := range fd.Arguments {
			args = append(args, a.Name+": "+typeText(a.Type))
		}
		fsig := fd.Name
		if len(args) > 0 {
			fsig += "(" + strings.Join(args, ", ") + ")"
		}
		fsig += ": " + typeText(fd.Type)
		if !f.node(codegraph.Node{Key: fk, Kind: "field", Name: fd.Name, QualifiedName: d.Name + "." + fd.Name, Signature: fsig,
			Summary: fd.Description, StartLine: line(fd.Position, 0)}, key) {
			continue
		}
		td.fields[fd.Name] = append(td.fields[fd.Name], fieldDef{key: fk, typ: fd.Type.Name()})
		f.pendType(fk, "references", fd.Type.Name(), line(fd.Position, 0))
		for _, a := range fd.Arguments {
			f.pendType(fk, "references", a.Type.Name(), line(a.Position, 0))
			f.pendDirectives(fk, a.Directives)
		}
		f.pendDirectives(fk, fd.Directives)
	}
	for _, ev := range d.EnumValues {
		f.node(codegraph.Node{Key: key + "." + ev.Name, Kind: "enum_member", Name: ev.Name, QualifiedName: d.Name + "." + ev.Name,
			Summary: ev.Description, StartLine: line(ev.Position, 0)}, key)
		f.pendDirectives(key+"."+ev.Name, ev.Directives)
	}
}

// pending are references by name, resolved once every file is read.
type pending struct {
	src, kind, name string
	line            int
	directive       bool
}

func (f *file) pendType(src, kind, name string, line int) {
	switch name {
	case "", "String", "Int", "Float", "Boolean", "ID":
		return
	}
	f.pend = append(f.pend, pending{src: src, kind: kind, name: name, line: line})
}

func (f *file) pendDirectives(src string, ds ast.DirectiveList) {
	for _, d := range ds {
		switch d.Name {
		case "deprecated", "skip", "include", "specifiedBy", "oneOf":
			continue
		}
		f.pend = append(f.pend, pending{src: src, kind: "references", name: d.Name, line: line(d.Position, 0),
			directive: true})
	}
}

// ---- Operations ----

func (s *state) operations(f *file, qd *ast.QueryDocument, base int) {
	for _, op := range qd.Operations {
		if op.Name == "" {
			continue // anonymous operations have no name to find them by
		}
		key := opKey(f.rel, op)
		f.node(codegraph.Node{Key: key, Kind: "operation", Name: op.Name, QualifiedName: string(op.Operation) + " " + op.Name,
			Signature: string(op.Operation) + " " + op.Name + variables(op.VariableDefinitions), Summary: op.Description,
			StartLine: line(op.Position, base), EndLine: lastLine(op.SelectionSet, line(op.Position, base), base)}, f.rel)
	}
	for _, fr := range qd.Fragments {
		key := f.rel + "::fragment " + fr.Name
		if f.node(codegraph.Node{Key: key, Kind: "fragment", Name: fr.Name, QualifiedName: "fragment " + fr.Name,
			Signature: "fragment " + fr.Name + " on " + fr.TypeCondition, Summary: fr.Description,
			StartLine: line(fr.Position, base), EndLine: lastLine(fr.SelectionSet, line(fr.Position, base), base)}, f.rel) {
			s.frags[fr.Name] = append(s.frags[fr.Name], key)
		}
	}
	f.ops = append(f.ops, &opDoc{doc: qd, base: base})
}

// opKey keys an operation by file, type and name ("web/cart.ts::query
// GetCart"), apart from the code declarations of the same file.
func opKey(rel string, op *ast.OperationDefinition) string {
	return rel + "::" + string(op.Operation) + " " + op.Name
}

func variables(vs ast.VariableDefinitionList) string {
	if len(vs) == 0 {
		return ""
	}
	var out []string
	for _, v := range vs {
		out = append(out, "$"+v.Variable+": "+typeText(v.Type))
	}
	return "(" + strings.Join(out, ", ") + ")"
}

func lastLine(ss ast.SelectionSet, l, base int) int {
	for _, sel := range ss {
		switch x := sel.(type) {
		case *ast.Field:
			l = max(l, lastLine(x.SelectionSet, line(x.Position, base), base))
		case *ast.InlineFragment:
			l = max(l, lastLine(x.SelectionSet, line(x.Position, base), base))
		case *ast.FragmentSpread:
			l = max(l, line(x.Position, base))
		}
	}
	return l
}

// embedded extracts operations in tagged templates, interpolations
// blanked (positions kept).
func (s *state) embedded(rel, src string) {
	var f *file
	for _, m := range gqlTag.FindAllStringIndex(src, -1) {
		start := m[1]
		end := templateEnd(src, start)
		if end < 0 {
			continue
		}
		body := blankInterpolations(src[start:end])
		base := strings.Count(src[:start], "\n")
		// Keep columns: the template's first line starts mid-line.
		qd, err := parser.ParseQueryWithTokenLimit(&ast.Source{Name: rel, Input: body}, maxTokens)
		if err != nil || len(qd.Operations)+len(qd.Fragments) == 0 {
			continue
		}
		if f == nil {
			f = s.newFile(rel, scriptLanguage(rel), src)
		}
		s.operations(f, qd, base)
	}
}

// templateEnd is the index of the backquote closing a template literal
// starting at i, or -1.
func templateEnd(src string, i int) int {
	depth := 0
	for j := i; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case '$':
			if j+1 < len(src) && src[j+1] == '{' {
				depth++
				j++
			}
		case '}':
			if depth > 0 {
				depth--
			}
		case '`':
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// blankInterpolations replaces ${...} with spaces, keeping newlines.
func blankInterpolations(s string) string {
	b := []byte(s)
	depth := 0
	for j := 0; j < len(b); j++ {
		if depth == 0 && b[j] == '$' && j+1 < len(b) && b[j+1] == '{' {
			depth = 1
			b[j], b[j+1] = ' ', ' '
			j++
			continue
		}
		if depth > 0 {
			switch b[j] {
			case '{':
				depth++
			case '}':
				depth--
			}
			if b[j] != '\n' {
				b[j] = ' '
			}
		}
	}
	return string(b)
}

// ---- Linking ----

// nearest keeps the keys nearest the file rel: in it, else its directory,
// else under the deepest ancestor holding any (one service's schema, not
// another's).
func nearest(rel string, keys []string) []string {
	if len(keys) <= 1 {
		return keys
	}
	fileOf := func(k string) string { f, _, _ := strings.Cut(k, "::"); return f }
	var same []string
	for _, k := range keys {
		if fileOf(k) == rel {
			same = append(same, k)
		}
	}
	if len(same) > 0 {
		return same
	}
	for dir := path.Dir(rel); ; dir = path.Dir(dir) {
		var in []string
		for _, k := range keys {
			if d := path.Dir(fileOf(k)); dir == "." || d == dir || strings.HasPrefix(d, dir+"/") {
				in = append(in, k)
			}
		}
		if len(in) > 0 || dir == "." || dir == "/" {
			return in
		}
	}
}

// link resolves f's pending names and walks its operations.
func (s *state) link(f *file) {
	for _, p := range f.pend {
		var keys []string
		if p.directive {
			keys = s.dirs[p.name]
		} else if td := s.types[p.name]; td != nil {
			keys = td.keys
		}
		keys = nearest(f.rel, slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return k == p.src }))
		s.edges(f, p.src, p.kind, keys, p.line)
	}
	for _, od := range f.ops {
		base := od.base
		for _, op := range od.doc.Operations {
			if op.Name == "" {
				continue
			}
			src := opKey(f.rel, op)
			s.selections(f, src, s.roots[op.Operation], op.SelectionSet, base, 0)
		}
		for _, fr := range od.doc.Fragments {
			src := f.rel + "::fragment " + fr.Name
			if td := s.types[fr.TypeCondition]; td != nil {
				s.edges(f, src, "references", nearest(f.rel, td.keys), line(fr.Position, base))
			}
			s.selections(f, src, fr.TypeCondition, fr.SelectionSet, base, 0)
		}
	}
}

func (s *state) edges(f *file, src, kind string, keys []string, line int) {
	switch {
	case len(keys) == 0:
	case len(keys) <= 3 && sameDir(keys):
		for _, k := range keys {
			f.edge(src, k, kind, line, codegraph.ProvenanceExtracted)
		}
	case len(keys) <= 3:
		for _, k := range keys {
			f.edge(src, k, kind, line, codegraph.ProvenanceAmbiguous)
		}
	}
}

func sameDir(keys []string) bool {
	dir := func(k string) string { f, _, _ := strings.Cut(k, "::"); return path.Dir(f) }
	for _, k := range keys[1:] {
		if dir(k) != dir(keys[0]) {
			return false
		}
	}
	return true
}

// selections references the schema fields a selection set selects on
// typ, recursively.
func (s *state) selections(f *file, src, typ string, ss ast.SelectionSet, base, depth int) {
	if depth > maxDepth {
		return
	}
	for _, sel := range ss {
		switch x := sel.(type) {
		case *ast.Field:
			if strings.HasPrefix(x.Name, "__") {
				continue
			}
			next := ""
			if td := s.types[typ]; td != nil {
				var keys []string
				for _, fd := range td.fields[x.Name] {
					keys = append(keys, fd.key)
				}
				keys = nearest(f.rel, keys)
				s.edges(f, src, "references", keys, line(x.Position, base))
				for _, fd := range td.fields[x.Name] {
					if slices.Contains(keys, fd.key) {
						next = fd.typ
						break
					}
				}
			}
			s.selections(f, src, next, x.SelectionSet, base, depth+1)
		case *ast.FragmentSpread:
			s.edges(f, src, "references", nearest(f.rel, s.frags[x.Name]), line(x.Position, base))
		case *ast.InlineFragment:
			t := typ
			if x.TypeCondition != "" {
				t = x.TypeCondition
				if td := s.types[t]; td != nil {
					s.edges(f, src, "references", nearest(f.rel, td.keys), line(x.Position, base))
				}
			}
			s.selections(f, src, t, x.SelectionSet, base, depth+1)
		}
	}
}
