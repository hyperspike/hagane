package extract

import (
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Remote calls: an edge from the code that calls an rpc, an HTTP operation
// or a route to the code that serves it.
//
// Extraction meets a remote call at the contract between the two sides:
// the client calls the rpc (or a generated stub that refers to it) and the
// server implements it. Both edges point at the contract, so following
// dependents backwards from a handler never reaches its callers, and
// following callees from a caller stops at the proto. LinkRemote joins the
// two with an inferred calls edge from each caller to each handler.
//
// For each rpc, operation and route node:
//   - its handlers are the functions and methods that implement it, the
//     functions a route refers to (its handler), and the handlers of the
//     routes that implement it (an OpenAPI operation served by a route).
//     A route with no handler of its own (a Twirp route) is served by the
//     handlers of the rpc it implements;
//   - its callers are the functions and methods that call it, and the
//     callers of generated stubs that call or refer to it (a gRPC client
//     interface method);
//   - handlers outside generated code and tests are preferred: a server
//     interface in generated code and a fake server in a test implement
//     the rpc too, but are not what a caller reaches. More than maxCopies
//     handlers is ambiguous and links none;
//   - of several handlers, a caller links to those sharing the most
//     leading directories with it, ambiguous when that is still more than
//     one.
//
// The edge's confidence is the lower of the two it joins.

// remoteCallable are the node kinds that call and serve.
var remoteCallable = map[string]bool{"function": true, "method": true, "constructor": true, "test": true}

// remoteEndpoint are the contract node kinds.
var remoteEndpoint = map[string]bool{"rpc": true, "operation": true, "route": true}

type remoteEdge struct {
	key  string
	conf int
	line int
	fi   int // file holding the edge
}

type remoteLinker struct {
	files    []codegraph.File
	nodes    map[string]codegraph.Node
	keyFile  map[string]int
	genFile  map[int]bool
	testFile map[int]bool
	// in[dst][kind] lists edges into dst.
	in map[string]map[string][]remoteEdge
	// out[src][kind] lists edges out of src.
	out     map[string]map[string][]remoteEdge
	touched map[int]bool
}

// LinkRemote adds a calls edge from each caller of an rpc, operation or
// route to each of its handlers.
func LinkRemote(files []codegraph.File) []codegraph.File {
	l := &remoteLinker{files: files, nodes: map[string]codegraph.Node{}, keyFile: map[string]int{}, genFile: map[int]bool{},
		testFile: map[int]bool{}, in: map[string]map[string][]remoteEdge{}, out: map[string]map[string][]remoteEdge{}, touched: map[int]bool{}}
	var endpoints []string
	for i, f := range files {
		for _, n := range f.Nodes {
			l.nodes[n.Key] = n
			l.keyFile[n.Key] = i
			if n.Kind == "file" {
				if g, _ := n.Attrs["generated"].(bool); g {
					l.genFile[i] = true
				}
				if isTestNode(n) {
					l.testFile[i] = true
				}
			}
			if remoteEndpoint[n.Kind] {
				endpoints = append(endpoints, n.Key)
			}
		}
	}
	if len(endpoints) == 0 {
		return files
	}
	for i, f := range files {
		for _, e := range f.Edges {
			switch e.Kind {
			case "calls", "references", "implements", "middleware":
			default:
				continue
			}
			add(l.in, e.Dst, e.Kind, remoteEdge{key: e.Src, conf: e.Confidence, line: e.Line, fi: i})
			add(l.out, e.Src, e.Kind, remoteEdge{key: e.Dst, conf: e.Confidence, line: e.Line, fi: i})
		}
	}
	flows := codegraph.File{Path: FlowPath}
	for _, ep := range endpoints {
		handlers := l.preferred(l.handlers(ep, 0))
		if len(handlers) == 0 || len(handlers) > maxCopies {
			continue
		}
		callers := l.callers(ep)
		for _, c := range callers {
			hs := l.nearest(c.key, handlers)
			for _, h := range hs {
				if c.key != h.key {
					l.edge(c, h, len(hs) > 1)
				}
			}
		}
		l.flow(&flows, ep, handlers, callers)
	}
	for i := range l.touched {
		sortFile(&l.files[i])
	}
	files = l.files
	if len(flows.Nodes) > 0 {
		sortFile(&flows)
		files = append(files, flows)
		slices.SortFunc(files, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
	}
	return files
}

// Endpoint flows (docs/decisions/code-graph-groups.md): one flow node per
// endpoint some code outside tests calls, in the synthetic file FlowPath,
// with a member edge to the endpoint, each handler, each caller, and the
// middleware of the routes serving it. A flow is a hyperedge: the request
// path across languages as one record, which graph_node, graph_affected
// and graph_impact show for any member.
const (
	FlowPath       = codegraph.FlowPath
	FlowKind       = codegraph.FlowKind
	MemberKind     = codegraph.MemberKind
	flowPrefix     = "flow:"
	maxFlowCallers = 50
)

func (l *remoteLinker) flow(out *codegraph.File, ep string, handlers, callers []remoteEdge) {
	callers = slices.DeleteFunc(slices.Clone(callers), func(c remoteEdge) bool { return l.testFile[l.keyFile[c.key]] })
	if len(callers) == 0 {
		return
	}
	slices.SortFunc(callers, func(a, b remoteEdge) int { return strings.Compare(a.key, b.key) })
	capped := len(callers) > maxFlowCallers
	callers = callers[:min(len(callers), maxFlowCallers)]
	// The middleware of the endpoint, and of the routes implementing it.
	var mw []remoteEdge
	routes := []string{ep}
	for _, e := range l.in[ep]["implements"] {
		if l.nodes[e.key].Kind == "route" {
			routes = append(routes, e.key)
		}
	}
	for _, r := range routes {
		mw = append(mw, l.out[r]["middleware"]...)
	}
	mw = dedupe(mw)
	n := l.nodes[ep]
	key := flowPrefix + ep
	name := n.QualifiedName
	if name == "" {
		name = n.Name
	}
	keys := func(es []remoteEdge) []string {
		out := make([]string, len(es))
		for i, e := range es {
			out[i] = e.key
		}
		return out
	}
	// Edges carry no attributes, so the node says which member is which;
	// members it does not name are callers, the list that can grow long.
	attrs := map[string]any{"endpoint": ep, "handlers": keys(handlers), "callers": len(callers)}
	if len(mw) > 0 {
		attrs["middleware"] = keys(mw)
	}
	if capped {
		attrs["callers_capped"] = true
	}
	out.Nodes = append(out.Nodes, codegraph.Node{Key: key, Kind: FlowKind, Name: name, QualifiedName: name, Attrs: attrs})
	seen := map[string]bool{}
	member := func(dst string, conf int) {
		if !seen[dst] {
			seen[dst] = true
			out.Edges = append(out.Edges, codegraph.Edge{Src: key, Dst: dst, Kind: MemberKind, Provenance: codegraph.ProvenanceInferred, Confidence: max(conf, 1)})
		}
	}
	member(ep, 100)
	for _, es := range [][]remoteEdge{handlers, callers, mw} {
		for _, e := range es {
			member(e.key, e.conf)
		}
	}
}

func add(m map[string]map[string][]remoteEdge, key, kind string, e remoteEdge) {
	if m[key] == nil {
		m[key] = map[string][]remoteEdge{}
	}
	m[key][kind] = append(m[key][kind], e)
}

func (l *remoteLinker) callable(key string) bool { return remoteCallable[l.nodes[key].Kind] }

func (l *remoteLinker) generated(key string) bool { return l.genFile[l.keyFile[key]] }

// handlers lists the code serving ep; depth bounds the hops through routes
// and the rpcs they implement.
func (l *remoteLinker) handlers(ep string, depth int) []remoteEdge {
	var hs []remoteEdge
	for _, e := range l.in[ep]["implements"] {
		switch {
		case l.callable(e.key):
			hs = append(hs, e)
		case l.nodes[e.key].Kind == "route" && depth < 2:
			// A route serving an operation is served by its handler.
			for _, h := range l.routeHandlers(e.key) {
				hs = append(hs, weaker(h, e.conf))
			}
		}
	}
	if l.nodes[ep].Kind == "route" {
		hs = append(hs, l.routeHandlers(ep)...)
		if len(hs) == 0 && depth < 2 {
			for _, e := range l.out[ep]["implements"] {
				for _, h := range l.handlers(e.key, depth+1) {
					hs = append(hs, weaker(h, e.conf))
				}
			}
		}
	}
	return dedupe(hs)
}

// routeHandlers are the functions a route refers to.
func (l *remoteLinker) routeHandlers(route string) []remoteEdge {
	var hs []remoteEdge
	for _, e := range l.out[route]["references"] {
		if l.callable(e.key) {
			hs = append(hs, e)
		}
	}
	return hs
}

// preferred keeps the handlers outside generated code and tests when there
// are any, then those outside generated code.
func (l *remoteLinker) preferred(hs []remoteEdge) []remoteEdge {
	real := slices.DeleteFunc(slices.Clone(hs), func(e remoteEdge) bool { return l.generated(e.key) || l.testFile[l.keyFile[e.key]] })
	if len(real) > 0 {
		return real
	}
	return slices.DeleteFunc(hs, func(e remoteEdge) bool { return l.generated(e.key) })
}

// callers lists the code calling ep outside generated code: directly, or
// through a generated stub.
func (l *remoteLinker) callers(ep string) []remoteEdge {
	var cs []remoteEdge
	for _, kind := range []string{"calls", "references"} {
		for _, e := range l.in[ep][kind] {
			if !l.callable(e.key) {
				continue
			}
			if !l.generated(e.key) {
				if kind == "calls" {
					cs = append(cs, e)
				}
				continue
			}
			for _, c := range l.in[e.key]["calls"] {
				if l.callable(c.key) && !l.generated(c.key) {
					cs = append(cs, weaker(c, e.conf))
				}
			}
		}
	}
	return dedupe(cs)
}

func weaker(e remoteEdge, conf int) remoteEdge {
	e.conf = min(e.conf, conf)
	return e
}

// dedupe keeps each key once, at its highest confidence.
func dedupe(es []remoteEdge) []remoteEdge {
	at := map[string]int{}
	var out []remoteEdge
	for _, e := range es {
		if i, ok := at[e.key]; ok {
			if e.conf > out[i].conf {
				out[i] = e
			}
			continue
		}
		at[e.key] = len(out)
		out = append(out, e)
	}
	return out
}

// nearest keeps the handlers sharing the most leading directories with the
// caller: in a repository of examples each serving the same rpc, a client's
// own server.
func (l *remoteLinker) nearest(caller string, hs []remoteEdge) []remoteEdge {
	if len(hs) < 2 {
		return hs
	}
	dir := strings.Split(path.Dir(l.files[l.keyFile[caller]].Path), "/")
	best, out := -1, []remoteEdge(nil)
	for _, h := range hs {
		hd := strings.Split(path.Dir(l.files[l.keyFile[h.key]].Path), "/")
		n := 0
		for n < len(dir) && n < len(hd) && dir[n] == hd[n] {
			n++
		}
		switch {
		case n > best:
			best, out = n, []remoteEdge{h}
		case n == best:
			out = append(out, h)
		}
	}
	return out
}

// edge adds caller c -> handler h to the file holding c's call, ambiguous
// when the caller has other handlers as near.
func (l *remoteLinker) edge(c, h remoteEdge, ambiguous bool) {
	for _, e := range l.out[c.key]["calls"] {
		if e.key == h.key {
			return
		}
	}
	f := &l.files[c.fi]
	e := codegraph.Edge{Src: c.key, Dst: h.key, Kind: "calls", Provenance: codegraph.ProvenanceInferred,
		Confidence: min(c.conf, h.conf), Line: c.line}
	if ambiguous {
		e.Provenance, e.Confidence = codegraph.ProvenanceAmbiguous, min(e.Confidence, linkAmbiguous)
	}
	f.Edges = append(f.Edges, e)
	add(l.out, c.key, "calls", remoteEdge{key: h.key})
	l.touched[c.fi] = true
}
