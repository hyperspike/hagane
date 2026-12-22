package client

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/client/graphindex"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph/lookup"
)

// Answering graph tools from the local index (localgraph.go), with the
// API's own schemas, so a local answer reads like Hagane's. Whatever the
// index cannot answer exactly (fuzzy matches, ambiguous names, files it
// has no text for, arguments it does not know) is forwarded instead.

// localTools are the tools the index may answer, with the arguments each
// accepts; a call with any other argument is forwarded.
var localTools = map[string]map[string]bool{
	"find_graph_nodes": {"owner": true, "repo": true, "ref": true, "q": true, "kind": true, "path_prefix": true, "limit": true},
	"get_graph_source": {"owner": true, "repo": true, "ref": true, "key": true, "context": true, "max_chars": true},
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
	var out any
	var err error
	switch tool {
	case "find_graph_nodes":
		out, err = l.find(v, args)
	case "get_graph_source":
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

// graphResult is the gateway's result for v, the notice first.
func graphResult(v any) (*mcp.CallToolResult, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	n, _ := json.Marshal(localGraphNotice)
	b = append(append([]byte(`{"notice":`), n...), append([]byte(","), b[1:]...)...)
	m["notice"] = localGraphNotice
	return &mcp.CallToolResult{
		Meta:              mcp.Meta{untrustedMeta: true, servedByMeta: "client"},
		Content:           []mcp.Content{&mcp.TextContent{Text: string(b)}},
		StructuredContent: m,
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
func (l *LocalGraph) find(v *localView, args map[string]any) (api.GraphNodeList, error) {
	query, ok1 := strArg(args, "q")
	kinds, ok2 := strsArg(args, "kind")
	prefix, ok3 := strArg(args, "path_prefix")
	limit, ok4 := intArg(args, "limit")
	query = strings.ToLower(strings.TrimSpace(query))
	if !ok1 || !ok2 || !ok3 || !ok4 || query == "" {
		return api.GraphNodeList{}, errNotLocal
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
		return api.GraphNodeList{}, errNotLocal
	}
	deg := v.degrees
	// Nodes are stored in key byte order, so their positions break ties as
	// the keys would.
	slices.SortFunc(ms, func(a, b match) int {
		if c := lookup.Compare(a.rank, int(deg[a.i]), "", b.rank, int(deg[b.i]), ""); c != 0 {
			return c
		}
		return a.i - b.i
	})
	ms = ms[:min(len(ms), limit)]
	out := api.GraphNodeList{Ref: v.ref, CommitId: ix.Commit(), Nodes: make([]api.GraphNode, len(ms))}
	for j, m := range ms {
		out.Nodes[j] = nodeAt(v, m.i, true)
	}
	return out, nil
}

// nodeAt is node i as the API reports it, without the analytics only the
// whole graph has.
func nodeAt(v *localView, i int, short bool) api.GraphNode {
	ix := v.ix
	n := ix.Node(i)
	out := api.GraphNode{Key: n.Key, Kind: n.Kind, Name: n.Name, QualifiedName: n.QualifiedName,
		File: string(ix.FilePath(n.File)), Language: ix.File(n.File).Language, StartLine: n.Start, EndLine: n.End,
		Signature: n.Signature, Summary: n.Summary, Degree: int(v.degrees[i])}
	if n.Test != "" {
		parts := strings.SplitN(n.Test, "\x00", 3)
		for len(parts) < 2 {
			parts = append(parts, "")
		}
		out.Test = api.GraphTestInfo{Kind: parts[0], Framework: parts[1]}
	}
	out.Complexity, _, _ = ix.Measures(i)
	if c := ix.Calls(i); c > 0 && (n.Kind != "file" || n.Key != out.File) {
		out.UnlinkedCalls = c
	}
	if short {
		out.Summary = codegraph.ListSummary(out.Summary)
	}
	return out
}

// source is codegraph.Service.Source for a node: a key, or a name only one
// node has. Ambiguous and unknown names are forwarded, for the server's
// candidates and errors.
func (l *LocalGraph) source(v *localView, args map[string]any) (api.GraphSource, error) {
	sel, ok1 := strArg(args, "key")
	ctxLines, ok2 := intArg(args, "context")
	maxChars, ok3 := intArg(args, "max_chars")
	sel = strings.TrimSpace(sel)
	if !ok1 || !ok2 || !ok3 || sel == "" {
		return api.GraphSource{}, errNotLocal
	}
	i, ok := v.ix.Find(sel)
	if !ok {
		if i, ok = uniqueName(v.ix, strings.ToLower(sel)); !ok {
			return api.GraphSource{}, errNotLocal
		}
	}
	n := nodeAt(v, i, false)
	if n.Kind == "package" {
		return api.GraphSource{}, errNotLocal
	}
	file, _, _ := v.ix.Lines(i)
	content, err := l.content(v.ix, file)
	if err != nil {
		return api.GraphSource{}, err
	}
	c := lookup.Cut(content, lookup.Lines{File: n.Kind == "file", Start: n.StartLine, End: n.EndLine}, false,
		min(max(ctxLines, 0), codegraph.MaxSourceContext), clampInt(maxChars, codegraph.DefaultSourceChars, codegraph.MaxSourceChars))
	return api.GraphSource{Ref: v.ref, CommitId: v.ix.Commit(), Key: n.Key, Kind: n.Kind, Title: n.QualifiedName, File: n.File,
		StartLine: max(c.Start, 1), EndLine: max(c.End, 1), Text: c.Text, Truncated: c.Truncated, Note: c.Note}, nil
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

// blobCache keeps file text by git blob id, least recently used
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
