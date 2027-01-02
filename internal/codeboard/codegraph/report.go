package codegraph

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Report sizes.
const (
	reportHubs        = 10
	reportCommunities = 10
	reportSurprises   = 10
	reportCycles      = 3
	// reportHotspots functions at least hotspotMinComplexity complex are
	// listed as hotspots (code-complexity.md).
	reportHotspots       = 20
	hotspotMinComplexity = 10
	// hotspotsPerFile: a file's functions share its change count, so one
	// busy file of complex functions would fill the list.
	hotspotsPerFile = 3
	// A community pair is a candidate for surprising connections only when
	// it has at most this many edges...
	maxSurprisePairEdges = 3
	// ...and at most this share of the edges the null model expects.
	maxSurpriseRatio = 0.5
	maxSurprisePairs = 40
)

// structuralKinds are left out of surprising connections. contains and
// method only say where a declaration is. imports join file and package
// nodes, which sit in whichever community their neighbours pull them
// into, and repeat what the importing declarations' own edges say.
// Similarity edges are heuristic and would crowd out real dependencies.
var structuralKinds = []string{"contains", "method", "imports", SimilarKind, ChangesWithKind, MemberKind, DocumentsKind, DocumentedInKind}

// Report is an overview of one graph for an agent starting work in a
// repository: what it holds, what everything flows through, how it
// clusters, which links between clusters are unexpected, and what to ask
// next. It is graphify's GRAPH_REPORT.md as a tool result.
type Report struct {
	Stats       Stats       `json:"stats"`
	Hubs        []NodeView  `json:"hubs"`
	Communities []Community `json:"communities"`
	Surprises   []Surprise  `json:"surprising_connections"`
	// ImportCycles counts the graph's import cycles; Cycles shows the
	// largest few (graph_cycles lists them all).
	ImportCycles int           `json:"import_cycles"`
	Cycles       []ImportCycle `json:"cycles"`
	// Rules summarises the architecture rules (graph_rules), when the
	// repository has any; Broken lists the violated and invalid ones, each
	// with at most one violation.
	Rules  *RuleSummary `json:"rules,omitempty"`
	Broken []RuleResult `json:"broken_rules,omitempty"`
	// Unmapped counts the modules no declared component holds (graph_rules
	// lists them), when the rules declare components.
	Unmapped int `json:"unmapped_modules,omitempty"`
	// ComponentSplits and CommunitySpreads compare the declared components
	// with the discovered communities (CompareComponents): components no
	// community holds half of, and communities several components share.
	ComponentSplits  []ComponentSplit  `json:"component_splits,omitempty"`
	CommunitySpreads []CommunitySpread `json:"community_spreads,omitempty"`
	// Resolution says, per language, what extraction could not resolve:
	// calls whose target is unknown, and declarations whose callers may be
	// incomplete. Languages with neither are left out.
	Resolution []LanguageResolution `json:"resolution,omitempty"`
	// Hotspots are complex functions in often changed files: the riskiest
	// code to change (docs/decisions/code-complexity.md). Empty when the
	// client sent no history.
	Hotspots  []Hotspot  `json:"hotspots,omitempty"`
	Questions []Question `json:"questions"`
	// Refreshing: this is the stored report of the graph's current state,
	// served while the graph worker refreshes its analytics, due again
	// without a new ingest (resolved dependency uses). Its hubs and
	// communities may change once it has.
	Refreshing bool `json:"refreshing,omitempty"`

	tag string // Tag
}

// LanguageResolution counts one language's unresolved calls.
type LanguageResolution struct {
	Language string `json:"language"`
	Files    int64  `json:"files"`
	// Calls are call edges from the language's code.
	Calls int64 `json:"calls"`
	// UnresolvedCalls are calls left without an edge: too ambiguous to
	// link, or (Go) made through a function value.
	UnresolvedCalls int64 `json:"unresolved_calls"`
	// UnlinkedDeclarations are declarations some unresolved call may run:
	// "no callers" on them is not proof.
	UnlinkedDeclarations int64 `json:"unlinked_declarations"`
	// UnresolvedImports are relative imports that matched no file
	// (AttrUnresolvedImports): their edges, and what flows through them,
	// are missing.
	UnresolvedImports int64 `json:"unresolved_imports"`
}

// Hotspot is a function or method that is complex and whose file changes
// often.
type Hotspot struct {
	Key       string `json:"key"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	File      string `json:"file"`
	Language  string `json:"language,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
	// Complexity and Nesting are the function's (NodeView); Commits is how
	// many of the history's counted commits changed its file, rounded down
	// to a power of two. Score is Complexity times Commits.
	Complexity int `json:"complexity"`
	Nesting    int `json:"nesting"`
	Commits    int `json:"file_commits"`
	Score      int `json:"score"`
}

func hotspotOf(h db.CodeHotspotsRow) Hotspot {
	return Hotspot{Key: h.Key, Kind: h.Kind, Name: h.Name, File: h.FilePath, Language: deref(h.Language),
		StartLine: intOf(h.StartLine), EndLine: intOf(h.EndLine), Complexity: int(h.Complexity), Nesting: int(h.Nesting),
		Commits: int(h.Commits), Score: int(h.Complexity) * int(h.Commits)}
}

// hotspotsAmong are the hotspots among keys, riskiest first: the report's
// rule, without its per-file limit.
func hotspotsAmong(ctx context.Context, q *db.Queries, graph uuid.UUID, keys []string) ([]Hotspot, error) {
	out := []Hotspot{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := q.CodeHotspots(ctx, db.CodeHotspotsParams{GraphID: graph, MinComplexity: hotspotMinComplexity, Keys: keys,
		MaxRows: reportHotspots})
	for _, h := range rows {
		out = append(out, hotspotOf(h))
	}
	return out, err
}

// Surprise is an edge between two communities that are otherwise barely
// connected.
type Surprise struct {
	Src        ReportNode `json:"src"`
	Dst        ReportNode `json:"dst"`
	Kind       string     `json:"edge_kind"`
	Provenance string     `json:"provenance"`
	Confidence int        `json:"confidence"`
	File       string     `json:"file"`
	Line       int        `json:"line,omitempty"`
	// PairEdges is how many edges join the two communities; Expected is
	// how many a random graph with the same degrees would have.
	PairEdges int64   `json:"pair_edges"`
	Expected  float64 `json:"expected"`
	Score     float64 `json:"score"`
	Why       string  `json:"why"`
}

// ReportNode names a node in a report.
type ReportNode struct {
	Key       string `json:"key"`
	Kind      string `json:"kind"`
	File      string `json:"file"`
	Community int    `json:"community"`
	Label     string `json:"community_label"`
}

// Question is a suggested next question, with the tool call that answers
// it.
type Question struct {
	Question string         `json:"question"`
	Tool     string         `json:"tool"`
	Args     map[string]any `json:"args"`
}

// GraphReport builds a graph's report. Communities, hubs and surprises are
// empty until the graph worker has processed the graph
// (Graph.AnalyticsPending).
//
// The graph worker stores each graph's report once its analytics are
// current (report_store.go); GraphReport returns that stored report while it
// was built from the graph's state, also while analytics are due again
// without a new ingest (Report.Refreshing), and otherwise builds one.
// Report.Tag says which.
func (s *Service) GraphReport(ctx context.Context, p access.Caller, ref GraphRef) (Graph, Report, error) {
	var r Report
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		sctx, sp := span(ctx, "graph.report_snapshot")
		row, err := q.CodeGraphReportSnapshot(sctx, db.CodeGraphReportSnapshotParams{GraphID: g.ID, Format: reportFormat})
		sp.End()
		switch {
		case err == nil:
			// A row that does not decode (it never should) is rebuilt.
			if json.Unmarshal(row.Report, &r) == nil {
				r.Refreshing = row.Refreshing
				r.tag = reportTag(g.ID, row.StateVersion, row.BuiltAt, row.Refreshing)
				return nil
			}
			r = Report{}
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		r, err = buildReport(ctx, q, g.ID)
		return err
	})
	return g, r, err
}

// reportFormat versions stored reports (code_graph_reports.format). Bump it
// with any change to what a report holds or how it is computed, so a stored
// report would differ from a fresh one: readers then ignore the stored
// reports, and the graph worker rebuilds them.
const reportFormat = 6 // 2: architecture rules; 3: resolution; 4: hotspots; 5: components against communities; 6: unresolved imports

// Tag identifies a stored report's contents, for an HTTP ETag: the same tag
// means the same report. It is empty for a report built per request (the
// graph's analytics are pending, or the worker has not stored it yet),
// which is not tagged because the graph can change under it without a new
// state version (similarity edges, resolved dependency uses).
func (r Report) Tag() string { return r.tag }

// reportTag differs for a refreshing report, whose body says so.
func reportTag(graph uuid.UUID, stateVersion int64, builtAt time.Time, refreshing bool) string {
	t := fmt.Sprintf("%s.%d.%d.%d", graph, reportFormat, stateVersion, builtAt.UnixMicro())
	if refreshing {
		t += ".refreshing"
	}
	return t
}

// buildReport builds graph's report from its nodes and edges.
func buildReport(ctx context.Context, q *db.Queries, graph uuid.UUID) (Report, error) {
	ctx, sp := span(ctx, "graph.report_build")
	defer sp.End()
	var r Report
	g := Graph{ID: graph}
	err := func() error {
		var err error
		if r.Stats, err = graphStats(ctx, q, g); err != nil {
			return err
		}
		// Fields that everything reads, test helpers and generated code (a
		// sqlc Queries struct) are plumbing, not what a newcomer should look
		// at first. Generated code can fill the top ranks, hence the margin.
		hubs, err := q.CodeHubs(ctx, db.CodeHubsParams{GraphID: g.ID, ExcludeKinds: []string{"file", "field", "enum_member", ChangePairKind, DocLinkKind, FlowKind, ChangeSetKind, ChurnKind, DependencyNodeKind},
			MaxRows: reportHubs * 10})
		if err != nil {
			return err
		}
		for _, n := range hubs {
			if len(r.Hubs) < reportHubs && !plumbing(n.Attrs) && !manifestNode(n.Attrs) {
				r.Hubs = append(r.Hubs, nodeView(n, true))
			}
		}
		if r.Communities, err = communitySummaries(ctx, q, g.ID, nil, reportCommunities); err != nil {
			return err
		}
		if r.Surprises, err = surprises(ctx, q, g, reportSurprises); err != nil {
			return err
		}
		cycles, err := importCycles(ctx, q, g)
		if err != nil {
			return err
		}
		r.ImportCycles, r.Cycles = len(cycles), cycles[:min(reportCycles, len(cycles))]
		if err := reportRules(ctx, q, g, &r); err != nil {
			return err
		}
		res, err := q.CodeResolutionByLanguage(ctx, g.ID)
		if err != nil {
			return err
		}
		for _, x := range res {
			if x.UnresolvedCalls > 0 || x.UnlinkedNodes > 0 || x.UnresolvedImports > 0 {
				r.Resolution = append(r.Resolution, LanguageResolution{Language: x.Language, Files: x.Files, Calls: x.Calls,
					UnresolvedCalls: x.UnresolvedCalls, UnlinkedDeclarations: x.UnlinkedNodes, UnresolvedImports: x.UnresolvedImports})
			}
		}
		hot, err := q.CodeHotspots(ctx, db.CodeHotspotsParams{GraphID: g.ID, MinComplexity: hotspotMinComplexity,
			MaxRows: reportHotspots * hotspotsPerFile * 5})
		if err != nil {
			return err
		}
		perFile := map[string]int{}
		for _, h := range hot {
			if len(r.Hotspots) == reportHotspots {
				break
			}
			if perFile[h.FilePath]++; perFile[h.FilePath] > hotspotsPerFile {
				continue
			}
			r.Hotspots = append(r.Hotspots, hotspotOf(h))
		}
		r.Questions = questions(r)
		return nil
	}()
	r.Hubs = nonNilSlice(r.Hubs)
	r.Communities = nonNilSlice(r.Communities)
	r.Surprises = nonNilSlice(r.Surprises)
	r.Cycles = nonNilSlice(r.Cycles)
	r.Questions = nonNilSlice(r.Questions)
	return r, err
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// pairKey is an unordered pair of communities, lower first.
type pairKey struct{ a, b int32 }

// surprises finds edges between community pairs that have few edges and far
// fewer than a configuration-model graph with the same degrees would
// expect, then ranks those edges by how unexpected the pair is, how sure
// the edge is and how far apart its ends are in the tree. Test code is
// left out: tests reach across the whole code base by design.
func surprises(ctx context.Context, q *db.Queries, g Graph, limit int) ([]Surprise, error) {
	strengths, err := q.CodeCommunityStrengths(ctx, g.ID)
	if err != nil || len(strengths) < 2 {
		return nil, err
	}
	k := map[int32]float64{}
	total := 0.0
	for _, s := range strengths {
		k[s.Community] = float64(s.Strength)
		total += float64(s.Strength)
	}
	pairs, err := q.CodeCommunityPairs(ctx, db.CodeCommunityPairsParams{GraphID: g.ID, ExcludeKinds: structuralKinds})
	if err != nil {
		return nil, err
	}
	type cand struct {
		pairKey
		n        int64
		expected float64
	}
	var cands []cand
	for _, p := range pairs {
		exp := k[p.A] * k[p.B] / total
		if p.Edges <= maxSurprisePairEdges && float64(p.Edges) <= maxSurpriseRatio*exp {
			cands = append(cands, cand{pairKey{p.A, p.B}, p.Edges, exp})
		}
	}
	slices.SortFunc(cands, func(x, y cand) int {
		return cmp.Or(cmp.Compare(y.expected/float64(y.n), x.expected/float64(x.n)), cmp.Compare(x.a, y.a), cmp.Compare(x.b, y.b))
	})
	if len(cands) > maxSurprisePairs {
		cands = cands[:maxSurprisePairs]
	}
	if len(cands) == 0 {
		return nil, nil
	}
	as, bs := make([]int32, len(cands)), make([]int32, len(cands))
	byPair := map[pairKey]cand{}
	for i, c := range cands {
		as[i], bs[i] = c.a, c.b
		byPair[c.pairKey] = c
	}
	edges, err := q.CodeEdgesBetweenCommunities(ctx, db.CodeEdgesBetweenCommunitiesParams{GraphID: g.ID,
		PairA: as, PairB: bs, ExcludeKinds: structuralKinds, MaxRows: int32(maxSurprisePairs * maxSurprisePairEdges * 2)})
	if err != nil {
		return nil, err
	}
	ids := map[int32]bool{}
	var out []Surprise
	for _, e := range edges {
		if plumbing(e.CodeNode.Attrs) || plumbing(e.CodeNode_2.Attrs) || e.CodeNode.Community == nil || e.CodeNode_2.Community == nil {
			continue
		}
		ca, cb := *e.CodeNode.Community, *e.CodeNode_2.Community
		c := byPair[pairKey{min(ca, cb), max(ca, cb)}]
		sp := Surprise{
			Src:  ReportNode{Key: e.CodeNode.Key, Kind: e.CodeNode.Kind, File: e.CodeNode.FilePath, Community: int(ca)},
			Dst:  ReportNode{Key: e.CodeNode_2.Key, Kind: e.CodeNode_2.Kind, File: e.CodeNode_2.FilePath, Community: int(cb)},
			Kind: e.Kind, Provenance: e.Provenance, Confidence: int(e.Confidence), File: e.OriginPath, Line: intOf(e.Line),
			PairEdges: c.n, Expected: math.Round(c.expected*10) / 10,
		}
		sp.Score = surpriseScore(c.expected, c.n, sp.Confidence, sp.Src.File, sp.Dst.File)
		out = append(out, sp)
		ids[ca], ids[cb] = true, true
	}
	slices.SortFunc(out, func(x, y Surprise) int {
		return cmp.Or(cmp.Compare(y.Score, x.Score), strings.Compare(x.Src.Key, y.Src.Key), strings.Compare(x.Dst.Key, y.Dst.Key))
	})
	// One edge per community pair keeps the list varied.
	seen := map[pairKey]bool{}
	out = slices.DeleteFunc(out, func(s Surprise) bool {
		p := pairKey{int32(min(s.Src.Community, s.Dst.Community)), int32(max(s.Src.Community, s.Dst.Community))} // #nosec G115 -- both communities were read from int32 columns (ca, cb above)
		dup := seen[p]
		seen[p] = true
		return dup
	})
	if len(out) > limit {
		out = out[:limit]
	}
	var only []int32
	for id := range ids {
		only = append(only, id)
	}
	slices.Sort(only)
	labels, err := communitySummaries(ctx, q, g.ID, only, len(only))
	if err != nil {
		return nil, err
	}
	label := map[int]string{}
	for _, c := range labels {
		label[c.ID] = c.Label
	}
	for i := range out {
		s := &out[i]
		s.Src.Label, s.Dst.Label = label[s.Src.Community], label[s.Dst.Community]
		s.Score = math.Round(s.Score*100) / 100
		s.Why = fmt.Sprintf("%s and %s are joined by %d edge(s) where about %.0f would be expected for communities this size",
			quoteLabel(s.Src.Label, s.Src.Community), quoteLabel(s.Dst.Label, s.Dst.Community), s.PairEdges, s.Expected)
	}
	return out, nil
}

// surpriseScore ranks an edge between two communities: the log of how far
// below expectation their link count is, scaled by the edge's confidence
// and raised by the tree distance between its files (0 for the same
// directory, 1 for different top-level directories).
func surpriseScore(expected float64, n int64, confidence int, srcFile, dstFile string) float64 {
	if n <= 0 {
		return 0
	}
	return math.Log1p(expected/float64(n)) * float64(confidence) / 100 * (1 + treeDistance(srcFile, dstFile))
}

// treeDistance is the share of directory levels two files do not share,
// in [0, 1].
func treeDistance(a, b string) float64 {
	da, db := dirParts(a), dirParts(b)
	n := max(len(da), len(db))
	if n == 0 {
		return 0
	}
	common := 0
	for common < len(da) && common < len(db) && da[common] == db[common] {
		common++
	}
	return float64(n-common) / float64(n)
}

func dirParts(file string) []string {
	d := path.Dir(file)
	if d == "." || d == "/" {
		return nil
	}
	return strings.Split(d, "/")
}

func isTest(attrs []byte) bool { t, _ := testOrGenerated(attrs); return t }

// testOrGenerated reads the extractor's test and generated marks.
func testOrGenerated(attrs []byte) (test, generated bool) {
	if len(attrs) == 0 {
		return false, false
	}
	var a struct {
		Test      bool `json:"test"`
		Generated bool `json:"generated"`
	}
	if json.Unmarshal(attrs, &a) != nil {
		return false, false
	}
	return a.Test, a.Generated
}

// plumbing is test or generated code: real, but not where a newcomer starts
// or a surprising link lives.
func plumbing(attrs []byte) bool {
	t, g := testOrGenerated(attrs)
	return t || g
}

func quoteLabel(label string, id int) string {
	if label == "" {
		return fmt.Sprintf("community %d", id)
	}
	return fmt.Sprintf("community %d (%s)", id, label)
}

// reportRules adds the rules summary and the broken rules to r.
func reportRules(ctx context.Context, q *db.Queries, g Graph, r *Report) error {
	rules, err := storedRules(ctx, q, g)
	if err != nil || len(rules) == 0 {
		return err
	}
	mg, err := moduleGraph(ctx, q, g)
	if err != nil {
		return err
	}
	res := CheckRules(rules, mg, nil, 1)
	sum := Summarize(res)
	r.Rules = &sum
	r.Unmapped = len(Unmapped(rules, mg))
	for _, x := range res {
		if x.Status != RuleHolds {
			r.Broken = append(r.Broken, x)
		}
	}
	if !slices.ContainsFunc(rules, func(x Rule) bool { return x.Kind == RuleComponent }) {
		return nil
	}
	rows, err := q.CodeFileCommunities(ctx, g.ID)
	if err != nil {
		return err
	}
	files := make([]FileCommunity, len(rows))
	for i, x := range rows {
		files[i] = FileCommunity{File: x.FilePath, Community: int(x.Community), Nodes: x.Nodes}
	}
	r.ComponentSplits, r.CommunitySpreads = CompareComponents(rules, mg, files)
	label := map[int]string{}
	for _, c := range r.Communities {
		label[c.ID] = c.Label
	}
	for i := range r.CommunitySpreads {
		r.CommunitySpreads[i].Label = label[r.CommunitySpreads[i].Community]
	}
	return nil
}

// questions suggests what to ask next, each with the call that answers it.
func questions(r Report) []Question {
	var out []Question
	if len(r.Broken) > 0 {
		out = append(out, Question{Question: fmt.Sprintf("Which imports break %s, and which should go?", r.Broken[0].Text),
			Tool: "graph_rules", Args: map[string]any{}})
	}
	for _, h := range r.Hubs[:min(3, len(r.Hubs))] {
		out = append(out, Question{Question: fmt.Sprintf("What depends on %s, and what would a change to it break?", h.Key),
			Tool: "graph_affected", Args: map[string]any{"node": h.Key}})
	}
	for _, c := range r.Communities[:min(2, len(r.Communities))] {
		out = append(out, Question{Question: fmt.Sprintf("What is in community %d (%s), and what does it connect to?", c.ID, c.Label),
			Tool: "graph_community", Args: map[string]any{"community": c.ID}})
	}
	if len(r.Cycles) > 0 {
		c := r.Cycles[0]
		out = append(out, Question{Question: fmt.Sprintf("How do %s import each other, and which import should go?", strings.Join(c.Members[:min(3, len(c.Members))], ", ")),
			Tool: "graph_cycles", Args: map[string]any{}})
	}
	for _, s := range r.Surprises[:min(3, len(r.Surprises))] {
		out = append(out, Question{Question: fmt.Sprintf("Why does %s %s %s?", s.Src.Key, verb(s.Kind), s.Dst.Key),
			Tool: "graph_node", Args: map[string]any{"node": s.Src.Key}})
	}
	return out
}

func verb(kind string) string {
	switch kind {
	case "calls":
		return "call"
	case "imports":
		return "import"
	case "inherits":
		return "inherit from"
	case "implements":
		return "implement"
	case "embeds":
		return "embed"
	}
	return "use"
}

// Markdown renders a report like graphify's GRAPH_REPORT.md.
func (r Report) Markdown(g Graph) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Graph report: %s@%s\n\n", mdCell(g.Repo), mdCell(g.Ref))
	if g.HeadCommit != "" {
		fmt.Fprintf(&b, "Commit `%s`, extractor `%s`.", shortSHA(g.HeadCommit), g.Extractor)
	}
	if g.AnalyticsPending {
		b.WriteString(" Analytics are still being computed; hubs and communities may be missing or stale.")
	}
	b.WriteString("\n\n## Size\n\n")
	nodes, edges := int64(0), int64(0)
	for _, n := range r.Stats.Nodes {
		nodes += n
	}
	for _, e := range r.Stats.Edges {
		edges += e.Edges
	}
	fmt.Fprintf(&b, "%d files, %d nodes, %d edges.\n\n", r.Stats.Files, nodes, edges)
	kinds := make([]string, 0, len(r.Stats.Nodes))
	for k := range r.Stats.Nodes {
		kinds = append(kinds, k)
	}
	slices.SortFunc(kinds, func(x, y string) int {
		return cmp.Or(cmp.Compare(r.Stats.Nodes[y], r.Stats.Nodes[x]), strings.Compare(x, y))
	})
	b.WriteString("| Node kind | Count |\n| --- | --- |\n")
	for _, k := range kinds {
		fmt.Fprintf(&b, "| %s | %d |\n", k, r.Stats.Nodes[k])
	}
	if r.Rules != nil {
		fmt.Fprintf(&b, "\n## Architecture rules\n\n%d rules: %d hold, %d violated, %d invalid.", r.Rules.Rules, r.Rules.Holds, r.Rules.Violated, r.Rules.Invalid)
		if r.Unmapped > 0 {
			noun := "modules belong"
			if r.Unmapped == 1 {
				noun = "module belongs"
			}
			fmt.Fprintf(&b, " %d %s to no declared component (graph_rules lists them).", r.Unmapped, noun)
		}
		b.WriteString("\n")
		if len(r.Broken) > 0 {
			b.WriteString("\n")
		}
		for _, x := range r.Broken {
			fmt.Fprintf(&b, "- line %d %s: %s", x.Line, mdCode(x.Text), x.Status)
			switch {
			case x.Error != "":
				fmt.Fprintf(&b, " (%s)", mdCell(x.Error))
			case len(x.Violations) > 0 && len(x.Violations[0].Path) == 0:
				fmt.Fprintf(&b, ", %d in all, e.g. %s", x.Total, mdCell(x.Violations[0].Why))
			case len(x.Violations) > 0:
				v := x.Violations[0]
				hops := make([]string, 0, len(v.Path)+1)
				for _, h := range v.Path {
					hops = append(hops, mdCode(h.From))
				}
				if len(v.Path) > 0 {
					hops = append(hops, mdCode(v.Path[len(v.Path)-1].To))
				}
				fmt.Fprintf(&b, ", %d in all, e.g. %s", x.Total, strings.Join(hops, " → "))
			}
			if x.Reason != "" {
				fmt.Fprintf(&b, ". %s", mdCell(x.Reason))
			}
			b.WriteString("\n")
		}
		if len(r.ComponentSplits)+len(r.CommunitySpreads) > 0 {
			b.WriteString("\nDeclared components against discovered communities:\n\n")
		}
		for _, s := range r.ComponentSplits {
			fmt.Fprintf(&b, "- component %s is split across %d communities; the largest, %d, holds %.0f%% of its %d nodes.\n",
				mdCode(s.Component), s.Communities, s.Top, s.TopShare*100, s.Nodes)
		}
		for _, s := range r.CommunitySpreads {
			parts := make([]string, len(s.Components))
			for i, c := range s.Components {
				parts[i] = fmt.Sprintf("%s %.0f%%", mdCode(c.Component), c.Share*100)
			}
			fmt.Fprintf(&b, "- %s spans components: %s.\n", mdCell(quoteLabel(s.Label, s.Community)), strings.Join(parts, ", "))
		}
	}
	if len(r.Hubs) > 0 {
		b.WriteString("\n## Hubs\n\nThe most-connected declarations:\n\n| Node | Kind | Degree |\n| --- | --- | --- |\n")
		for _, h := range r.Hubs {
			fmt.Fprintf(&b, "| %s | %s | %d |\n", mdCell(mdCode(h.Key)), h.Kind, h.Degree)
		}
	}
	if len(r.Hotspots) > 0 {
		b.WriteString("\n## Hotspots\n\nComplex functions in files that change often: the riskiest code to change. File commits are " +
			"rounded down to a power of two.\n\n| Function | File | Complexity | Nesting | File commits | Score |\n| --- | --- | --- | --- | --- | --- |\n")
		for _, h := range r.Hotspots {
			fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d |\n", mdCell(mdCode(h.Key)), mdCell(mdCode(h.File)), h.Complexity, h.Nesting,
				h.Commits, h.Score)
		}
	}
	if len(r.Communities) > 0 {
		b.WriteString("\n## Communities\n\n| # | Label | Nodes | Files |\n| --- | --- | --- | --- |\n")
		for _, c := range r.Communities {
			fmt.Fprintf(&b, "| %d | %s | %d | %d |\n", c.ID, mdCell(c.Label), c.Size, c.Files)
		}
	}
	if len(r.Surprises) > 0 {
		b.WriteString("\n## Surprising connections\n\n")
		for _, s := range r.Surprises {
			fmt.Fprintf(&b, "- %s %s %s (%s, %d): %s.\n", mdCode(s.Src.Key), s.Kind, mdCode(s.Dst.Key), s.Provenance, s.Confidence, mdCell(s.Why))
		}
	}
	if r.ImportCycles > 0 {
		fmt.Fprintf(&b, "\n## Import cycles\n\n%d in all; the largest:\n\n", r.ImportCycles)
		for _, c := range r.Cycles {
			hops := make([]string, 0, len(c.Path))
			for _, h := range c.Path {
				hops = append(hops, mdCode(h.From))
			}
			if len(c.Path) > 0 {
				hops = append(hops, mdCode(c.Path[0].From))
			}
			fmt.Fprintf(&b, "- %d modules: %s\n", c.Size, strings.Join(hops, " → "))
		}
	}
	if len(r.Resolution) > 0 {
		b.WriteString("\n## What the graph cannot see\n\nCalls the extractor could not link to one target (too many declarations share " +
			"the name, or, in Go, a call through a function value). A declaration they may call can have callers the graph does not show. " +
			"Unresolved imports are relative imports that match no file: the graph has no edge for them.\n\n" +
			"| Language | Files | Call edges | Unresolved calls | Declarations with unlinked calls | Unresolved imports |\n| --- | --- | --- | --- | --- | --- |\n")
		for _, x := range r.Resolution {
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d |\n", mdCell(x.Language), x.Files, x.Calls, x.UnresolvedCalls, x.UnlinkedDeclarations,
				x.UnresolvedImports)
		}
	}
	if len(r.Questions) > 0 {
		b.WriteString("\n## Questions to ask\n\n")
		for _, q := range r.Questions {
			args, _ := json.Marshal(q.Args)
			fmt.Fprintf(&b, "- %s %s\n", mdCell(q.Question), mdCode(q.Tool+" "+string(args)))
		}
	}
	return b.String()
}

func mdCell(s string) string { return strings.NewReplacer("|", `\|`, "\n", " ").Replace(s) }

// mdCode puts untrusted text in a code span it cannot close.
func mdCode(s string) string {
	return "`" + strings.NewReplacer("`", "'", "\n", " ").Replace(s) + "`"
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
