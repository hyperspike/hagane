package golang

import (
	"go/ast"
	"go/types"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Links from Go code generated from OpenAPI documents to their
// operations and schemas, through anchors the generators leave:
//
//   - oapi-codegen documents each method of its server interfaces
//     (ServerInterface, StrictServerInterface) with the operation it
//     serves: "// (GET /pets/{petId})". The method implements that
//     operation, and so does the method of every corpus type that
//     satisfies the interface, by method set. Clients (ClientInterface)
//     carry no such comment.
//   - Generated models name their schema: "Pet defines model for Pet."
//     (oapi-codegen), "Ref: #/components/schemas/Pet" (ogen),
//     "swagger:model Pet" (go-swagger). The type references the schema
//     node of that name.
//
// Operations resolve by qualified name ("GET /pets/{petId}", the method
// and path as written in the document) and schemas by name, both through
// extract.Link, extracted.

var (
	operationComment = regexp.MustCompile(`\((GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|TRACE) (/[^)\s]*)\)`)
	schemaComment    = regexp.MustCompile(`(?:\bdefines model for ([A-Za-z_][\w.-]*)\.|Ref: #/components/schemas/([^\s]+)|swagger:model ([A-Za-z_][\w.-]*))`)
)

// apiServer is an interface whose methods are documented with operations.
type apiServer struct {
	iface *types.Interface
	ops   map[string]string // method name -> operation qualified name
}

// emitAPI records the operation and schema refs described above. It runs
// after emitImplements, over the same library packages.
func (e *emitter) emitAPI(importPaths []string) {
	// Interface method comments are in the syntax, not the types: index
	// them by package directory, interface and method.
	docs := map[[3]string]string{} // dir, interface, method -> operation
	for rel, f := range e.s.parsed {
		dir := dirID(pathDir(rel))
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, sp := range gd.Specs {
				ts, ok := sp.(*ast.TypeSpec)
				if !ok {
					continue
				}
				it, ok := ts.Type.(*ast.InterfaceType)
				if !ok {
					continue
				}
				for _, m := range it.Methods.List {
					if m.Doc == nil || len(m.Names) != 1 {
						continue
					}
					if mm := operationComment.FindStringSubmatch(m.Doc.Text()); mm != nil {
						docs[[3]string{dir, ts.Name.Name, m.Names[0].Name}] = mm[1] + " " + mm[2]
					}
				}
			}
		}
	}
	if len(docs) == 0 {
		return
	}
	var servers []apiServer
	for _, ip := range importPaths {
		tp := e.s.libs[ip]
		if tp == nil {
			continue
		}
		dir := e.ids[ip]
		scope := tp.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok {
				continue
			}
			it, ok := tn.Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}
			s := apiServer{iface: it, ops: map[string]string{}}
			for i := range it.NumMethods() {
				m := it.Method(i)
				if op, ok := docs[[3]string{dir, name, m.Name()}]; ok {
					s.ops[m.Name()] = op
					if key, ok := e.keyOf(m); ok {
						e.apiRef(key, "implements", op, "operation", m)
					}
				}
			}
			if len(s.ops) > 0 {
				servers = append(servers, s)
			}
		}
	}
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
			if !ok || n.TypeParams().Len() > 0 || types.IsInterface(n) || !validType(n.Underlying()) {
				continue
			}
			mset := types.NewMethodSet(types.NewPointer(n))
			for _, s := range servers {
				if !satisfies(mset, s.iface) {
					continue
				}
				for m, op := range s.ops {
					if sel := mset.Lookup(tn.Pkg(), m); sel != nil {
						if key, ok := e.keyOf(sel.Obj()); ok {
							e.apiRef(key, "implements", op, "operation", sel.Obj())
						}
					}
				}
			}
		}
	}
	slices.SortFunc(e.api, func(a, b extract.Ref) int {
		return strings.Compare(a.Src+"\x00"+a.Kind+"\x00"+a.Qualified+a.Name, b.Src+"\x00"+b.Kind+"\x00"+b.Qualified+b.Name)
	})
	e.api = slices.CompactFunc(e.api, func(a, b extract.Ref) bool {
		return a.Src == b.Src && a.Kind == b.Kind && a.Qualified == b.Qualified && a.Name == b.Name
	})
}

func (e *emitter) apiRef(src, kind, qualified, nodeKind string, obj types.Object) {
	e.api = append(e.api, extract.Ref{Src: src, Kind: kind, Line: e.line(obj.Pos()), Qualified: qualified, NodeKind: nodeKind})
}

// schemaRef links a generated model type to its schema, from its doc.
func (e *emitter) schemaRef(key string, doc *ast.CommentGroup, line int) {
	if doc == nil {
		return
	}
	m := schemaComment.FindStringSubmatch(doc.Text())
	if m == nil {
		return
	}
	name := m[1] + m[2] + m[3]
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	e.api = append(e.api, extract.Ref{Src: key, Kind: "references", Line: line, NodeKind: "schema", Name: name})
}

func pathDir(rel string) string {
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		return rel[:i]
	}
	return ""
}
