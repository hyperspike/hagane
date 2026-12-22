package codegraph

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Query limits. A token is estimated as four bytes of output.
const (
	DefaultQueryBudget = 2000
	MinQueryBudget     = 200
	MaxQueryBudget     = 8000
	DefaultQueryDepth  = 2
	MaxQueryDepth      = 4
	// DefaultHubPercentile: nodes whose degree is above this percentile of
	// the graph's are reported but not expanded, unless they are seeds.
	DefaultHubPercentile = 99

	maxQueryTerms     = 8
	seedsPerTerm      = 4
	semanticSeeds     = 8
	maxQuerySeeds     = 16
	queryHopDecay     = 0.5
	queryFanout       = 40 // neighbours fetched per expanded node, each direction
	maxQueryNodes     = 400
	maxQuerySignature = 120
	bytesPerToken     = 4
	// queryNodeShare is the part of the budget nodes may use; the rest is
	// for the edges among them, which say how the nodes connect.
	queryNodeShare = 0.65
	// With snippets, nodes and snippets may each use this share; the
	// edges get what is left, including what snippets do not use.
	querySnippetShare = 0.4
	// maxSnippetShare is the most of the snippet allowance one node's text
	// may use, so the best match does not crowd out the next ones.
	maxSnippetShare = 0.5
	// minSnippetBytes is the least room worth starting a snippet in.
	minSnippetBytes = 160
)

// QueryInput is a graph_query request.
type QueryInput struct {
	// Query is a question or keywords ("how does ingest validate edges").
	Query string
	// Budget is the most tokens the result may take (default 2000).
	Budget int
	// Depth is the most hops from a seed (default 2, max 4).
	Depth int
	// EdgeKinds restricts expansion to these edge kinds (all if empty).
	EdgeKinds []string
	// HubPercentile: nodes above this degree percentile are not expanded
	// (default 99; 100 expands everything).
	HubPercentile float64
	// IncludeDocs ranks Markdown, HTML and CSS nodes like code. By default
	// they score half, as test code does, so code comes first.
	IncludeDocs bool
	// Mode is QueryBest (default) or QueryDFS.
	Mode string
	// Snippets adds the stored source of the best declarations, within the
	// budget, where the scope stores source and the caller may read it.
	Snippets bool

	nodeShare float64 // set by Query
}

// Query modes.
const (
	// QueryBest expands the best-scoring node reached so far, so the
	// result is the neighbourhood most relevant to the question.
	QueryBest = "best"
	// QueryDFS follows each chain from the best seed to full depth before
	// the next, outgoing edges first, as graphify's DFS mode does: call
	// chains and how one part reaches another, listed in walk order.
	QueryDFS = "dfs"
)

// QueryResult is a budgeted subgraph around a question.
type QueryResult struct {
	Seeds []QuerySeed `json:"seeds"`
	// Text lists the nodes, best first, then the edges among them, in a
	// compact form sized to the budget.
	Text   string `json:"text"`
	Nodes  int    `json:"nodes"`
	Edges  int    `json:"edges"`
	Tokens int    `json:"tokens"`
	// Capped means the budget, not the depth, ended the expansion.
	Capped bool `json:"capped,omitempty"`
	// Semantic reports whether embedding matches seeded the query.
	Semantic bool `json:"semantic"`
	// Snippets counts the nodes whose source Text includes.
	Snippets int `json:"snippets,omitempty"`
	// SourceNote says why snippets were asked for but some or all are
	// missing.
	SourceNote string `json:"source_note,omitempty"`
}

// QuerySeed is a node the query started from, and why.
type QuerySeed struct {
	Key string `json:"key"`
	// Match is the query term that matched its name, or "semantic".
	Match string  `json:"match"`
	Score float64 `json:"score"`
}

// queryNode is a node reached by the query.
type queryNode struct {
	n     db.CodeNode
	score float64
	depth int
	seed  bool
}

// Query answers a question with the part of the graph around it, as
// graphify's query_graph does: seeds are the nodes whose names match the
// question's terms (and, when embeddings are configured, the nodes closest
// in meaning), and expansion is best-first from them, each hop scoring
// half and less for heuristic edges, until the token budget is spent.
// Hubs, and file and package nodes that are not seeds, are listed but not
// walked through, so one Queries struct or one widely imported package
// does not pull in the whole graph.
func (s *Service) Query(ctx context.Context, p memory.Principal, ref GraphRef, in QueryInput) (Graph, QueryResult, error) {
	in.Query = strings.TrimSpace(in.Query)
	if in.Query == "" {
		return Graph{}, QueryResult{}, invalidf("query is required")
	}
	if in.HubPercentile < 0 || in.HubPercentile > 100 {
		return Graph{}, QueryResult{}, invalidf("hub_percentile must be between 0 and 100")
	}
	switch in.Mode {
	case "":
		in.Mode = QueryBest
	case QueryBest, QueryDFS, "bfs":
		// graphify calls its default "bfs"; ours is best-first.
		if in.Mode == "bfs" {
			in.Mode = QueryBest
		}
	default:
		return Graph{}, QueryResult{}, invalidf("mode must be best or dfs")
	}
	if in.Budget == 0 {
		in.Budget = DefaultQueryBudget
	}
	in.Budget = min(max(in.Budget, MinQueryBudget), MaxQueryBudget)
	in.Depth = clamp(in.Depth, DefaultQueryDepth, MaxQueryDepth)
	if in.HubPercentile == 0 {
		in.HubPercentile = DefaultHubPercentile
	}
	terms := queryTerms(in.Query)
	var vec []float32
	if s.Semantic.Provider != nil {
		// Without embeddings, or when the query cannot be embedded, name
		// matches alone seed the query.
		v, _, err := s.embedQuery(ctx, in.Query)
		if err == nil {
			vec = v
		} else if !errors.Is(err, ErrSemanticUnavailable) {
			return Graph{}, QueryResult{}, err
		}
	}
	if len(terms) == 0 && vec == nil {
		return Graph{}, QueryResult{}, invalidf("query has no searchable terms (words of three or more letters)")
	}
	var res QueryResult
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		seeds, err := s.querySeeds(ctx, q, tx, g, terms, vec)
		if err != nil {
			return err
		}
		if len(seeds) == 0 {
			res.Text = fmt.Sprintf("No node's name matches %s. Try graph_find with part of a name, or graph_search to search by meaning.\n",
				strings.Join(terms, ", "))
			res.Tokens = len(res.Text) / bytesPerToken
			return nil
		}
		res.Semantic = vec != nil
		kinds, none, err := presentKinds(ctx, q, g.ID, in.EdgeKinds)
		if err != nil {
			return err
		}
		hubDegree := int32(1 << 30)
		if in.HubPercentile < 100 {
			if hubDegree, err = q.CodeDegreePercentile(ctx, db.CodeDegreePercentileParams{GraphID: g.ID, Fraction: in.HubPercentile / 100}); err != nil {
				return err
			}
		}
		in.nodeShare = queryNodeShare
		var note string
		if in.Snippets {
			if note, err = s.snippetsAvailable(ctx, q, g); err != nil {
				return err
			}
			if note == "" {
				in.nodeShare = querySnippetShare
			}
		}
		expand := expandQuery
		if in.Mode == QueryDFS {
			expand = expandQueryDFS
		}
		nodes, capped, err := expand(ctx, q, seeds, in, kinds, none, hubDegree)
		if err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(nodes))
		for i, n := range nodes {
			ids[i] = n.n.ID
		}
		edges, err := q.CodeEdgesAmong(ctx, db.CodeEdgesAmongParams{GraphID: g.ID, Ids: ids, MaxRows: int32(4 * maxQueryNodes)})
		if err != nil {
			return err
		}
		var snips []snippet
		if in.Snippets && note == "" {
			load := func(path string) (string, error) { return s.fileContent(ctx, q, g, path) }
			if snips, note, err = querySnippets(nodes, int(float64(in.Budget)*querySnippetShare)*bytesPerToken, load); err != nil {
				return err
			}
		}
		res = renderQuery(nodes, snips, edges, in.Budget, in.Mode)
		res.SourceNote = note
		res.Capped = res.Capped || capped
		res.Semantic = vec != nil
		for _, sd := range seeds {
			res.Seeds = append(res.Seeds, QuerySeed{Key: sd.n.Key, Match: sd.match, Score: round2(sd.score)})
		}
		return nil
	})
	if res.Seeds == nil {
		res.Seeds = []QuerySeed{}
	}
	return g, res, err
}

type seed struct {
	queryNode
	match string
}

// querySeeds finds the starting nodes by Reciprocal Rank Fusion of the
// question's name matches (one list for all terms, at nameWeight) and, with
// a vector, its semantic matches (docs/decisions/code-search-fusion.md).
// Each seed's score is its fused score over the best seed's, so the best is
// 1. The best maxQuerySeeds are kept; Match is the term that matched the
// seed's name best, or "semantic" when it ranked better by meaning.
func (s *Service) querySeeds(ctx context.Context, q *db.Queries, tx pgx.Tx, g Graph, terms []string, vec []float32) ([]seed, error) {
	f := newFusion()
	if vec != nil {
		hits, err := s.semanticMatches(ctx, tx, g, vec, nil, semanticSeeds)
		if err != nil {
			return nil, err
		}
		f.addSemantic(hits)
	}
	names, err := nameMatches(ctx, q, g, terms, seedsPerTerm, nil)
	if err != nil {
		return nil, err
	}
	f.addNames(names)
	xs := f.results(nil)
	out := make([]seed, 0, min(len(xs), maxQuerySeeds))
	for _, x := range xs[:min(len(xs), maxQuerySeeds)] {
		out = append(out, seed{queryNode{n: x.node, score: x.score / xs[0].score, seed: true}, x.match})
	}
	return out, nil
}

// nameMatches returns the terms' name matches, up to perTerm nodes of the
// given kinds per term, merged into one list (mergeNames).
func nameMatches(ctx context.Context, q *db.Queries, g Graph, terms []string, perTerm int, kinds []string) ([]nameMatch, error) {
	perTermRows := make([][]db.FindCodeNodesRow, len(terms))
	for i, t := range terms {
		st := stem(t)
		rows, err := q.FindCodeNodes(ctx, db.FindCodeNodesParams{GraphID: g.ID, Exact: t, Prefix: likePrefix(st),
			Pattern: "%" + likeEscape(st) + "%", Kinds: nonNil(kinds), MaxRows: int32(perTerm)})
		if err != nil {
			return nil, err
		}
		perTermRows[i] = rows
	}
	return mergeNames(perTermRows, terms), nil
}

// compareQueryNodes orders by score, then degree, then key.
func compareQueryNodes(a, b queryNode) int {
	switch {
	case a.score != b.score:
		if a.score > b.score {
			return -1
		}
		return 1
	case a.n.Degree != b.n.Degree:
		return int(b.n.Degree - a.n.Degree)
	}
	return strings.Compare(a.n.Key, b.n.Key)
}

type queryHeap []queryNode

func (h queryHeap) Len() int           { return len(h) }
func (h queryHeap) Less(i, j int) bool { return compareQueryNodes(h[i], h[j]) < 0 }
func (h queryHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *queryHeap) Push(x any)        { *h = append(*h, x.(queryNode)) }
func (h *queryHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// expandQuery walks best-first from the seeds and returns the nodes in the
// order they were taken, until their estimated size reaches the budget.
func expandQuery(ctx context.Context, q *db.Queries, seeds []seed, in QueryInput, kinds []string, noKinds bool, hubDegree int32) ([]queryNode, bool, error) {
	h := &queryHeap{}
	for _, sd := range seeds {
		sd.score *= nodeFactor(sd.queryNode, in.IncludeDocs)
		heap.Push(h, sd.queryNode)
	}
	taken := map[uuid.UUID]bool{}
	var out []queryNode
	used := 0
	budget := int(float64(in.Budget) * in.nodeShare)
	for h.Len() > 0 {
		x := heap.Pop(h).(queryNode)
		if taken[x.n.ID] {
			continue
		}
		cost := len(nodeLine(x.n)) / bytesPerToken
		if used+cost > budget || len(out) >= maxQueryNodes {
			return out, true, nil
		}
		taken[x.n.ID] = true
		used += cost
		out = append(out, x)
		if x.depth >= in.Depth || noKinds || (!x.seed && (x.n.Degree > hubDegree || container(x.n))) {
			continue
		}
		next := func(n db.CodeNode, edgeKind string, conf int16) {
			if taken[n.ID] {
				return
			}
			w := 0.5 + 0.5*float64(conf)/100
			if edgeKind == "contains" || edgeKind == "method" {
				w *= 0.7 // where a declaration is, more than what it does
			}
			y := queryNode{n: n, depth: x.depth + 1}
			y.score = x.score * queryHopDecay * w * nodeFactor(y, in.IncludeDocs)
			heap.Push(h, y)
		}
		outRows, err := q.CodeOutgoing(ctx, db.CodeOutgoingParams{NodeID: x.n.ID, Kinds: nonNil(kinds), MaxRows: queryFanout})
		if err != nil {
			return nil, false, err
		}
		for _, r := range outRows {
			next(r.CodeNode, r.EdgeKind, r.Confidence)
		}
		inRows, err := q.CodeIncoming(ctx, db.CodeIncomingParams{NodeID: x.n.ID, Kinds: nonNil(kinds), MaxRows: queryFanout})
		if err != nil {
			return nil, false, err
		}
		for _, r := range inRows {
			next(r.CodeNode, r.EdgeKind, r.Confidence)
		}
	}
	return out, false, nil
}

// expandQueryDFS walks depth-first from the seeds, best seed first, and
// returns the nodes in the order it reached them, until their estimated
// size reaches the budget. At each node, outgoing neighbours come before
// incoming ones and better-scoring before worse, so chains of calls read
// top-down. Hubs and containers end a chain as in expandQuery.
func expandQueryDFS(ctx context.Context, q *db.Queries, seeds []seed, in QueryInput, kinds []string, noKinds bool, hubDegree int32) ([]queryNode, bool, error) {
	start := make([]queryNode, len(seeds))
	for i, sd := range seeds {
		sd.score *= nodeFactor(sd.queryNode, in.IncludeDocs)
		start[i] = sd.queryNode
	}
	slices.SortFunc(start, compareQueryNodes)
	// The stack's top is its end: push the worst first.
	stack := slices.Clone(start)
	slices.Reverse(stack)
	taken := map[uuid.UUID]bool{}
	var out []queryNode
	used := 0
	budget := int(float64(in.Budget) * in.nodeShare)
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if taken[x.n.ID] {
			continue
		}
		cost := len(nodeLine(x.n)) / bytesPerToken
		if used+cost > budget || len(out) >= maxQueryNodes {
			return out, true, nil
		}
		taken[x.n.ID] = true
		used += cost
		out = append(out, x)
		if x.depth >= in.Depth || noKinds || (!x.seed && (x.n.Degree > hubDegree || container(x.n))) {
			continue
		}
		var outN, inN []queryNode
		hop := func(n db.CodeNode, edgeKind string, conf int16) queryNode {
			w := 0.5 + 0.5*float64(conf)/100
			if edgeKind == "contains" || edgeKind == "method" {
				w *= 0.7
			}
			y := queryNode{n: n, depth: x.depth + 1}
			y.score = x.score * queryHopDecay * w * nodeFactor(y, in.IncludeDocs)
			return y
		}
		outRows, err := q.CodeOutgoing(ctx, db.CodeOutgoingParams{NodeID: x.n.ID, Kinds: nonNil(kinds), MaxRows: queryFanout})
		if err != nil {
			return nil, false, err
		}
		for _, r := range outRows {
			if !taken[r.CodeNode.ID] {
				outN = append(outN, hop(r.CodeNode, r.EdgeKind, r.Confidence))
			}
		}
		inRows, err := q.CodeIncoming(ctx, db.CodeIncomingParams{NodeID: x.n.ID, Kinds: nonNil(kinds), MaxRows: queryFanout})
		if err != nil {
			return nil, false, err
		}
		for _, r := range inRows {
			if !taken[r.CodeNode.ID] {
				inN = append(inN, hop(r.CodeNode, r.EdgeKind, r.Confidence))
			}
		}
		slices.SortFunc(outN, compareQueryNodes)
		slices.SortFunc(inN, compareQueryNodes)
		// Popped first: the best outgoing neighbour.
		for i := len(inN) - 1; i >= 0; i-- {
			stack = append(stack, inN[i])
		}
		for i := len(outN) - 1; i >= 0; i-- {
			stack = append(stack, outN[i])
		}
	}
	return out, false, nil
}

// docLanguages are document languages, ranked below code by default.
var docLanguages = map[string]bool{"markdown": true, "html": true, "css": true, "mdoc": true}

// nodeFactor scales a node's score: documents (unless includeDocs) and
// test code score half, and so do file and package nodes reached from a
// seed, which say less than the declarations in them.
func nodeFactor(x queryNode, includeDocs bool) float64 {
	f := 1.0
	if !includeDocs && x.n.Language != nil && docLanguages[*x.n.Language] {
		f *= 0.5
	}
	if plumbing(x.n.Attrs) { // test or generated code
		f *= 0.5
	}
	if !x.seed && container(x.n) {
		f *= 0.5
	}
	return f
}

func container(n db.CodeNode) bool { return n.Kind == "file" || n.Kind == "package" }

// nodeLine is a node's line in the result: key, kind, location and
// signature (or the start of its summary).
func nodeLine(n db.CodeNode) string {
	var b strings.Builder
	b.WriteString(n.Key)
	b.WriteString(" [")
	b.WriteString(n.Kind)
	b.WriteString("] ")
	b.WriteString(n.FilePath)
	if l := intOf(n.StartLine); l > 0 {
		fmt.Fprintf(&b, ":%d", l)
	}
	text := deref(n.Signature)
	if text == "" {
		text = deref(n.Summary)
	}
	if text = strings.Join(strings.Fields(text), " "); text != "" {
		b.WriteString("  ")
		b.WriteString(truncate(text, maxQuerySignature))
	}
	b.WriteByte('\n')
	return b.String()
}

// renderQuery writes the nodes, then as many edges among them as the
// budget leaves room for. contains and method edges are left out: node
// keys and files already say where things are.
func renderQuery(nodes []queryNode, snips []snippet, edges []db.CodeEdgesAmongRow, budget int, mode string) QueryResult {
	var b strings.Builder
	if mode == QueryDFS {
		b.WriteString("nodes (depth-first, in walk order):\n")
	} else {
		b.WriteString("nodes (best first):\n")
	}
	key := make(map[uuid.UUID]string, len(nodes))
	rank := make(map[uuid.UUID]int, len(nodes))
	for i, n := range nodes {
		b.WriteString(nodeLine(n.n))
		key[n.n.ID], rank[n.n.ID] = n.n.Key, i
	}
	res := QueryResult{Nodes: len(nodes), Snippets: len(snips)}
	if len(snips) > 0 {
		b.WriteString("source:\n")
		for _, sn := range snips {
			b.WriteString(sn.text)
		}
	}
	// Edges between the best nodes first.
	slices.SortFunc(edges, func(x, y db.CodeEdgesAmongRow) int {
		bx, by := max(rank[x.Src], rank[x.Dst]), max(rank[y.Src], rank[y.Dst])
		if bx != by {
			return bx - by
		}
		return strings.Compare(key[x.Src]+x.Kind+key[x.Dst], key[y.Src]+y.Kind+key[y.Dst])
	})
	header := false
	for _, e := range edges {
		if e.Kind == "contains" || e.Kind == "method" {
			continue
		}
		line := key[e.Src] + " -" + e.Kind + "-> " + key[e.Dst]
		if e.Provenance != ProvenanceExtracted {
			line += fmt.Sprintf(" (%s %d)", e.Provenance, e.Confidence)
		}
		line += "\n"
		if !header {
			line = "edges:\n" + line
		}
		if (b.Len()+len(line))/bytesPerToken > budget {
			res.Capped = true
			break
		}
		header = true
		b.WriteString(line)
		res.Edges++
	}
	res.Text = b.String()
	res.Tokens = (len(res.Text) + bytesPerToken - 1) / bytesPerToken
	return res
}

// stopWords are dropped from queries.
var stopWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`the and for are but not you all any can her was one our out has have had how its
		may new now old see two way who did does doing get got what when where which while why with from into that this
		these those then than them they there their about above after again against also because been before being below
		between both each few further here just more most only other over same should some such too under until very
		will would could shall find show list code function method class file files use used uses using make work works`) {
		stopWords[w] = true
	}
}

// queryTerms splits a query into lower-case search terms: identifier-like
// words of at least three characters (keeping _ . : / inside them), without
// stop words or repeats, at most maxQueryTerms.
func queryTerms(query string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_.:/", r)
	}) {
		f = strings.Trim(f, ".:/")
		if len([]rune(f)) < 3 || stopWords[f] || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
		if len(out) == maxQueryTerms {
			break
		}
	}
	return out
}

// stem strips a common English suffix so "labelled" finds label and
// "enforced" finds enforce; matching is by prefix and substring, so a
// stem shorter than the word is fine. Words under five letters are kept.
func stem(t string) string {
	if len(t) < 5 || strings.ContainsAny(t, "_.:/") {
		return t
	}
	for _, suf := range []string{"ing", "ed", "es", "s", "ly"} {
		if suf == "s" && strings.HasSuffix(t, "ss") {
			break // class, address
		}
		if r, ok := strings.CutSuffix(t, suf); ok && len(r) >= 4 {
			// A doubled final consonant (labell-ed, runn-ing) is undoubled.
			if n := len(r); r[n-1] == r[n-2] && !strings.ContainsRune("aeiou", rune(r[n-1])) && r[n-1] != 's' {
				r = r[:n-1]
			}
			return r
		}
	}
	return t
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }
