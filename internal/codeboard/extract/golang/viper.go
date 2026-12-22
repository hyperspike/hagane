package golang

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Configuration keys read through spf13/viper (extract.ConfigKey).
//
//   - viper.GetDuration("vault.crl_refresh") and the other getters, IsSet,
//     Sub and UnmarshalKey read a key: the declaration references it,
//     extracted. Set and SetDefault configure it. The key is a string
//     constant; a corpus function passing its parameter straight to a
//     getter (func dur(key string) time.Duration) counts as one.
//   - The calls are on the viper package or on a *viper.Viper: a variable,
//     field or parameter declared with that type, one assigned viper.New(),
//     GetViper(), a Sub or a function returning one first. viper is outside the
//     corpus, so its types are empty to the type checker and the receiver
//     is found by syntax. v.Sub("vault").GetString("addr") reads
//     vault.addr.
//   - Environment variables: with AutomaticEnv anywhere in the corpus, a
//     read also references the variable viper would consult, inferred:
//     SetEnvPrefix's prefix, the key upper-cased and passed through
//     SetEnvKeyReplacer's string pairs (vault.crl_refresh is
//     VAULT_CRL_REFRESH with strings.NewReplacer(".", "_")). BindEnv names
//     the variables of one key and is extracted. Settings are taken
//     corpus-wide: one program per repository is the common case.

const viperPath = "github.com/spf13/viper"

// viperReads maps getter names to the edge kind they imply.
var viperReads = map[string]string{
	"Get": extract.EnvReads, "GetString": extract.EnvReads, "GetBool": extract.EnvReads, "GetInt": extract.EnvReads,
	"GetInt32": extract.EnvReads, "GetInt64": extract.EnvReads, "GetUint": extract.EnvReads, "GetUint8": extract.EnvReads,
	"GetUint16": extract.EnvReads, "GetUint32": extract.EnvReads, "GetUint64": extract.EnvReads, "GetFloat64": extract.EnvReads,
	"GetDuration": extract.EnvReads, "GetTime": extract.EnvReads, "GetIntSlice": extract.EnvReads,
	"GetStringSlice": extract.EnvReads, "GetStringMap": extract.EnvReads, "GetStringMapString": extract.EnvReads,
	"GetStringMapStringSlice": extract.EnvReads, "GetSizeInBytes": extract.EnvReads, "IsSet": extract.EnvReads,
	"InConfig": extract.EnvReads, "Sub": extract.EnvReads, "UnmarshalKey": extract.EnvReads,
	"Set": extract.EnvSets, "SetDefault": extract.EnvSets,
}

type viperRead struct {
	src, key string
	line     int
}

type viperState struct {
	scanned bool
	// vars maps the position of an identifier declaring a *viper.Viper
	// (variable, field, parameter) to the key prefix it reads under ("" or
	// "vault." for a Sub); funcs holds functions returning one.
	vars  map[token.Pos]string
	funcs map[token.Pos]bool
	// defs maps a variable defined by a call (x := r.Sub("k"), v, err :=
	// initViper()) to the call, for viperRecv to resolve with type
	// information.
	defs map[token.Pos]ast.Expr
	// wrappers caches viperWrapper by function position (nil: not one).
	wrappers map[token.Pos]*viperWrap
	reads    []viperRead
	// Environment settings, corpus-wide.
	automatic bool
	prefixes  []string
	replacer  []string // old, new pairs
	bound     map[string][]string
}

type viperWrap struct {
	arg    int
	kind   string
	prefix string
}

// viperRefs links n's viper reads and writes to their keys.
func (e *emitter) viperRefs(info *types.Info, n ast.Node, src string) {
	ast.Inspect(n, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
		if ok {
			if prefix, isViper := e.viperRecv(info, sel.X); isViper {
				e.viperCall(info, c, sel.Sel.Name, prefix, src)
				return true
			}
		}
		if id := calleeIdent(c.Fun); id != nil {
			if w := e.viperWrapper(info.Uses[id]); w != nil && w.arg < len(c.Args) {
				if key, ok := constString(info, c.Args[w.arg]); ok {
					e.viperKey(src, w.prefix+key, w.kind, e.line(c.Pos()), true)
				}
			}
		}
		return true
	})
}

func (e *emitter) viperCall(info *types.Info, c *ast.CallExpr, name, prefix, src string) {
	v := e.viper()
	line := e.line(c.Pos())
	switch name {
	case "AutomaticEnv":
		v.automatic = true
		return
	case "SetEnvPrefix":
		if len(c.Args) == 1 {
			if p, ok := constString(info, c.Args[0]); ok && !slices.Contains(v.prefixes, p) {
				v.prefixes = append(v.prefixes, p)
			}
		}
		return
	case "SetEnvKeyReplacer":
		if len(c.Args) == 1 && v.replacer == nil {
			v.replacer = replacerPairs(info, c.Args[0])
		}
		return
	case "BindEnv":
		if len(c.Args) == 0 {
			return
		}
		key, ok := constString(info, c.Args[0])
		if !ok || !extract.ConfigName(prefix+key) {
			return
		}
		key = strings.ToLower(prefix + key)
		e.viperKey(src, key, extract.EnvReads, line, true)
		for _, a := range c.Args[1:] {
			if env, ok := constString(info, a); ok && extract.EnvName(env) {
				v.bound[key] = append(v.bound[key], env)
				e.extracted(src, extract.EnvKey(env), extract.EnvReads, line)
			}
		}
		if len(c.Args) == 1 {
			v.bound[key] = append(v.bound[key], "") // the automatic name, but always
		}
		return
	}
	kind, ok := viperReads[name]
	if !ok || len(c.Args) == 0 {
		return
	}
	if key, ok := constString(info, c.Args[0]); ok {
		// Sub and UnmarshalKey are answered without the environment.
		e.viperKey(src, prefix+key, kind, line, name != "Sub" && name != "UnmarshalKey")
	}
}

// viperKey links src to key; env adds the read to those linked to
// environment variables.
func (e *emitter) viperKey(src, key, kind string, line int, env bool) {
	if !extract.ConfigName(key) {
		return
	}
	key = strings.ToLower(key)
	e.extracted(src, extract.ConfigKey(key), kind, line)
	if kind == extract.EnvReads && env {
		v := e.viper()
		v.reads = append(v.reads, viperRead{src, key, line})
	}
}

// replacerPairs reads strings.NewReplacer("." , "_", ...) with constant
// arguments.
func replacerPairs(info *types.Info, x ast.Expr) []string {
	c, ok := ast.Unparen(x).(*ast.CallExpr)
	if !ok {
		return nil
	}
	sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "NewReplacer" || len(c.Args)%2 != 0 {
		return nil
	}
	if id, ok := sel.X.(*ast.Ident); !ok || pkgPath(info, id) != "strings" {
		return nil
	}
	var out []string
	for _, a := range c.Args {
		s, ok := constString(info, a)
		if !ok {
			return nil
		}
		out = append(out, s)
	}
	return out
}

func pkgPath(info *types.Info, id *ast.Ident) string {
	if pn, ok := info.Uses[id].(*types.PkgName); ok {
		return pn.Imported().Path()
	}
	return ""
}

func (e *emitter) viper() *viperState {
	if e.vip == nil {
		e.vip = &viperState{vars: map[token.Pos]string{}, funcs: map[token.Pos]bool{}, defs: map[token.Pos]ast.Expr{},
			wrappers: map[token.Pos]*viperWrap{},
			bound:    map[string][]string{}}
	}
	return e.vip
}

// viperRecv reports whether x is the viper package or a *viper.Viper, and
// the key prefix of a Sub.
func (e *emitter) viperRecv(info *types.Info, x ast.Expr) (string, bool) {
	v := e.viper()
	if !v.scanned {
		e.scanViper()
	}
	switch t := ast.Unparen(x).(type) {
	case *ast.Ident:
		if pkgPath(info, t) == viperPath {
			return "", true
		}
		if obj := info.Uses[t]; obj != nil {
			if p, ok := v.vars[obj.Pos()]; ok {
				return p, ok
			}
			if def, ok := v.defs[obj.Pos()]; ok {
				delete(v.defs, obj.Pos()) // no cycles
				p, isViper := e.viperRecv(info, def)
				v.defs[obj.Pos()] = def
				return p, isViper
			}
		}
	case *ast.SelectorExpr:
		if obj := info.Uses[t.Sel]; obj != nil {
			if _, isFunc := obj.(*types.Func); !isFunc {
				p, ok := v.vars[obj.Pos()]
				return p, ok
			}
		}
	case *ast.StarExpr:
		return e.viperRecv(info, t.X)
	case *ast.CallExpr:
		if sel, ok := ast.Unparen(t.Fun).(*ast.SelectorExpr); ok {
			if p, isViper := e.viperRecv(info, sel.X); isViper {
				switch sel.Sel.Name {
				case "Sub":
					if len(t.Args) == 1 {
						if k, ok := constString(info, t.Args[0]); ok {
							return p + strings.ToLower(k) + ".", true
						}
					}
				case "New", "GetViper":
					return "", true
				}
				return "", false
			}
		}
		if id := calleeIdent(t.Fun); id != nil {
			if obj := info.Uses[id]; obj != nil && v.funcs[obj.Pos()] {
				return "", true
			}
		}
	}
	return "", false
}

// scanViper finds, by syntax, every identifier in the corpus declaring a
// *viper.Viper and every function returning one.
func (e *emitter) scanViper() {
	v := e.viper()
	v.scanned = true
	paths := make([]string, 0, len(e.s.parsed))
	for p := range e.s.parsed {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		f := e.s.parsed[p]
		name := viperImportName(f)
		if name == "" {
			continue
		}
		isType := func(x ast.Expr) bool {
			if s, ok := x.(*ast.StarExpr); ok {
				x = s.X
			}
			sel, ok := x.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Viper" {
				return false
			}
			id, ok := sel.X.(*ast.Ident)
			return ok && id.Name == name
		}
		// A constructor: viper.New(), viper.GetViper(), viper.Sub("k").
		ctor := func(x ast.Expr) (string, bool) {
			c, ok := ast.Unparen(x).(*ast.CallExpr)
			if !ok {
				return "", false
			}
			sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
			if !ok {
				return "", false
			}
			if id, ok := sel.X.(*ast.Ident); !ok || id.Name != name {
				return "", false
			}
			switch sel.Sel.Name {
			case "New", "GetViper":
				return "", true
			case "Sub":
				if len(c.Args) == 1 {
					if lit, ok := c.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if k, err := strconv.Unquote(lit.Value); err == nil {
							return strings.ToLower(k) + ".", true
						}
					}
				}
			}
			return "", false
		}
		ast.Inspect(f, func(x ast.Node) bool {
			switch t := x.(type) {
			case *ast.Field:
				if isType(t.Type) {
					for _, n := range t.Names {
						v.vars[n.Pos()] = ""
					}
				}
			case *ast.ValueSpec:
				for i, n := range t.Names {
					if t.Type != nil && isType(t.Type) {
						v.vars[n.Pos()] = ""
					} else if i < len(t.Values) {
						if p, ok := ctor(t.Values[i]); ok {
							v.vars[n.Pos()] = p
						}
					}
				}
			case *ast.AssignStmt:
				switch {
				case t.Tok != token.DEFINE:
				case len(t.Lhs) == len(t.Rhs):
					for i, l := range t.Lhs {
						if id, ok := l.(*ast.Ident); ok {
							if p, ok := ctor(t.Rhs[i]); ok {
								v.vars[id.Pos()] = p
							} else if isCall(t.Rhs[i]) {
								v.defs[id.Pos()] = t.Rhs[i]
							}
						}
					}
				case len(t.Rhs) == 1 && isCall(t.Rhs[0]):
					// v, err := initViper(cmd)
					if id, ok := t.Lhs[0].(*ast.Ident); ok {
						v.defs[id.Pos()] = t.Rhs[0]
					}
				}
			case *ast.FuncDecl:
				if r := t.Type.Results; r != nil && len(r.List) > 0 && len(r.List[0].Names) <= 1 && isType(r.List[0].Type) {
					v.funcs[t.Name.Pos()] = true
				}
			}
			return true
		})
	}
}

func isCall(x ast.Expr) bool { _, ok := ast.Unparen(x).(*ast.CallExpr); return ok }

// viperImportName is the name f imports viper under, or "".
func viperImportName(f *ast.File) string {
	for _, im := range f.Imports {
		if p, err := strconv.Unquote(im.Path.Value); err == nil && p == viperPath {
			if im.Name != nil {
				return im.Name.Name
			}
			return "viper"
		}
	}
	return ""
}

// viperWrapper reports whether obj is a corpus function passing its
// parameter number arg, unchanged, as the key to a viper getter or setter
// on the viper package. Syntactic, as for envWrapper.
func (e *emitter) viperWrapper(obj types.Object) *viperWrap {
	f, isFunc := obj.(*types.Func)
	if !isFunc || f.Pkg() == nil {
		return nil
	}
	v := e.viper()
	pos := f.Origin().Pos()
	if w, seen := v.wrappers[pos]; seen {
		return w
	}
	v.wrappers[pos] = nil
	fd := e.declAt(pos)
	if fd == nil || fd.Name.Pos() != pos || fd.Body == nil {
		return nil
	}
	name := viperImportName(e.fileAt(pos))
	if name == "" {
		return nil
	}
	params := map[string]int{}
	i := 0
	for _, fl := range fd.Type.Params.List {
		if len(fl.Names) == 0 {
			i++
		}
		for _, n := range fl.Names {
			params[n.Name] = i
			i++
		}
	}
	var found *viperWrap
	ast.Inspect(fd.Body, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok || found != nil || len(c.Args) == 0 {
			return found == nil
		}
		sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
		if !ok {
			return true
		}
		kind, isGetter := viperReads[sel.Sel.Name]
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != name || !isGetter {
			return true
		}
		if id, ok := ast.Unparen(c.Args[0]).(*ast.Ident); ok {
			if a, isParam := params[id.Name]; isParam {
				found = &viperWrap{arg: a, kind: kind}
			}
		}
		return true
	})
	v.wrappers[pos] = found
	return found
}

// emitViperEnv links each viper read to the environment variables viper
// consults for it.
func (e *emitter) emitViperEnv() {
	v := e.vip
	if v == nil || len(v.reads) == 0 {
		return
	}
	var r *strings.Replacer
	if len(v.replacer) > 0 {
		r = strings.NewReplacer(v.replacer...)
	}
	envOf := func(key string) []string {
		var out []string
		auto := v.automatic
		for _, b := range v.bound[key] {
			if b == "" {
				auto = true
				continue
			}
			out = append(out, b)
		}
		if !auto {
			return out
		}
		if len(v.prefixes) == 0 {
			out = append(out, strings.ToUpper(key))
		}
		for _, p := range v.prefixes {
			out = append(out, strings.ToUpper(p+"_"+key))
		}
		return out
	}
	for _, rd := range v.reads {
		for _, name := range envOf(rd.key) {
			if r != nil {
				name = r.Replace(name)
			}
			if extract.EnvName(name) {
				id := edgeID{rd.src, extract.EnvKey(name), extract.EnvReads}
				if _, linked := e.edges[id]; !linked {
					e.edge(rd.src, id.dst, id.kind, rd.line, codegraph.ProvenanceInferred, envInferred)
				}
			}
		}
	}
}
