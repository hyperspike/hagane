package analyze

import (
	"cmp"
	"fmt"
	"math/bits"
	"slices"
	"strings"
)

// Data flow from entry points to findings (docs/decisions/code-graph-
// findings.md, "Data flow"). The Go and source analyses summarise each
// function: its parameters, which of them each argument of each call it
// makes derives from, and which of them the value at each of its security
// findings derives from. The graph rules then walk the graph's calls from
// an entry's handlers, whose parameters are the entry's input (a request,
// a message, a command's arguments), carrying the parameters that hold it,
// to tell a finding the input reaches from one it does not.
//
// Within a function, derivation is flow-insensitive and by name (Go: by
// object): a variable assigned from an expression that mentions a
// parameter, or another such variable, derives from it, and so does an
// object a method is called on with such an argument (a builder's
// WriteString, a list's append). It is an approximation, precise rather
// than complete: values carried in fields, globals, channels or the
// database between functions are not followed.

// FileFlow is one file's function summaries.
type FileFlow struct {
	Path  string
	Funcs []FuncFlow
}

// FuncFlow summarises one function, method or function literal; a literal
// that is not a graph node is folded into the node that holds it.
type FuncFlow struct {
	StartLine, EndLine int
	// Params are the parameters' names in order, the receiver (Go's,
	// Python's self, Java's this) left out, then the inputs the function
	// reads without a parameter (Flask's request), which only an entry's
	// handler takes as its input.
	Params []string
	// Arity is how many of Params are parameters.
	Arity int
	Calls []CallFlow
	Sinks []SinkFlow
}

// paramSet is a set of parameter indices; parameters past the 64th are
// not tracked.
type paramSet uint64

func (s paramSet) has(i int) bool { return i < 64 && s&(1<<i) != 0 }

func param(i int) paramSet {
	if i < 0 || i >= 64 {
		return 0
	}
	return 1 << i
}

// first is the lowest index in s.
func (s paramSet) first() int { return bits.TrailingZeros64(uint64(s)) }

// CallFlow is a call the function makes: the callee's name as written
// (Query in db.Query) and, per argument, the parameters it derives from.
// Calls none of whose arguments derive from a parameter are left out.
type CallFlow struct {
	Callee string
	Args   []paramSet
	// Named are keyword arguments (Python, Kotlin) by name.
	Named map[string]paramSet
}

// SinkFlow is a security finding in the function (by line and rule) and
// the parameters its value derives from.
type SinkFlow struct {
	Line int
	Rule string
	From paramSet
}

// flowState is a function holding the entry's input in one of its
// parameters.
type flowState struct {
	node  string
	param int
}

// flows are the input flows of a graph's entries.
type flows struct {
	g       *graphIndex
	entries []entry
	funcs   map[string]*FuncFlow // by node key
	from    map[flowState]flowState
	entry   map[flowState]int
	// sinks are the summaries' sinks by path, line and rule, with the node
	// holding them.
	sinks map[string]map[string][]sinkAt
}

type sinkAt struct {
	node string
	from paramSet
}

func sinkKey(line int, rule string) string { return fmt.Sprintf("%d %s", line, rule) }

// summaries maps file summaries to graph nodes: each node takes the
// summary of the widest function within it whose first line it holds, so
// a literal that is no node of its own does not hide its function.
func (g *graphIndex) summaries(files []FileFlow) (map[string]*FuncFlow, map[string]map[string][]sinkAt) {
	funcs := map[string]*FuncFlow{}
	sinks := map[string]map[string][]sinkAt{}
	for _, ff := range files {
		for i := range ff.Funcs {
			fn := &ff.Funcs[i]
			n := g.enclosing(ff.Path, fn.StartLine)
			if n == nil {
				continue
			}
			if cur := funcs[n.Key]; cur == nil || fn.EndLine-fn.StartLine > cur.EndLine-cur.StartLine {
				funcs[n.Key] = fn
			}
		}
	}
	for _, ff := range files {
		for i := range ff.Funcs {
			fn := &ff.Funcs[i]
			n := g.enclosing(ff.Path, fn.StartLine)
			if n == nil || funcs[n.Key] != fn {
				continue
			}
			for _, s := range fn.Sinks {
				// The node holding the sink's line: a nested function that is
				// a node of its own takes it, with what this summary knows.
				at := g.enclosing(ff.Path, s.Line)
				if at == nil {
					continue
				}
				if sinks[ff.Path] == nil {
					sinks[ff.Path] = map[string][]sinkAt{}
				}
				k := sinkKey(s.Line, s.Rule)
				sinks[ff.Path][k] = append(sinks[ff.Path][k], sinkAt{node: at.Key, from: s.From})
			}
		}
	}
	return funcs, sinks
}

// flow walks the entries' input through calls, class by class as reach
// does, breadth first and in key order, so each function parameter keeps
// the shortest flow from the most exposed entry.
func (g *graphIndex) flow(entries []entry, files []FileFlow) *flows {
	fl := &flows{g: g, entries: entries, from: map[flowState]flowState{}, entry: map[flowState]int{}}
	fl.funcs, fl.sinks = g.summaries(files)
	if len(fl.funcs) == 0 {
		return fl
	}
	root := flowState{param: -1}
	for class := classRequest; class <= classCommand; class++ {
		var queue []flowState
		for i, e := range entries {
			if e.class != class {
				continue
			}
			for _, h := range e.handlers {
				fn := fl.funcs[h]
				if fn == nil {
					continue
				}
				for p := range fn.Params {
					s := flowState{h, p}
					if _, seen := fl.from[s]; !seen && p < 64 {
						fl.from[s], fl.entry[s] = root, i
						queue = append(queue, s)
					}
				}
			}
		}
		for len(queue) > 0 {
			s := queue[0]
			queue = queue[1:]
			fn := fl.funcs[s.node]
			for _, x := range g.out[s.node] {
				if !callEdges[x.Kind] {
					continue
				}
				t := g.nodes[x.Dst]
				callee := fl.funcs[x.Dst]
				if t == nil || !t.callable() || callee == nil || callee.Arity == 0 {
					continue
				}
				for _, c := range fn.Calls {
					if c.Callee != t.Name {
						continue
					}
					var to []int
					for j, a := range c.Args {
						if a.has(s.param) {
							to = append(to, min(j, callee.Arity-1))
						}
					}
					for name, a := range c.Named {
						if j := slices.Index(callee.Params[:callee.Arity], name); j >= 0 && a.has(s.param) {
							to = append(to, j)
						}
					}
					for _, j := range to {
						next := flowState{x.Dst, j}
						if _, seen := fl.from[next]; !seen && j < 64 {
							fl.from[next], fl.entry[next] = s, fl.entry[s]
							queue = append(queue, next)
						}
					}
				}
			}
		}
	}
	return fl
}

// known reports whether a summary covers the finding at path, line and
// rule.
func (fl *flows) known(path string, line int, rule string) bool {
	return len(fl.sinks[path][sinkKey(line, rule)]) > 0
}

// reaching is the flow that carries an entry's input to the finding at
// path, line and rule: the state holding it, most exposed entry first,
// then shortest; ok is false when no input reaches it.
func (fl *flows) reaching(path string, line int, rule string) (flowState, bool) {
	var best flowState
	found := false
	for _, s := range fl.sinks[path][sinkKey(line, rule)] {
		for set := s.from; set != 0; set &= set - 1 {
			st := flowState{s.node, set.first()}
			if _, ok := fl.from[st]; !ok {
				continue
			}
			if !found || fl.better(st, best) {
				best, found = st, true
			}
		}
	}
	return best, found
}

// better orders flows: the more exposed entry's class, then the shorter
// flow, then the earlier entry and node key.
func (fl *flows) better(a, b flowState) bool {
	ea, eb := fl.entry[a], fl.entry[b]
	return cmp.Or(cmp.Compare(fl.entries[ea].class, fl.entries[eb].class), cmp.Compare(fl.depth(a), fl.depth(b)),
		cmp.Compare(ea, eb), strings.Compare(a.node, b.node), cmp.Compare(a.param, b.param)) < 0
}

func (fl *flows) depth(s flowState) int {
	d := 0
	for cur := s; cur.param >= 0; cur = fl.from[cur] {
		d++
	}
	return d
}

// describe names a flow: "route GET /x: handle(r) → build(name)".
func (fl *flows) describe(s flowState) string {
	var names []string
	for cur := s; cur.param >= 0; cur = fl.from[cur] {
		p := "?"
		if fn := fl.funcs[cur.node]; fn != nil && cur.param < len(fn.Params) {
			p = fn.Params[cur.param]
		}
		names = append(names, fl.g.nodes[cur.node].short()+"("+p+")")
	}
	slices.Reverse(names)
	if len(names) > maxPathShown {
		names = slices.Concat(names[:2], []string{fmt.Sprintf("(%d more)", len(names)-5)}, names[len(names)-3:])
	}
	return fl.entries[fl.entry[s]].what + ": " + strings.Join(names, " → ")
}
