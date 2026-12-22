package golang

import (
	"go/ast"
	"go/types"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// xorm models link to their tables (docs/decisions/orm-table-links.md).
// As with GORM, xorm is outside the corpus, so models are found through
// what the type checker does see, within a Go module that imports xorm:
//
//   - a value of a corpus struct passed to Sync, Sync2, CreateTables or
//     CreateTable, or to a RegisterModel helper (Gitea's and Forgejo's
//     models/db, which wraps xorm, so model files never import it);
//   - a struct with an xorm "pk" or "autoincr" field tag (a struct with
//     other xorm tags may be a query result or an embedded part);
//   - a type with a TableName method returning a constant.
//
// The table is TableName's constant, else the struct name through the
// module's mapper: SnakeMapper (xorm's default: "_" before every capital,
// so UserID is user_i_d), GonicMapper (initialisms kept: UserID is
// user_id), SameMapper, and prefix or suffix mappers around them, set with
// SetMapper or SetTableMapper.

var xormPaths = map[string]bool{
	"xorm.io/xorm": true, "github.com/go-xorm/xorm": true, "code.forgejo.org/xorm/xorm": true,
}

var xormNamesPaths = map[string]bool{
	"xorm.io/xorm/names": true, "github.com/go-xorm/core": true, "xorm.io/core": true,
	"code.forgejo.org/xorm/xorm/names": true,
}

// xormRegisters are the calls that take model values.
var xormRegisters = map[string]bool{"Sync": true, "Sync2": true, "CreateTables": true, "CreateTable": true, "RegisterModel": true}

type xormState struct {
	modules map[string]bool // module directories importing xorm
	models  map[*types.TypeName]bool
	mapper  map[string]xormMapper // by module directory
}

type xormMapper struct {
	kind           string // snake (default), gonic, same
	prefix, suffix string
}

func (m xormMapper) table(name string) string {
	switch m.kind {
	case "gonic":
		name = gonicCasedName(name)
	case "same":
	default:
		name = snakeCasedName(name)
	}
	return m.prefix + name + m.suffix
}

// snakeCasedName is xorm's SnakeMapper: "_" before every capital.
func snakeCasedName(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if 'A' <= c && c <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// gonicCasedName is xorm's GonicMapper: runs of capitals stay together
// (HTMLPage is html_page, OAuth2Grant o_auth2_grant).
func gonicCasedName(name string) string {
	upper := func(r rune) bool { return 'A' <= r && r <= 'Z' }
	out := make([]rune, 0, len(name)+3)
	for i, c := range []rune(name) {
		if upper(c) && i > 0 && !upper(out[len(out)-1]) {
			out = append(out, '_')
		}
		if !upper(c) && i > 1 {
			if l := len(out); upper(out[l-1]) && upper(out[l-2]) {
				out = append(out, out[l-1])
				out[l-1] = '_'
			}
		}
		out = append(out, c)
	}
	return strings.ToLower(string(out))
}

func (e *emitter) xormUnit(u *unit) {
	if e.xorm == nil {
		e.xorm = &xormState{modules: map[string]bool{}, models: map[*types.TypeName]bool{}, mapper: map[string]xormMapper{}}
	}
	x, info := e.xorm, u.info
	mod := e.moduleOf(u.paths[0])
	for _, f := range u.files {
		for _, imp := range f.Imports {
			if p, err := strconv.Unquote(imp.Path.Value); err == nil && (xormPaths[p] || xormNamesPaths[p]) {
				x.modules[mod] = true
			}
		}
	}
	for _, f := range u.files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.TypeSpec:
				st, ok := n.Type.(*ast.StructType)
				if !ok {
					return true
				}
				if obj, _ := info.Defs[n.Name].(*types.TypeName); obj != nil && xormKeyed(st) {
					x.models[obj] = true
				}
			case *ast.CallExpr:
				var name string
				switch fn := n.Fun.(type) {
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				case *ast.Ident:
					name = fn.Name
				}
				switch {
				case xormRegisters[name]:
					for _, a := range n.Args {
						if obj := xormModelArg(info, a); obj != nil {
							x.models[obj] = true
						}
					}
				case (name == "SetMapper" || name == "SetTableMapper") && len(n.Args) == 1:
					if m, ok := xormMapperOf(info, n.Args[0]); ok {
						x.mapper[mod] = m
					}
				}
			}
			return true
		})
	}
}

// xormKeyed reports whether a struct has a field tagged as xorm's primary
// key or autoincrement column.
func xormKeyed(st *ast.StructType) bool {
	for _, fld := range st.Fields.List {
		if fld.Tag == nil {
			continue
		}
		tag, err := strconv.Unquote(fld.Tag.Value)
		if err != nil {
			continue
		}
		v, ok := reflect.StructTag(tag).Lookup("xorm")
		if !ok {
			continue
		}
		for _, w := range strings.Fields(strings.ToLower(v)) {
			if w == "pk" || w == "autoincr" {
				return true
			}
		}
	}
	return false
}

// xormModelArg is the corpus struct a model argument names: new(T), &T{}
// or T{}, not any value of the type (Sync(bean) with a bean variable says
// nothing about which beans).
func xormModelArg(info *types.Info, a ast.Expr) *types.TypeName {
	switch v := a.(type) {
	case *ast.CallExpr:
		if id, ok := v.Fun.(*ast.Ident); !ok || id.Name != "new" || len(v.Args) != 1 {
			return nil
		}
	case *ast.UnaryExpr:
		if _, ok := v.X.(*ast.CompositeLit); !ok {
			return nil
		}
	case *ast.CompositeLit:
	default:
		return nil
	}
	return corpusStruct(info.TypeOf(a))
}

// xormMapperOf reads a mapper expression: names.GonicMapper{},
// names.LintGonicMapper, names.SnakeMapper{}, names.SameMapper{},
// names.NewPrefixMapper(m, "p"), names.NewSuffixMapper(m, "s") and
// names.NewCacheMapper(m).
func xormMapperOf(info *types.Info, x ast.Expr) (xormMapper, bool) {
	kind := func(name string) (string, bool) {
		switch name {
		case "GonicMapper", "LintGonicMapper":
			return "gonic", true
		case "SnakeMapper":
			return "snake", true
		case "SameMapper":
			return "same", true
		}
		return "", false
	}
	switch v := x.(type) {
	case *ast.CompositeLit:
		if sel, ok := v.Type.(*ast.SelectorExpr); ok && gormPkg(info, sel.X, xormNamesPaths) {
			k, ok := kind(sel.Sel.Name)
			return xormMapper{kind: k}, ok
		}
	case *ast.SelectorExpr:
		if gormPkg(info, v.X, xormNamesPaths) {
			k, ok := kind(v.Sel.Name)
			return xormMapper{kind: k}, ok
		}
	case *ast.CallExpr:
		sel, ok := v.Fun.(*ast.SelectorExpr)
		if !ok || !gormPkg(info, sel.X, xormNamesPaths) || len(v.Args) == 0 {
			return xormMapper{}, false
		}
		m, ok := xormMapperOf(info, v.Args[0])
		if !ok {
			return m, false
		}
		switch sel.Sel.Name {
		case "NewCacheMapper":
			return m, true
		case "NewPrefixMapper", "NewSuffixMapper":
			if len(v.Args) != 2 {
				return m, false
			}
			s, ok := constString(info, v.Args[1])
			if !ok {
				return m, false
			}
			if sel.Sel.Name == "NewPrefixMapper" {
				m.prefix = s + m.prefix
			} else {
				m.suffix += s
			}
			return m, true
		}
	}
	return xormMapper{}, false
}

// xormOwns reports whether obj's TableName method makes it an xorm model
// rather than a GORM one: its module imports xorm and not GORM.
func (e *emitter) xormOwns(obj *types.TypeName) bool {
	if e.xorm == nil {
		return false
	}
	mod := e.moduleOf(e.s.fset.Position(obj.Pos()).Filename)
	return e.xorm.modules[mod] && (e.gorm == nil || !e.gorm.modules[mod])
}

// xormRefs names the models' tables, adds their node attributes to attrs
// and returns the table refs.
func (e *emitter) xormRefs(attrs map[string]map[string]any) []extract.Ref {
	x := e.xorm
	if x == nil || len(x.modules) == 0 {
		return nil
	}
	type model struct {
		key, table string
		explicit   bool
		line       int
	}
	var ms []model
	seen := map[*types.TypeName]bool{}
	add := func(obj *types.TypeName) {
		mod := e.moduleOf(e.s.fset.Position(obj.Pos()).Filename)
		if seen[obj] || !x.modules[mod] {
			return
		}
		seen[obj] = true
		key, ok := e.keyOf(obj)
		if !ok {
			return
		}
		var table string
		explicit := false
		if e.gorm != nil {
			table, explicit = e.gorm.explicit[obj]
		}
		if !explicit {
			table = x.mapper[mod].table(obj.Name())
		}
		ms = append(ms, model{key: key, table: table, explicit: explicit, line: e.line(obj.Pos())})
	}
	for obj := range x.models {
		add(obj)
	}
	if e.gorm != nil {
		for obj := range e.gorm.explicit {
			if e.xormOwns(obj) {
				add(obj)
			}
		}
	}
	slices.SortFunc(ms, func(a, b model) int { return strings.Compare(a.key, b.key) })
	var refs []extract.Ref
	for _, m := range ms {
		attrs[m.key] = extract.ModelAttrs("xorm", "", m.table)
		refs = append(refs, extract.TableRef(m.key, "", m.table, m.line, m.explicit))
	}
	return refs
}
