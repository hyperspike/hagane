// Package protobuf extracts Protocol Buffers schemas (.proto files) into
// the code graph with protocompile's parser.
//
// Each file gives a file node and nodes for its messages, enums, services,
// rpcs, fields and enum values, keyed by file and proto name
// (`proto/a/v1/a.proto::Service.Method`, `...::Request.files`) with full
// proto names as qualified names. Each package gives one package node,
// which contains its files.
//
// Imports resolve through the include roots of buf.yaml and buf.work.yaml
// files (extracted), else by unique path suffix (inferred). Field, map,
// rpc and extendee type names resolve by protobuf scoping, innermost scope
// outwards, among the file and what it imports; a name only found
// elsewhere in the corpus is inferred, or ambiguous when two or three files
// define it. See docs/decisions/extraction-coverage.md.
package protobuf

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bufbuild/protocompile/ast"
	"github.com/bufbuild/protocompile/parser"
	"github.com/bufbuild/protocompile/reporter"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

const (
	// MaxSource is the largest file parsed; larger ones are skipped with a
	// warning.
	MaxSource    = 4 << 20
	maxSummary   = 1000
	maxSignature = 300
	maxName      = 1024
	maxQual      = 2048
	maxAmbiguous = 3
)

var (
	certain   = tier{codegraph.ProvenanceExtracted, 100}
	unique    = tier{codegraph.ProvenanceInferred, 60}
	ambiguous = tier{codegraph.ProvenanceAmbiguous, 25}
)

type tier struct {
	prov string
	conf int
}

func weaker(a, b tier) tier {
	if b.conf < a.conf {
		return b
	}
	return a
}

// Extractor is the Protocol Buffers extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "protobuf" }

func isProto(name string) bool { return strings.EqualFold(path.Ext(name), ".proto") }

func isBufConfig(name string) bool {
	switch name {
	case "buf.yaml", "buf.yml", "buf.work.yaml", "buf.work.yml":
		return true
	}
	return false
}

// Extract implements extract.Extractor.
func (Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	fsys := extract.FSOf(opts)
	var protos, configs []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool { return isProto(name) || isBufConfig(name) },
		func(rel string) error {
			if isProto(rel) {
				protos = append(protos, rel)
			} else {
				configs = append(configs, rel)
			}
			return nil
		}); err != nil {
		return nil, nil, err
	}
	if len(protos) == 0 {
		return nil, nil, nil
	}
	c := newCorpus()
	for _, rel := range configs {
		if src, err := fs.ReadFile(fsys, rel); err == nil && len(src) <= MaxSource {
			c.roots = append(c.roots, bufRoots(rel, src)...)
		}
	}
	slices.Sort(c.roots)
	c.roots = slices.Compact(c.roots)

	var warnings []string
	for _, rel := range protos {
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
		f, warn := parseFile(rel, src)
		if warn != "" {
			warnings = append(warnings, rel+": "+warn)
		}
		if f != nil {
			c.add(f)
		}
	}
	c.resolve()
	files := make([]codegraph.File, 0, len(c.files))
	for _, f := range c.files {
		files = append(files, f.finish())
	}
	return files, warnings, nil
}

// parseFile parses and walks one file. Syntax errors keep what parsed and
// give one warning; only a parser panic loses the file.
func parseFile(rel string, src []byte) (f *file, warn string) {
	if !utf8.Valid(src) {
		return nil, "skipped, not UTF-8"
	}
	defer func() {
		if r := recover(); r != nil {
			f, warn = nil, fmt.Sprintf("skipped, parser failed: %v", r)
		}
	}()
	var first error
	h := reporter.NewHandler(reporter.NewReporter(func(err reporter.ErrorWithPos) error {
		if first == nil {
			first = err
		}
		return nil
	}, nil))
	tree, err := parser.Parse(rel, strings.NewReader(string(src)), h)
	if tree == nil {
		return nil, fmt.Sprintf("skipped: %v", err)
	}
	if first == nil && err != nil && !errors.Is(err, reporter.ErrInvalidSource) {
		first = err
	}
	if first != nil {
		warn = fmt.Sprintf("parse error, partly extracted: %v", first)
	}
	f = newFile(rel, src, tree)
	f.walk()
	return f, warn
}

// imp is an import statement.
type imp struct {
	path   string
	public bool
	line   int
}

// use is a type name to resolve: a field, map value, rpc or extendee type.
type use struct {
	src, name, scope string
	line             int
}

// file is one .proto file being extracted.
type file struct {
	rel   string
	tree  *ast.FileNode
	lines int
	pkg   string
	pkgAt ast.Node // the package statement, for its comment

	imports []imp
	uses    []use
	// types are the full names of the messages and enums defined here.
	types map[string]string // full name -> key
	nodes []codegraph.Node
	index map[string]int
	edges map[[3]string]codegraph.Edge
	// visible maps the files whose definitions this file sees (itself,
	// its imports and their public imports) to how surely it sees them.
	visible map[string]tier
	// importTiers are the resolved imports with their confidence.
	importTiers map[string]tier
	publics     []string // resolved public imports
}

func newFile(rel string, src []byte, tree *ast.FileNode) *file {
	n := strings.Count(string(src), "\n")
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	f := &file{rel: rel, tree: tree, lines: max(n, 1), types: map[string]string{}, index: map[string]int{},
		edges: map[[3]string]codegraph.Edge{}, importTiers: map[string]tier{}}
	f.node(codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: f.lines})
	return f
}

// node adds n unless its key exists, and reports whether it did.
func (f *file) node(n codegraph.Node) bool {
	if _, dup := f.index[n.Key]; dup || n.Name == "" {
		return false
	}
	n.Name = clip(n.Name, maxName)
	n.QualifiedName = clip(n.QualifiedName, maxQual)
	n.Signature = clip(flatten(n.Signature), maxSignature)
	n.Summary = clip(n.Summary, maxSummary)
	f.index[n.Key] = len(f.nodes)
	f.nodes = append(f.nodes, n)
	return true
}

// edge adds src -kind-> dst, keeping the strongest of duplicates.
func (f *file) edge(src, dst, kind string, t tier, line int) {
	if src == dst {
		return
	}
	id := [3]string{src, dst, kind}
	if prev, ok := f.edges[id]; ok && (prev.Confidence > t.conf || prev.Confidence == t.conf && prev.Line <= line) {
		return
	}
	f.edges[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: t.prov, Confidence: t.conf, Line: line}
}

func (f *file) finish() codegraph.File {
	slices.SortFunc(f.nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	edges := make([]codegraph.Edge, 0, len(f.edges))
	for _, e := range f.edges {
		edges = append(edges, e)
	}
	slices.SortFunc(edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		if x := strings.Compare(a.Dst, b.Dst); x != 0 {
			return x
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return codegraph.File{Path: f.rel, Language: "protobuf", Nodes: f.nodes, Edges: edges}
}

func (f *file) info(n ast.Node) ast.NodeInfo { return f.tree.NodeInfo(n) }

func (f *file) lineOf(n ast.Node) int { return max(f.info(n).Start().Line, 1) }

// span is n's first and last line.
func (f *file) span(n ast.Node) (int, int) {
	i := f.info(n)
	s := max(i.Start().Line, 1)
	return s, max(i.End().Line, s)
}

func join(scope, name string) string {
	if scope == "" {
		return name
	}
	return scope + "." + name
}

// walk records the file's package, imports and declarations.
func (f *file) walk() {
	for _, d := range f.tree.Decls {
		switch v := d.(type) {
		case *ast.PackageNode:
			if f.pkgAt == nil && v.Name != nil {
				f.pkg, f.pkgAt = string(v.Name.AsIdentifier()), v
			}
		case *ast.ImportNode:
			if v.Name != nil {
				if p := path.Clean(v.Name.AsString()); p != "." && !strings.HasPrefix(p, "../") && !path.IsAbs(p) {
					f.imports = append(f.imports, imp{path: p, public: v.Public != nil, line: f.lineOf(v)})
				}
			}
		}
	}
	for _, d := range f.tree.Decls {
		switch v := d.(type) {
		case *ast.MessageNode:
			if v.Name != nil {
				f.message(v, v.Name.Val, "message "+v.Name.Val, v.MessageBody, f.rel, "")
			}
		case *ast.EnumNode:
			f.enum(v, f.rel, "")
		case *ast.ServiceNode:
			f.service(v)
		case *ast.ExtendNode:
			f.extend(v, f.rel, "")
		}
	}
}

// child is the key and proto path of name inside proto path ppath.
func (f *file) child(ppath, name string) (key, cpath string) {
	cpath = join(ppath, name)
	return f.rel + "::" + cpath, cpath
}

// declare adds a declaration node contained by its parent and the file.
func (f *file) declare(n codegraph.Node, parent string, at ast.Node) bool {
	n.StartLine, n.EndLine = f.span(at)
	if n.Summary == "" {
		n.Summary = f.summary(at)
	}
	if !f.node(n) {
		return false
	}
	f.edge(f.rel, n.Key, "contains", certain, n.StartLine)
	if parent != f.rel {
		f.edge(parent, n.Key, "contains", certain, n.StartLine)
	}
	return true
}

func (f *file) message(at ast.Node, name, sig string, body ast.MessageBody, parent, ppath string) string {
	key, mpath := f.child(ppath, name)
	full := join(f.pkg, mpath)
	if !f.declare(codegraph.Node{Key: key, Kind: "message", Name: name, QualifiedName: full, Signature: sig}, parent, at) {
		return ""
	}
	f.types[full] = key
	for _, d := range body.Decls {
		f.member(d, key, mpath, full, "")
	}
	return key
}

// member handles one declaration in a message body (or a oneof's, named
// oneof).
func (f *file) member(d ast.Node, key, mpath, full, oneof string) {
	switch v := d.(type) {
	case *ast.FieldNode:
		if v.Name == nil || v.FldType == nil {
			return
		}
		typ := string(v.FldType.AsIdentifier())
		if fk := f.field(v, v.Name.Val, label(v.Label)+typ+" "+v.Name.Val+tag(v.Tag), key, mpath, full, oneof); fk != "" {
			f.typeUse(fk, typ, full, v.FldType)
		}
	case *ast.MapFieldNode:
		if v.Name == nil || v.MapType == nil || v.MapType.KeyType == nil || v.MapType.ValueType == nil {
			return
		}
		val := string(v.MapType.ValueType.AsIdentifier())
		sig := "map<" + v.MapType.KeyType.Val + ", " + val + "> " + v.Name.Val + tag(v.Tag)
		if fk := f.field(v, v.Name.Val, sig, key, mpath, full, oneof); fk != "" {
			f.typeUse(fk, val, full, v.MapType.ValueType)
		}
	case *ast.GroupNode:
		f.group(v, key, mpath, full, oneof)
	case *ast.OneofNode:
		if v.Name == nil {
			return
		}
		for _, e := range v.Decls {
			f.member(e, key, mpath, full, v.Name.Val)
		}
	case *ast.MessageNode:
		if v.Name != nil {
			f.message(v, v.Name.Val, "message "+v.Name.Val, v.MessageBody, key, mpath)
		}
	case *ast.EnumNode:
		f.enum(v, key, mpath)
	case *ast.ExtendNode:
		f.extend(v, key, mpath)
	}
}

// group is a proto2 group: a field and the message type it defines.
func (f *file) group(v *ast.GroupNode, key, mpath, full, oneof string) {
	if v.Name == nil {
		return
	}
	mk := f.message(v, v.Name.Val, label(v.Label)+"group "+v.Name.Val+tag(v.Tag), v.MessageBody, key, mpath)
	if fk := f.field(v, strings.ToLower(v.Name.Val), label(v.Label)+"group "+v.Name.Val+tag(v.Tag), key, mpath, full, oneof); fk != "" && mk != "" {
		f.edge(fk, mk, "references", certain, f.lineOf(v))
	}
}

// field adds a field node of the message key (full name full) and returns
// its key, or "" if it was a duplicate.
func (f *file) field(at ast.Node, name, sig, key, mpath, full, oneof string) string {
	fk, _ := f.child(mpath, name)
	if _, taken := f.index[fk]; taken {
		fk += "#field"
	}
	var attrs map[string]any
	if oneof != "" {
		attrs = map[string]any{"oneof": oneof}
	}
	if !f.declare(codegraph.Node{Key: fk, Kind: "field", Name: name, QualifiedName: join(full, name), Signature: sig,
		Summary: f.memberSummary(at), Attrs: attrs}, key, at) {
		return ""
	}
	return fk
}

func (f *file) enum(v *ast.EnumNode, parent, ppath string) {
	if v.Name == nil {
		return
	}
	key, epath := f.child(ppath, v.Name.Val)
	full := join(f.pkg, epath)
	if !f.declare(codegraph.Node{Key: key, Kind: "enum", Name: v.Name.Val, QualifiedName: full, Signature: "enum " + v.Name.Val}, parent, v) {
		return
	}
	f.types[full] = key
	for _, d := range v.Decls {
		ev, ok := d.(*ast.EnumValueNode)
		if !ok || ev.Name == nil {
			continue
		}
		sig := ev.Name.Val
		if ev.Number != nil {
			sig += " = " + f.info(ev.Number).RawText()
		}
		vk, _ := f.child(epath, ev.Name.Val)
		f.declare(codegraph.Node{Key: vk, Kind: "enum_member", Name: ev.Name.Val, QualifiedName: join(full, ev.Name.Val),
			Signature: sig, Summary: f.memberSummary(ev)}, key, ev)
	}
}

func (f *file) service(v *ast.ServiceNode) {
	if v.Name == nil {
		return
	}
	key, spath := f.child("", v.Name.Val)
	full := join(f.pkg, spath)
	if !f.declare(codegraph.Node{Key: key, Kind: "service", Name: v.Name.Val, QualifiedName: full, Signature: "service " + v.Name.Val}, f.rel, v) {
		return
	}
	for _, d := range v.Decls {
		r, ok := d.(*ast.RPCNode)
		if !ok || r.Name == nil || r.Input == nil || r.Output == nil || r.Input.MessageType == nil || r.Output.MessageType == nil {
			continue
		}
		in, out := string(r.Input.MessageType.AsIdentifier()), string(r.Output.MessageType.AsIdentifier())
		sig := "rpc " + r.Name.Val + "(" + stream(r.Input) + in + ") returns (" + stream(r.Output) + out + ")"
		rk, _ := f.child(spath, r.Name.Val)
		if !f.node(codegraph.Node{Key: rk, Kind: "rpc", Name: r.Name.Val, QualifiedName: join(full, r.Name.Val),
			Signature: sig, Summary: f.memberSummary(r)}) {
			continue
		}
		n := &f.nodes[f.index[rk]]
		n.StartLine, n.EndLine = f.span(r)
		f.edge(f.rel, rk, "contains", certain, n.StartLine)
		f.edge(key, rk, "method", certain, n.StartLine)
		f.typeUse(rk, in, full, r.Input.MessageType)
		f.typeUse(rk, out, full, r.Output.MessageType)
		f.httpRoutes(r, rk, n.StartLine)
	}
}

// extend adds an extend block's fields to the scope it appears in
// (parent, proto path ppath), each referencing the extended message.
func (f *file) extend(v *ast.ExtendNode, parent, ppath string) {
	if v.Extendee == nil {
		return
	}
	extendee := string(v.Extendee.AsIdentifier())
	scope := join(f.pkg, ppath)
	for _, d := range v.Decls {
		var (
			fk  string
			typ string
			at  ast.IdentValueNode
		)
		switch fl := d.(type) {
		case *ast.FieldNode:
			if fl.Name == nil || fl.FldType == nil {
				continue
			}
			typ, at = string(fl.FldType.AsIdentifier()), fl.FldType
			fk = f.extension(fl, fl.Name.Val, "extend "+extendee+": "+label(fl.Label)+typ+" "+fl.Name.Val+tag(fl.Tag), parent, ppath, scope)
		case *ast.GroupNode:
			if fl.Name == nil {
				continue
			}
			mk := f.message(fl, fl.Name.Val, label(fl.Label)+"group "+fl.Name.Val+tag(fl.Tag), fl.MessageBody, parent, ppath)
			fk = f.extension(fl, strings.ToLower(fl.Name.Val), "extend "+extendee+": "+label(fl.Label)+"group "+fl.Name.Val+tag(fl.Tag), parent, ppath, scope)
			if fk != "" && mk != "" {
				f.edge(fk, mk, "references", certain, f.lineOf(fl))
			}
		}
		if fk == "" {
			continue
		}
		f.uses = append(f.uses, use{src: fk, name: extendee, scope: scope, line: f.lineOf(v.Extendee)})
		if at != nil {
			f.typeUse(fk, typ, scope, at)
		}
	}
}

func (f *file) extension(at ast.Node, name, sig, parent, ppath, scope string) string {
	fk, _ := f.child(ppath, name)
	if _, taken := f.index[fk]; taken {
		fk += "#field"
	}
	if !f.declare(codegraph.Node{Key: fk, Kind: "field", Name: name, QualifiedName: join(scope, name), Signature: sig,
		Summary: f.memberSummary(at), Attrs: map[string]any{"extension": true}}, parent, at) {
		return ""
	}
	return fk
}

// typeUse records a reference from src to a non-scalar type name.
func (f *file) typeUse(src, name, scope string, at ast.Node) {
	if scalars[name] || name == "" {
		return
	}
	f.uses = append(f.uses, use{src: src, name: name, scope: scope, line: f.lineOf(at)})
}

var scalars = map[string]bool{
	"double": true, "float": true, "int32": true, "int64": true, "uint32": true, "uint64": true,
	"sint32": true, "sint64": true, "fixed32": true, "fixed64": true, "sfixed32": true, "sfixed64": true,
	"bool": true, "string": true, "bytes": true,
}

func label(l ast.FieldLabel) string {
	if l.KeywordNode == nil {
		return ""
	}
	return l.Val + " "
}

func tag(t *ast.UintLiteralNode) string {
	if t == nil {
		return ""
	}
	return fmt.Sprintf(" = %d", t.Val)
}

func stream(t *ast.RPCTypeNode) string {
	if t.Stream != nil {
		return "stream "
	}
	return ""
}

// summary is the comment block directly above n: the last leading
// comments with no blank line between them and n.
func (f *file) summary(n ast.Node) string {
	info := f.info(n)
	cs := info.LeadingComments()
	next := info.Start().Line
	var parts []string
	for i := cs.Len() - 1; i >= 0; i-- {
		c := cs.Index(i)
		if c.End().Line < next-1 {
			break
		}
		parts = append(parts, commentText(c.RawText()))
		next = c.Start().Line
	}
	slices.Reverse(parts)
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// memberSummary is a field's, value's or rpc's comment: the block above
// it, else one trailing on its last line.
func (f *file) memberSummary(n ast.Node) string {
	if s := f.summary(n); s != "" {
		return s
	}
	info := f.info(n)
	if cs := info.TrailingComments(); cs.Len() > 0 {
		if c := cs.Index(0); c.Start().Line == info.End().Line {
			return strings.TrimSpace(commentText(c.RawText()))
		}
	}
	return ""
}

// commentText strips comment markers: // and one following space, or /*
// */ with leading asterisks.
func commentText(raw string) string {
	if s, ok := strings.CutPrefix(raw, "//"); ok {
		return strings.TrimPrefix(strings.TrimRight(s, "\r\n"), " ")
	}
	s := strings.TrimSuffix(strings.TrimPrefix(raw, "/*"), "*/")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		l = strings.TrimSpace(l)
		l = strings.TrimSpace(strings.TrimLeft(l, "*"))
		lines[i] = l
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func flatten(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip cuts s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
