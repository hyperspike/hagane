package golang

import (
	"go/ast"
	"go/constant"
	"go/types"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// GORM models link to their tables (docs/decisions/orm-table-links.md).
// GORM itself is outside the corpus, so its types are unknown to the type
// checker; models are found through what is: a struct embedding
// gorm.Model or with gorm struct tags, a type with a TableName method
// returning a constant, and composite literals passed to AutoMigrate or
// named by gorm.G[T]. The table is TableName's constant, else the struct
// name in snake_case, pluralized as GORM does, with a NamingStrategy's
// SingularTable and TablePrefix (or v1's SingularTable(true)) applied
// across the Go module that configures it.

var gormPaths = map[string]bool{"gorm.io/gorm": true, "github.com/jinzhu/gorm": true}

type gormState struct {
	modules  map[string]bool // module directories importing GORM
	models   map[*types.TypeName]bool
	explicit map[*types.TypeName]string // TableName's constant
	naming   map[string]gormNaming      // by module directory
}

type gormNaming struct {
	singular bool
	prefix   string
}

// moduleOf is the directory of the Go module rel is in ("" outside any).
func (e *emitter) moduleOf(rel string) string {
	for _, m := range e.s.modules {
		if m.dir == "." || rel == m.dir || strings.HasPrefix(rel, m.dir+"/") {
			return m.dir
		}
	}
	return ""
}

// gormPkg reports whether x is an identifier naming an import of path
// (one of paths).
func gormPkg(info *types.Info, x ast.Expr, paths map[string]bool) bool {
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	pn, ok := info.Uses[id].(*types.PkgName)
	return ok && paths[pn.Imported().Path()]
}

// corpusStruct is the corpus struct type t names (through pointers,
// slices and arrays).
func corpusStruct(t types.Type) *types.TypeName {
	for {
		switch u := t.(type) {
		case *types.Pointer:
			t = u.Elem()
			continue
		case *types.Slice:
			t = u.Elem()
			continue
		case *types.Array:
			t = u.Elem()
			continue
		}
		break
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return nil
	}
	if _, isStruct := n.Underlying().(*types.Struct); !isStruct {
		return nil
	}
	return n.Obj()
}

func (e *emitter) gormUnit(u *unit) {
	if e.gorm == nil {
		e.gorm = &gormState{modules: map[string]bool{}, models: map[*types.TypeName]bool{},
			explicit: map[*types.TypeName]string{}, naming: map[string]gormNaming{}}
	}
	g, info := e.gorm, u.info
	mod := e.moduleOf(u.paths[0])
	naming := g.naming[mod]
	defer func() { g.naming[mod] = naming }()
	usesGorm := false
	for _, f := range u.files {
		for _, imp := range f.Imports {
			if p, err := strconv.Unquote(imp.Path.Value); err == nil && (gormPaths[p] || p == "gorm.io/gorm/schema") {
				usesGorm = true
				g.modules[mod] = true
			}
		}
	}
	for _, f := range u.files {
		ast.Inspect(f, func(x ast.Node) bool {
			switch n := x.(type) {
			case *ast.TypeSpec:
				st, ok := n.Type.(*ast.StructType)
				if !ok {
					return true
				}
				obj, _ := info.Defs[n.Name].(*types.TypeName)
				if obj == nil {
					return true
				}
				for _, fld := range st.Fields.List {
					if sel, ok := fld.Type.(*ast.SelectorExpr); ok && len(fld.Names) == 0 && sel.Sel.Name == "Model" &&
						gormPkg(info, sel.X, gormPaths) {
						g.models[obj] = true
					}
					if fld.Tag != nil {
						if tag, err := strconv.Unquote(fld.Tag.Value); err == nil {
							if _, ok := reflect.StructTag(tag).Lookup("gorm"); ok {
								g.models[obj] = true
							}
						}
					}
				}
			case *ast.FuncDecl:
				e.gormTableName(info, n)
			case *ast.CallExpr:
				switch fn := n.Fun.(type) {
				case *ast.SelectorExpr:
					switch {
					case fn.Sel.Name == "AutoMigrate" && usesGorm:
						for _, a := range n.Args {
							if obj := corpusStruct(info.TypeOf(a)); obj != nil {
								g.models[obj] = true
							}
						}
					case fn.Sel.Name == "SingularTable" && usesGorm && len(n.Args) == 1:
						if id, ok := n.Args[0].(*ast.Ident); ok && id.Name == "true" {
							naming.singular = true
						}
					}
				case *ast.IndexExpr: // gorm.G[User](db)
					if sel, ok := fn.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "G" && gormPkg(info, sel.X, gormPaths) {
						if obj := corpusStruct(info.TypeOf(fn.Index)); obj != nil {
							g.models[obj] = true
						}
					}
				}
			case *ast.CompositeLit:
				sel, ok := n.Type.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "NamingStrategy" || !gormPkg(info, sel.X, map[string]bool{"gorm.io/gorm/schema": true}) {
					return true
				}
				for _, el := range n.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					switch k, _ := kv.Key.(*ast.Ident); {
					case k == nil:
					case k.Name == "SingularTable":
						if id, ok := kv.Value.(*ast.Ident); ok && id.Name == "true" {
							naming.singular = true
						}
					case k.Name == "TablePrefix":
						if s, ok := constString(info, kv.Value); ok {
							naming.prefix = s
						}
					}
				}
			}
			return true
		})
	}
}

// gormTableName records func (T) TableName() string { return "name" }.
func (e *emitter) gormTableName(info *types.Info, fd *ast.FuncDecl) {
	if fd.Name.Name != "TableName" || fd.Recv == nil || len(fd.Recv.List) != 1 || fd.Body == nil ||
		fd.Type.Params.NumFields() != 0 || fd.Type.Results.NumFields() != 1 || len(fd.Body.List) != 1 {
		return
	}
	ret, ok := fd.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return
	}
	tv, ok := info.Types[ret.Results[0]]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return
	}
	obj := corpusStruct(info.TypeOf(fd.Recv.List[0].Type))
	if obj == nil {
		return
	}
	if name := constant.StringVal(tv.Value); name != "" {
		e.gorm.explicit[obj] = name
	}
}

// gormRefs names the models' tables, records them as node attributes and
// returns the table refs.
func (e *emitter) gormRefs() ([]extract.Ref, map[string]map[string]any) {
	g := e.gorm
	if g == nil {
		return nil, nil
	}
	type model struct {
		key, table string
		explicit   bool
		line       int
	}
	var ms []model
	seen := map[*types.TypeName]bool{}
	add := func(obj *types.TypeName) {
		if seen[obj] {
			return
		}
		seen[obj] = true
		key, ok := e.keyOf(obj)
		if !ok {
			return
		}
		table, explicit := g.explicit[obj]
		if !explicit {
			naming := g.naming[e.moduleOf(e.s.fset.Position(obj.Pos()).Filename)]
			table = extract.SnakeCase(obj.Name())
			if !naming.singular {
				table = extract.Plural(table)
			}
			table = naming.prefix + table
		}
		ms = append(ms, model{key: key, table: table, explicit: explicit, line: e.line(obj.Pos())})
	}
	for obj := range g.models {
		add(obj)
	}
	for obj := range g.explicit {
		if !e.xormOwns(obj) {
			add(obj) // a TableName method makes a model
		}
	}
	slices.SortFunc(ms, func(a, b model) int { return strings.Compare(a.key, b.key) })
	var refs []extract.Ref
	attrs := map[string]map[string]any{}
	for _, m := range ms {
		attrs[m.key] = extract.ModelAttrs("gorm", "", m.table)
		refs = append(refs, extract.TableRef(m.key, "", m.table, m.line, m.explicit))
	}
	return refs, attrs
}
