package golang

import (
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// MCP tools (extract.ToolKind), registered with either Go SDK:
//
//   - modelcontextprotocol/go-sdk: a Tool literal (&mcp.Tool{Name: "x",
//     Description: "..."}) with a constant Name. A function whose Tool
//     literal takes its Name from one of its parameters (a helper such as
//     add := func(name, desc string) *mcp.Tool) is a factory: each call to
//     it with a constant in that place is a tool.
//   - mark3labs/mcp-go: mcp.NewTool("x", mcp.WithDescription("...")).
//
// In an AddTool call (mcp.AddTool(server, tool, handler), or the
// server.AddTool(tool, handler) method), the tool references its handler:
// a named function or method, else the declaration holding the function
// literal. A literal never registered is still a tool (servers register
// lists in loops), unless a registered tool has its name: then it is a
// copy, such as a proxy overriding a forwarded tool's schema. The SDKs are outside the corpus, so tools are found by syntax
// and the import name, as cobra commands are; names and descriptions are
// constants, so concatenations and named constants count.

const (
	mcpSDKPath = "github.com/modelcontextprotocol/go-sdk/mcp"
	mcpGoPath  = "github.com/mark3labs/mcp-go/mcp"
)

type mcpTool struct {
	rel, dir   string
	name, desc string
	start, end int
	handlers   []string
	registered bool // in an AddTool call
}

type mcpFactory struct{ name, desc int } // parameter indexes; desc -1 when none

type mcpState struct {
	scanned bool
	// factories by the position of the function's name (a declaration) or
	// of the variable a function literal is assigned to.
	factories map[token.Pos]mcpFactory
	tools     map[string]*mcpTool // by key
}

func (e *emitter) mcpTools() *mcpState {
	if e.mcp == nil {
		e.mcp = &mcpState{factories: map[token.Pos]mcpFactory{}, tools: map[string]*mcpTool{}}
	}
	if !e.mcp.scanned {
		e.mcp.scanned = true
		e.scanMCPFactories()
	}
	return e.mcp
}

// mcpToolLit returns the Tool literal x is, by the name f imports the
// go-sdk under.
func mcpToolLit(x ast.Expr, name string) *ast.CompositeLit {
	if u, ok := ast.Unparen(x).(*ast.UnaryExpr); ok && u.Op == token.AND {
		x = u.X
	}
	cl, ok := ast.Unparen(x).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	sel, ok := cl.Type.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Tool" {
		return nil
	}
	if id, ok := sel.X.(*ast.Ident); !ok || id.Name != name {
		return nil
	}
	return cl
}

// field is the value of the key k in a keyed literal.
func field(cl *ast.CompositeLit, k string) ast.Expr {
	for _, el := range cl.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == k {
				return kv.Value
			}
		}
	}
	return nil
}

// scanMCPFactories finds, by syntax, the functions that build a Tool whose
// Name is one of their parameters.
func (e *emitter) scanMCPFactories() {
	st := e.mcp
	rels := make([]string, 0, len(e.s.parsed))
	for rel := range e.s.parsed {
		rels = append(rels, rel)
	}
	slices.Sort(rels)
	for _, rel := range rels {
		f := e.s.parsed[rel]
		name := importAs(f, mcpSDKPath, "mcp")
		if name == "" {
			continue
		}
		factory := func(ft *ast.FuncType, body *ast.BlockStmt) (mcpFactory, bool) {
			var params []string
			for _, p := range ft.Params.List {
				for _, n := range p.Names {
					params = append(params, n.Name)
				}
			}
			out, found := mcpFactory{name: -1, desc: -1}, false
			ast.Inspect(body, func(x ast.Node) bool {
				if found {
					return false
				}
				if _, ok := x.(*ast.FuncLit); ok {
					return false // its literals are its own
				}
				cl := mcpToolLit(asExpr(x), name)
				if cl == nil {
					return true
				}
				if id, ok := field(cl, "Name").(*ast.Ident); ok {
					if i := slices.Index(params, id.Name); i >= 0 {
						out.name, found = i, true
						if d, ok := field(cl, "Description").(*ast.Ident); ok {
							out.desc = slices.Index(params, d.Name)
						}
					}
				}
				return true
			})
			return out, found
		}
		ast.Inspect(f, func(x ast.Node) bool {
			switch t := x.(type) {
			case *ast.FuncDecl:
				if t.Body != nil {
					if fa, ok := factory(t.Type, t.Body); ok {
						st.factories[t.Name.Pos()] = fa
					}
				}
			case *ast.AssignStmt:
				if t.Tok == token.DEFINE && len(t.Lhs) == len(t.Rhs) {
					for i, r := range t.Rhs {
						if fl, ok := r.(*ast.FuncLit); ok {
							if id, ok := t.Lhs[i].(*ast.Ident); ok {
								if fa, ok := factory(fl.Type, fl.Body); ok {
									st.factories[id.Pos()] = fa
								}
							}
						}
					}
				}
			}
			return true
		})
	}
}

// mcpRefs records the tools declaration n (key src) registers, and their
// handlers.
func (e *emitter) mcpRefs(info *types.Info, n ast.Node, src string) {
	rel := e.keyFile[src]
	if rel == "" || strings.HasSuffix(rel, "_test.go") {
		return
	}
	f := e.s.parsed[rel]
	if f == nil {
		return
	}
	sdk, mgo := importAs(f, mcpSDKPath, "mcp"), importAs(f, mcpGoPath, "mcp")
	if sdk == "" && mgo == "" {
		return
	}
	st := e.mcpTools()
	// elided are the element literals of a []mcp.Tool or []*mcp.Tool
	// literal, which leave their type out: []*mcp.Tool{{Name: "x"}}.
	elided := map[*ast.CompositeLit]bool{}
	litOf := func(x ast.Expr) *ast.CompositeLit {
		if sdk == "" {
			return nil
		}
		if cl := mcpToolLit(x, sdk); cl != nil {
			return cl
		}
		if u, ok := ast.Unparen(x).(*ast.UnaryExpr); ok && u.Op == token.AND {
			x = u.X
		}
		if cl, ok := ast.Unparen(x).(*ast.CompositeLit); ok && elided[cl] {
			return cl
		}
		return nil
	}
	// toolOf is the tool expression x builds, recording it.
	toolOf := func(x ast.Expr) *mcpTool {
		var name, desc string
		var at ast.Node
		switch {
		case litOf(x) != nil:
			cl := litOf(x)
			var ok bool
			if name, ok = constString(info, field(cl, "Name")); !ok {
				return nil
			}
			desc, _ = constString(info, field(cl, "Description"))
			at = cl
		default:
			call, ok := ast.Unparen(x).(*ast.CallExpr)
			if !ok {
				return nil
			}
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && mgo != "" && sel.Sel.Name == "NewTool" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == mgo && len(call.Args) > 0 {
					if name, ok = constString(info, call.Args[0]); !ok {
						return nil
					}
					for _, a := range call.Args[1:] {
						if opt, ok := ast.Unparen(a).(*ast.CallExpr); ok && len(opt.Args) == 1 {
							if s, ok := ast.Unparen(opt.Fun).(*ast.SelectorExpr); ok && s.Sel.Name == "WithDescription" {
								desc, _ = constString(info, opt.Args[0])
							}
						}
					}
					at = call
					break
				}
			}
			if at == nil {
				id := calleeIdent(call.Fun)
				if id == nil {
					return nil
				}
				obj := info.Uses[id]
				if obj == nil {
					return nil
				}
				pos := obj.Pos()
				if fn, ok := obj.(*types.Func); ok {
					pos = fn.Origin().Pos()
				}
				fa, ok := st.factories[pos]
				if !ok || fa.name >= len(call.Args) {
					return nil
				}
				if name, ok = constString(info, call.Args[fa.name]); !ok {
					return nil
				}
				if fa.desc >= 0 && fa.desc < len(call.Args) {
					desc, _ = constString(info, call.Args[fa.desc])
				}
				at = call
			}
		}
		if !toolName(name) {
			return nil
		}
		key := dirID(path.Dir(rel)) + "::tool:" + name
		t, ok := st.tools[key]
		if !ok {
			t = &mcpTool{rel: rel, dir: dirID(path.Dir(rel)), name: name, start: e.line(at.Pos()), end: e.line(at.End())}
			st.tools[key] = t
		}
		if t.desc == "" {
			t.desc = desc
		}
		return t
	}
	ast.Inspect(n, func(x ast.Node) bool {
		call, ok := x.(*ast.CallExpr)
		if !ok {
			if cl, ok := x.(*ast.CompositeLit); ok && sdk != "" {
				if at, ok := cl.Type.(*ast.ArrayType); ok {
					elt := at.Elt
					if st, ok := elt.(*ast.StarExpr); ok {
						elt = st.X
					}
					if mcpToolLit(&ast.CompositeLit{Type: elt}, sdk) != nil {
						for _, el := range cl.Elts {
							if u, ok := el.(*ast.UnaryExpr); ok && u.Op == token.AND {
								el = u.X
							}
							if ec, ok := el.(*ast.CompositeLit); ok && ec.Type == nil {
								elided[ec] = true
							}
						}
					}
				}
			}
			// A literal registered elsewhere, or forwarded, is a tool too.
			if ex := asExpr(x); ex != nil && litOf(ex) != nil {
				toolOf(ex)
			}
			return true
		}
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "AddTool" && len(call.Args) >= 2 {
			// mcp.AddTool(server, tool, handler) or server.AddTool(tool, handler).
			ti := len(call.Args) - 2
			if t := toolOf(call.Args[ti]); t != nil {
				h := src
				if id := calleeIdent(call.Args[ti+1]); id != nil {
					if key, ok := e.keyOf(info.Uses[id]); ok {
						h = key
					}
				}
				if h != "" && !slices.Contains(t.handlers, h) {
					t.handlers = append(t.handlers, h)
				}
				t.registered = true
			}
			return true
		}
		toolOf(call)
		return true
	})
}

// toolName is a tool name the specification allows: 1 to 128 letters,
// digits, underscores, hyphens and dots.
func toolName(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		ok := c == '_' || c == '-' || c == '.' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
		if !ok {
			return false
		}
	}
	return true
}

// emitMCPTools adds the tool nodes, once every registration is known.
func (e *emitter) emitMCPTools() {
	st := e.mcp
	if st == nil || len(st.tools) == 0 {
		return
	}
	keys := make([]string, 0, len(st.tools))
	for k := range st.tools {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	registered := map[string]bool{}
	for _, t := range st.tools {
		if t.registered {
			registered[t.name] = true
		}
	}
	for _, key := range keys {
		t := st.tools[key]
		if !t.registered && registered[t.name] {
			// A copy of a tool registered elsewhere: a proxy's override of
			// the schema of a tool it forwards, not a tool of its own.
			continue
		}
		if !e.node(t.rel, codegraph.Node{Key: key, Kind: extract.ToolKind, Name: t.name, QualifiedName: t.name,
			StartLine: t.start, EndLine: t.end, Summary: firstSentence(t.desc),
			Attrs: map[string]any{"protocol": "mcp"}}) {
			continue
		}
		e.extracted(t.rel, key, "contains", t.start)
		slices.Sort(t.handlers)
		for _, h := range t.handlers {
			e.extracted(key, h, "references", t.start)
		}
	}
}

// firstSentence is a description's first sentence, or all of a short one.
func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ". "); i > 0 && i < 400 {
		return s[:i+1]
	}
	return clip(s, maxSignature)
}
