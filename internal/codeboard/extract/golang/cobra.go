package golang

import (
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Command-line commands built with spf13/cobra (extract.CommandKind).
//
//   - Each &cobra.Command{Use: "rotate [flags]"} literal with a constant
//     Use is a command node, keyed dir::command:<path>, where the path is
//     the Use words of the command and its parents, root first:
//     "voucher admin rotate". Parents come from AddCommand calls.
//   - The command references its handlers (Run, RunE and the Pre and
//     Post hooks): a named function, or the declaration holding a
//     function literal. A parent contains its subcommands.
//   - cobra is outside the corpus, so commands are followed by syntax and
//     declaring positions: a variable or field holding the literal, a
//     function returning it (directly or through a local), and
//     AddCommand's receiver and arguments resolved through those.
//
// Shell command lines elsewhere (Kubernetes container command and args,
// Compose, Dockerfiles, Make, scripts, documents) resolve to these nodes
// through extract.Ref.Command.

const cobraPath = "github.com/spf13/cobra"

var cobraHandlers = map[string]bool{"Run": true, "RunE": true, "PreRun": true, "PreRunE": true, "PostRun": true,
	"PostRunE": true, "PersistentPreRun": true, "PersistentPreRunE": true, "PersistentPostRun": true,
	"PersistentPostRunE": true}

type cobraLit struct {
	rel, dir   string
	use, short string
	start, end int
	handlers   []string // node keys
}

type cobraState struct {
	scanned bool
	lits    map[token.Pos]*cobraLit // by the composite literal's position
	// bind maps the position of an identifier declared or assigned a
	// literal to the literal; ret a function name's position to the
	// literal it returns.
	bind   map[token.Pos]token.Pos
	ret    map[token.Pos]token.Pos
	parent map[token.Pos]token.Pos
}

func (e *emitter) cobra() *cobraState {
	if e.cob == nil {
		e.cob = &cobraState{lits: map[token.Pos]*cobraLit{}, bind: map[token.Pos]token.Pos{}, ret: map[token.Pos]token.Pos{},
			parent: map[token.Pos]token.Pos{}}
	}
	if !e.cob.scanned {
		e.cob.scanned = true
		e.scanCobra()
	}
	return e.cob
}

// cobraLiteral returns the &cobra.Command{} or cobra.Command{} literal x
// is, by the name f imports cobra under.
func cobraLiteral(x ast.Expr, name string) *ast.CompositeLit {
	if u, ok := ast.Unparen(x).(*ast.UnaryExpr); ok && u.Op == token.AND {
		x = u.X
	}
	cl, ok := ast.Unparen(x).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	sel, ok := cl.Type.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Command" {
		return nil
	}
	if id, ok := sel.X.(*ast.Ident); !ok || id.Name != name {
		return nil
	}
	return cl
}

// scanCobra finds, by syntax, every command literal in the corpus and what
// holds it.
func (e *emitter) scanCobra() {
	st := e.cob
	rels := make([]string, 0, len(e.s.parsed))
	for rel := range e.s.parsed {
		rels = append(rels, rel)
	}
	slices.Sort(rels)
	for _, rel := range rels {
		f := e.s.parsed[rel]
		name := importAs(f, cobraPath, "cobra")
		if name == "" || strings.HasSuffix(rel, "_test.go") {
			continue
		}
		ast.Inspect(f, func(x ast.Node) bool {
			if cl := cobraLiteral(asExpr(x), name); cl != nil {
				l := &cobraLit{rel: rel, dir: dirID(path.Dir(rel)), start: e.line(cl.Pos()), end: e.line(cl.End())}
				for _, el := range cl.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					k, _ := kv.Key.(*ast.Ident)
					lit, _ := kv.Value.(*ast.BasicLit)
					if k == nil || lit == nil || lit.Kind != token.STRING {
						continue
					}
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						continue
					}
					switch k.Name {
					case "Use":
						l.use = s
					case "Short":
						l.short = s
					}
				}
				if commandWord(l.use) != "" {
					st.lits[cl.Pos()] = l
				}
			}
			return true
		})
		// Bindings and returns, by position.
		lit := func(x ast.Expr) (token.Pos, bool) {
			cl := cobraLiteral(x, name)
			if cl == nil {
				return 0, false
			}
			_, ok := st.lits[cl.Pos()]
			return cl.Pos(), ok
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, sp := range d.Specs {
					if vs, ok := sp.(*ast.ValueSpec); ok {
						for i, n := range vs.Names {
							if i < len(vs.Values) {
								if p, ok := lit(vs.Values[i]); ok {
									st.bind[n.Pos()] = p
								}
							}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				locals := map[string]token.Pos{}
				ast.Inspect(d.Body, func(x ast.Node) bool {
					switch t := x.(type) {
					case *ast.FuncLit:
						return false // its returns are not d's
					case *ast.AssignStmt:
						if len(t.Lhs) == len(t.Rhs) {
							for i, l := range t.Lhs {
								if p, ok := lit(t.Rhs[i]); ok {
									if id, ok := l.(*ast.Ident); ok {
										locals[id.Name] = p
										if t.Tok == token.DEFINE {
											st.bind[id.Pos()] = p
										}
									}
								}
							}
						}
					case *ast.ReturnStmt:
						if len(t.Results) > 0 {
							if p, ok := lit(t.Results[0]); ok {
								st.ret[d.Name.Pos()] = p
							} else if id, ok := t.Results[0].(*ast.Ident); ok {
								if p, ok := locals[id.Name]; ok {
									st.ret[d.Name.Pos()] = p
								}
							}
						}
					}
					return true
				})
			}
		}
	}
}

func asExpr(n ast.Node) ast.Expr {
	x, _ := n.(ast.Expr)
	return x
}

// importAs is the name f imports pkg under, def when unnamed, or "".
func importAs(f *ast.File, pkg, def string) string {
	for _, im := range f.Imports {
		if p, err := strconv.Unquote(im.Path.Value); err == nil && p == pkg {
			if im.Name != nil {
				return im.Name.Name
			}
			return def
		}
	}
	return ""
}

// commandWord is a Use string's command name: its first word.
func commandWord(use string) string {
	f := strings.Fields(use)
	if len(f) == 0 || !extract.CommandName(f[0]) {
		return ""
	}
	return f[0]
}

// cobraRefs records n's command handlers and AddCommand calls.
func (e *emitter) cobraRefs(info *types.Info, n ast.Node, src string) {
	if len(e.s.parsed) == 0 {
		return
	}
	st := e.cobra()
	if len(st.lits) == 0 {
		return
	}
	ast.Inspect(n, func(x ast.Node) bool {
		switch t := x.(type) {
		case *ast.CompositeLit:
			l, ok := st.lits[t.Pos()]
			if !ok {
				return true
			}
			for _, el := range t.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if k, _ := kv.Key.(*ast.Ident); k == nil || !cobraHandlers[k.Name] {
					continue
				}
				h := src
				if id := calleeIdent(kv.Value); id != nil {
					if key, ok := e.keyOf(info.Uses[id]); ok {
						h = key
					}
				}
				if h != "" && !slices.Contains(l.handlers, h) {
					l.handlers = append(l.handlers, h)
				}
			}
		case *ast.CallExpr:
			sel, ok := ast.Unparen(t.Fun).(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "AddCommand" {
				return true
			}
			p, ok := e.cobraOf(info, sel.X)
			if !ok {
				return true
			}
			for _, a := range t.Args {
				if c, ok := e.cobraOf(info, a); ok && c != p {
					st.parent[c] = p
				}
			}
		}
		return true
	})
}

// cobraOf resolves x to the command literal it holds.
func (e *emitter) cobraOf(info *types.Info, x ast.Expr) (token.Pos, bool) {
	st := e.cob
	if u, ok := ast.Unparen(x).(*ast.UnaryExpr); ok && u.Op == token.AND {
		x = u.X
	}
	switch t := ast.Unparen(x).(type) {
	case *ast.CompositeLit:
		_, ok := st.lits[t.Pos()]
		return t.Pos(), ok
	case *ast.Ident:
		if obj := info.Uses[t]; obj != nil {
			p, ok := st.bind[obj.Pos()]
			return p, ok
		}
	case *ast.SelectorExpr:
		if obj := info.Uses[t.Sel]; obj != nil {
			p, ok := st.bind[obj.Pos()]
			return p, ok
		}
	case *ast.CallExpr:
		if id := calleeIdent(t.Fun); id != nil {
			if f, ok := info.Uses[id].(*types.Func); ok {
				p, ok := st.ret[f.Origin().Pos()]
				return p, ok
			}
		}
	}
	return 0, false
}

// emitCobra adds the command nodes, once every AddCommand is known.
func (e *emitter) emitCobra() {
	st := e.cob
	if st == nil || len(st.lits) == 0 {
		return
	}
	pathOf := func(p token.Pos) []string {
		var words []string
		seen := map[token.Pos]bool{}
		for ok := true; ok && !seen[p]; p, ok = st.parent[p] {
			seen[p] = true
			words = append(words, commandWord(st.lits[p].use))
		}
		slices.Reverse(words)
		return words
	}
	keys := map[token.Pos]string{}
	poss := make([]token.Pos, 0, len(st.lits))
	for p := range st.lits {
		poss = append(poss, p)
	}
	slices.Sort(poss)
	for _, p := range poss {
		l := st.lits[p]
		words := pathOf(p)
		full := strings.Join(words, " ")
		key := l.dir + "::command:" + full
		if !e.node(l.rel, codegraph.Node{Key: key, Kind: extract.CommandKind, Name: words[len(words)-1], QualifiedName: full,
			StartLine: l.start, EndLine: l.end, Signature: clip(l.use, maxSignature), Summary: l.short}) {
			continue
		}
		keys[p] = key
		e.extracted(l.rel, key, "contains", l.start)
		for _, h := range l.handlers {
			e.extracted(key, h, "references", l.start)
		}
	}
	for c, p := range st.parent {
		if ck, ok := keys[c]; ok {
			if pk, ok := keys[p]; ok {
				e.extracted(pk, ck, "contains", st.lits[c].start)
			}
		}
	}
}

// commandLines records the program commands n runs, as extract.Ref.Command:
// a container spec's Command and Args string slices (a Kubernetes Job an
// operator builds), and exec.Command or exec.CommandContext with constant
// arguments.
func (e *emitter) commandLines(info *types.Info, n ast.Node, src string) {
	strs := func(x ast.Expr) ([]string, bool) {
		cl, ok := ast.Unparen(x).(*ast.CompositeLit)
		if !ok {
			return nil, false
		}
		if at, ok := cl.Type.(*ast.ArrayType); !ok || at.Len != nil {
			return nil, false
		}
		var out []string
		for _, el := range cl.Elts {
			s, ok := constString(info, el)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, len(out) > 0
	}
	ast.Inspect(n, func(x ast.Node) bool {
		switch t := x.(type) {
		case *ast.CompositeLit:
			var cmd, args []string
			found := false
			for _, el := range t.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				k, _ := kv.Key.(*ast.Ident)
				if k == nil || (k.Name != "Command" && k.Name != "Args") {
					continue
				}
				if v, ok := strs(kv.Value); ok {
					found = true
					if k.Name == "Command" {
						cmd = v
					} else {
						args = v
					}
				}
			}
			if line := extract.ContainerCommand(cmd, args); found && line != "" {
				e.cmds = append(e.cmds, extract.Ref{Src: src, Kind: "references", Line: e.line(t.Pos()), Command: line})
			}
		case *ast.CallExpr:
			sel, ok := ast.Unparen(t.Fun).(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Command" && sel.Sel.Name != "CommandContext") {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); !ok || pkgPath(info, id) != "os/exec" {
				return true
			}
			args := t.Args
			if sel.Sel.Name == "CommandContext" && len(args) > 0 {
				args = args[1:]
			}
			var words []string
			for _, a := range args {
				s, ok := constString(info, a)
				if !ok {
					break
				}
				words = append(words, s)
			}
			if len(words) > 1 {
				e.cmds = append(e.cmds, extract.Ref{Src: src, Kind: "references", Line: e.line(t.Pos()),
					Command: strings.Join(words, " ")})
			}
		}
		return true
	})
}
