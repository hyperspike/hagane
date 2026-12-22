package client

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/client/graphindex"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph/lookup"
)

// Answering graph tools from the local index (localgraph.go). Each answer
// is the server's for the same graph: the same nodes in the same order,
// the same fields and the same source text, as golden tests check
// (integration/localgraph_test.go). Whatever the index cannot answer
// exactly (fuzzy matches, ambiguous names, files it has no text for,
// arguments it does not know) is forwarded instead.

// localTools are the tools the index may answer, with the arguments each
// accepts; a call with any other argument is forwarded.
var localTools = map[string]map[string]bool{
	"graph_find": {"scope": true, "project": true, "repo": true, "ref": true, "query": true, "kinds": true,
		"path_prefix": true, "limit": true, "include_source": true, "source_chars": true},
	"graph_source": {"scope": true, "project": true, "repo": true, "ref": true, "node": true, "context": true,
		"max_chars": true},
}

// Serve answers tool with args from the index, or reports false when the
// call is to be forwarded. args already hold the session's defaults.
func (l *LocalGraph) Serve(_ context.Context, tool string, args map[string]any) (*mcp.CallToolResult, bool) {
	accepted, ok := localTools[tool]
	if !ok || l == nil {
		return nil, false
	}
	for k := range args {
		if !accepted[k] {
			return nil, false
		}
	}
	v, release, ok := l.view(args)
	if !ok {
		return nil, false
	}
	defer release()
	var out map[string]any
	var err error
	switch tool {
	case "graph_find":
		out, err = l.find(v, args)
	case "graph_source":
		out, err = l.source(v, args)
	}
	if err != nil {
		return nil, false
	}
	res, err := graphResult(out)
	if err != nil {
		return nil, false
	}
	return res, true
}

// graphResult is internal/mcp's noticeResult for a graph tool: the JSON
// object indented by two spaces, with the notice spliced in first.
func graphResult(v map[string]any) (*mcp.CallToolResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	n, _ := json.Marshal(localGraphNotice)
	b = append(append([]byte("{\n  \"notice\": "), n...), append([]byte(","), b[1:]...)...)
	return &mcp.CallToolResult{
		Meta:              mcp.Meta{untrustedMeta: true, servedByMeta: "client"},
		Content:           []mcp.Content{&mcp.TextContent{Text: string(b)}},
		StructuredContent: json.RawMessage(b),
	}, nil
}

// Argument readers: each reports false for a value of the wrong type,
// which the server would refuse, so the call is forwarded and it does.
func strArg(args map[string]any, k string) (string, bool) {
	v, ok := args[k]
	if !ok {
		return "", true
	}
	s, ok := v.(string)
	return s, ok
}

func intArg(args map[string]any, k string) (int, bool) {
	v, ok := args[k]
	if !ok {
		return 0, true
	}
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) > 1<<31 {
		return 0, false
	}
	return int(f), true
}

func boolArg(args map[string]any, k string) (bool, bool) {
	v, ok := args[k]
	if !ok {
		return false, true
	}
	b, ok := v.(bool)
	return b, ok
}

func strsArg(args map[string]any, k string) ([]string, bool) {
	v, ok := args[k]
	if !ok || v == nil {
		return nil, true
	}
	xs, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func clampInt(v, def, hi int) int {
	if v <= 0 {
		return def
	}
	return min(v, hi)
}

// find is codegraph.Service.FindNodes without its fuzzy fallback: a query
// nothing matches is forwarded, so the server's trigram tier answers it.
func (l *LocalGraph) find(v *localView, args map[string]any) (map[string]any, error) {
	query, ok1 := strArg(args, "query")
	kinds, ok2 := strsArg(args, "kinds")
	prefix, ok3 := strArg(args, "path_prefix")
	limit, ok4 := intArg(args, "limit")
	withSource, ok5 := boolArg(args, "include_source")
	sourceChars, ok6 := intArg(args, "source_chars")
	query = strings.ToLower(strings.TrimSpace(query))
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || query == "" {
		return nil, errNotLocal
	}
	limit = clampInt(limit, codegraph.DefaultLimit, codegraph.MaxLimit)
	prefix = lookup.CleanPathPrefix(prefix)
	ix := v.ix
	q, pre := []byte(query), []byte(prefix)
	type match struct{ i, rank int }
	var ms []match
	for i := range ix.Len() {
		if len(kinds) > 0 && !slices.Contains(kinds, ix.String(i, graphindex.Kind)) {
			continue
		}
		// A file's churn node is named by its path: unless asked for, it
		// would match every search for the file (FindCodeNodes).
		if len(kinds) == 0 && ix.String(i, graphindex.Kind) == codegraph.ChurnKind {
			continue
		}
		if len(pre) > 0 {
			if f, _, _ := ix.Lines(i); !bytes.HasPrefix(ix.FilePath(f), pre) {
				continue
			}
		}
		r := lookup.RankBytes(q, ix.Bytes(i, graphindex.LowerName), ix.Bytes(i, graphindex.LowerQualifiedName),
			ix.Bytes(i, graphindex.LowerKey))
		if r != lookup.NoMatch {
			ms = append(ms, match{i, r})
		}
	}
	if len(ms) == 0 {
		return nil, errNotLocal
	}
	deg := v.stats.Degrees
	// Nodes are stored in key byte order, so their positions break ties as
	// the keys would.
	slices.SortFunc(ms, func(a, b match) int {
		if c := lookup.Compare(a.rank, int(deg[a.i]), "", b.rank, int(deg[b.i]), ""); c != 0 {
			return c
		}
		return a.i - b.i
	})
	ms = ms[:min(len(ms), limit)]
	nodes := make([]codegraph.NodeView, len(ms))
	idx := make([]int, len(ms))
	for j, m := range ms {
		nodes[j], idx[j] = nodeViewAt(v, m.i, true), m.i
	}
	out := map[string]any{"graph": v.stats.Graph, "nodes": nodes}
	if withSource {
		if err := l.attachSource(v, nodes, idx, sourceChars, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// nodeViewAt is node i as the server's nodeView reports it.
func nodeViewAt(v *localView, i int, short bool) codegraph.NodeView {
	ix := v.ix
	n := ix.Node(i)
	nv := codegraph.NodeView{Key: n.Key, Kind: n.Kind, Name: n.Name, QualifiedName: n.QualifiedName,
		File: string(ix.FilePath(n.File)), Language: ix.File(n.File).Language, StartLine: n.Start, EndLine: n.End,
		Signature: n.Signature, Summary: n.Summary, Degree: int(v.stats.Degrees[i])}
	if h := v.stats.HubScores[i]; h >= 0 {
		nv.HubScore = &h
	}
	if c := v.stats.Communities[i]; c >= 0 {
		ci := int(c)
		nv.Community = &ci
	}
	if n.Test != "" {
		parts := strings.SplitN(n.Test, "\x00", 3)
		for len(parts) < 3 {
			parts = append(parts, "")
		}
		nv.Test = &codegraph.TestInfo{Kind: parts[0], Framework: parts[1], ID: parts[2]}
	}
	nv.Complexity, nv.Nesting, nv.UnresolvedImports = ix.Measures(i)
	if c := ix.Calls(i); c > 0 {
		if n.Kind == "file" && n.Key == nv.File {
			nv.UnresolvedCalls = c
		} else {
			nv.UnlinkedCalls = c
		}
	}
	if short {
		nv.Summary = codegraph.ListSummary(nv.Summary)
	}
	return nv
}

// attachSource is internal/mcp's attachSource with
// codegraph.Service.NodeSources: declarations (not files) share one budget
// spent in order. A node whose file the index has no text for sends the
// whole call to the server, which says why.
func (l *LocalGraph) attachSource(v *localView, nodes []codegraph.NodeView, idx []int, maxChars int, out map[string]any) error {
	budget := clampInt(maxChars, codegraph.DefaultSourceChars, codegraph.MaxSourceChars)
	var keys []int // positions in nodes
	for j, n := range nodes {
		if n.Kind != "file" {
			keys = append(keys, j)
		}
	}
	for c, j := range keys {
		n := nodes[j]
		if n.Kind == "package" {
			continue
		}
		if budget < codegraph.MinInlineSourceChars {
			out["source_note"] = fmt.Sprintf("the source budget ran out after %d of %d nodes; raise source_chars or use graph_source", c, len(keys))
			break
		}
		file, _, _ := v.ix.Lines(idx[j])
		content, err := l.content(v.ix, file)
		if err != nil {
			return err
		}
		st := cutNode(content, n, false, 0, budget)
		budget -= len(st.Text)
		nodes[j].Source = &st
	}
	return nil
}

func cutNode(content string, n codegraph.NodeView, whole bool, ctx, maxChars int) codegraph.SourceText {
	c := lookup.Cut(content, lookup.Lines{File: n.Kind == "file", Start: n.StartLine, End: n.EndLine}, whole, ctx, maxChars)
	return codegraph.SourceText{Key: n.Key, Kind: n.Kind, Title: n.QualifiedName, File: n.File, Start: c.Start, End: c.End,
		Text: c.Text, Truncated: c.Truncated, Note: c.Note}
}

// source is codegraph.Service.Source for a node: a key, or a name only one
// node has. Ambiguous and unknown names are forwarded, for the server's
// candidates and errors.
func (l *LocalGraph) source(v *localView, args map[string]any) (map[string]any, error) {
	sel, ok1 := strArg(args, "node")
	ctxLines, ok2 := intArg(args, "context")
	maxChars, ok3 := intArg(args, "max_chars")
	sel = strings.TrimSpace(sel)
	if !ok1 || !ok2 || !ok3 || sel == "" {
		return nil, errNotLocal
	}
	i, ok := v.ix.Find(sel)
	if !ok {
		if i, ok = uniqueName(v.ix, strings.ToLower(sel)); !ok {
			return nil, errNotLocal
		}
	}
	n := nodeViewAt(v, i, false)
	if n.Kind == "package" {
		return nil, errNotLocal
	}
	file, _, _ := v.ix.Lines(i)
	content, err := l.content(v.ix, file)
	if err != nil {
		return nil, err
	}
	st := cutNode(content, n, false, min(max(ctxLines, 0), codegraph.MaxSourceContext),
		clampInt(maxChars, codegraph.DefaultSourceChars, codegraph.MaxSourceChars))
	return map[string]any{"graph": v.stats.Graph, "source": st}, nil
}

// uniqueName is the one node whose lowercased name is name.
func uniqueName(ix *graphindex.Index, name string) (int, bool) {
	q, found := []byte(name), -1
	for i := range ix.Len() {
		if bytes.Equal(ix.Bytes(i, graphindex.LowerName), q) {
			if found >= 0 {
				return 0, false
			}
			found = i
		}
	}
	return found, found >= 0
}

// blobCache keeps redacted file text by git blob id, least recently used
// first out, within a byte budget.
type blobCache struct {
	mu     sync.Mutex
	budget int
	size   int
	ll     *list.List
	m      map[string]*list.Element
}

type blobEntry struct {
	id   string
	text string
}

func newBlobCache(budget int) *blobCache {
	return &blobCache{budget: budget, ll: list.New(), m: map[string]*list.Element{}}
}

func (c *blobCache) get(id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[id]
	if !ok {
		return "", false
	}
	c.ll.MoveToFront(e)
	return e.Value.(*blobEntry).text, true
}

func (c *blobCache) put(id, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[id]; ok || len(text) > c.budget {
		return
	}
	c.m[id] = c.ll.PushFront(&blobEntry{id: id, text: text})
	c.size += len(text)
	for c.size > c.budget {
		e := c.ll.Back()
		b := e.Value.(*blobEntry)
		c.ll.Remove(e)
		delete(c.m, b.id)
		c.size -= len(b.text)
	}
}
