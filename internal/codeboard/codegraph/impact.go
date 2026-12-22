package codegraph

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Change impact limits.
const (
	DefaultImpactDepth = 2
	MaxImpactDepth     = 4
	MaxImpactFiles     = 3000
	maxImpactSeeds     = 5000
	maxImpactNodes     = 5000
	impactListed       = 20
)

// ImpactInput describes a change: a head branch whose graph is compared
// with base, or the paths it touches.
type ImpactInput struct {
	Scope, Repo string
	// Base is the branch the change merges into (default main or master).
	Base string
	// Head is the change's branch. When its graph exists, the changed
	// declarations come from comparing it with base; otherwise Files are
	// used.
	Head string
	// Files are the changed paths, as a pull request lists them.
	Files []string
	Depth int
}

// ChangeImpact is what a change touches in base and what depends on it.
type ChangeImpact struct {
	Base Graph  `json:"base"`
	Head *Graph `json:"head,omitempty"`
	// Mode is "graph" when the head branch's graph was compared with
	// base, so only changed declarations count, or "files" when every
	// declaration in a changed file counts.
	Mode string `json:"mode"`
	// Files are the changed files base has nodes for; Unmatched counts
	// paths it has none for (new, deleted or not extracted).
	Files     []string `json:"files"`
	Unmatched int      `json:"unmatched_files,omitempty"`
	Changed   int      `json:"changed"`
	// ChangedTop lists the most-connected changed declarations.
	ChangedTop []NodeView `json:"changed_top"`
	// Dependents are declarations outside the changed files that depend on
	// a changed one, within Depth hops.
	Dependents     int          `json:"dependents"`
	DependentFiles []FileImpact `json:"dependent_files"`
	// TestFiles hold tests that depend on the change: the ones to run.
	TestFiles []string `json:"test_files"`
	// Tests are the dependent test cases (at most 200, nearest first),
	// looked for beyond Depth (testDepth), and TestRuns the commands that
	// run them. TestsCapped means the search for them stopped early.
	Tests       []TestCase        `json:"tests"`
	TestRuns    []TestRun         `json:"test_runs"`
	Communities []CommunityImpact `json:"communities"`
	// ChangesWith are files that usually change with a changed file
	// (co-change.md) but that the change leaves alone: "did you forget the
	// other side?".
	ChangesWith []ChangePartner `json:"changes_with"`
	// Documents are documents describing a changed file that the change
	// leaves alone (doc-history-links.md): "does it still say what the
	// code does?".
	Documents []DocLink `json:"documents"`
	// Groups are the endpoint flows the change touches, and the change sets
	// of its files with the members it leaves alone (groups.go).
	Groups []Group `json:"groups"`
	// Monitors are the alerts, recording rules and panels on metrics the
	// changed declarations record (monitors.go): what a change may set off
	// or silence.
	Monitors []Monitor `json:"monitors"`
	// Rules are the head's architecture rule violations the change
	// introduces and fixes, in graph mode when the head has rules: the
	// rule a pull request breaks is a better review comment than its
	// blast radius.
	Rules       *RulesDiff `json:"rules,omitempty"`
	Capped      bool       `json:"capped,omitempty"`
	TestsCapped bool       `json:"tests_capped,omitempty"`
	Summary     string     `json:"summary"`
}

// CommunityImpact counts a community's changed and dependent nodes.
type CommunityImpact struct {
	ID         int    `json:"id"`
	Label      string `json:"label"`
	Changed    int    `json:"changed"`
	Dependents int    `json:"dependents"`
}

// Impact reports what a change touches in base and what depends on it,
// along DependencyKinds backwards, as graphify's get_pr_impact does (which
// counts nodes and communities of the changed files only).
func (s *Service) Impact(ctx context.Context, p memory.Principal, in ImpactInput) (ChangeImpact, error) {
	var out ChangeImpact
	if len(in.Files) > MaxImpactFiles {
		return out, invalidf("at most %d files", MaxImpactFiles)
	}
	if strings.TrimSpace(in.Head) == "" && len(in.Files) == 0 {
		return out, invalidf("give the change's head branch, its files, or both")
	}
	depth := clamp(in.Depth, DefaultImpactDepth, MaxImpactDepth)
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		q := tx.Q
		var err error
		if out.Base, err = resolveGraph(ctx, q, GraphRef{Scope: in.Scope, Repo: in.Repo, Ref: strings.TrimSpace(in.Base)}); err != nil {
			return err
		}
		var seeds []db.CodeNode
		if head := strings.TrimSpace(in.Head); head != "" && head != out.Base.Ref {
			h, err := resolveGraph(ctx, q, GraphRef{Scope: in.Scope, Repo: out.Base.Repo, Ref: head})
			switch {
			case err == nil:
				out.Head, out.Mode = &h, "graph"
				if seeds, err = changedInBase(ctx, q, out.Base, h, &out); err != nil {
					return err
				}
				if out.Rules, err = rulesDiff(ctx, q, out.Base, h); err != nil {
					return err
				}
			case !errors.Is(err, memory.ErrNotFound):
				return err
			}
		}
		if out.Mode == "" {
			if len(in.Files) == 0 {
				return invalidf("no graph for %s; give the change's files", in.Head)
			}
			out.Mode = "files"
			if seeds, err = q.CodeNodesInFiles(ctx, db.CodeNodesInFilesParams{GraphID: out.Base.ID, Paths: cleanPaths(in.Files)}); err != nil {
				return err
			}
			matched := map[string]bool{}
			for _, n := range seeds {
				matched[n.FilePath] = true
			}
			for _, f := range cleanPaths(in.Files) {
				if matched[f] {
					out.Files = append(out.Files, f)
				} else {
					out.Unmatched++
				}
			}
		}
		if len(seeds) > maxImpactSeeds {
			seeds, out.Capped = seeds[:maxImpactSeeds], true
		}
		if err := dependents(ctx, q, out.Base, seeds, depth, &out); err != nil {
			return err
		}
		touched := map[string]bool{}
		for _, f := range append(cleanPaths(in.Files), out.Files...) {
			touched[f] = true
		}
		if out.ChangesWith, err = changePartners(ctx, q, out.Base.ID, out.Files, touched); err != nil {
			return err
		}
		if n := len(out.ChangesWith); n > 0 {
			out.Summary += fmt.Sprintf("; %d files that usually change with the changed ones are untouched", n)
		}
		if out.Documents, err = docLinks(ctx, q, out.Base.ID, out.Files, touched, false); err != nil {
			return err
		}
		if n := countDocuments(out.Documents); n > 0 {
			out.Summary += fmt.Sprintf("; %d documents describing changed files are untouched", n)
		}
		ids := make([]uuid.UUID, len(seeds))
		for i, s := range seeds {
			ids[i] = s.ID
		}
		if out.Groups, err = groupsOf(ctx, q, out.Base.ID, ids, out.Files, touched); err != nil {
			return err
		}
		if n := countKind(out.Groups, FlowKind); n > 0 {
			out.Summary += fmt.Sprintf("; touches %d endpoint flows", n)
		}
		if out.Monitors, err = monitorsOf(ctx, q, out.Base.ID, ids); err != nil {
			return err
		}
		if n := len(out.Monitors); n > 0 {
			out.Summary += fmt.Sprintf("; %d alerts, recording rules or panels watch metrics it records", n)
		}
		return nil
	})
	out.Files = nonNilSlice(out.Files)
	out.ChangedTop = nonNilSlice(out.ChangedTop)
	out.DependentFiles = nonNilSlice(out.DependentFiles)
	out.TestFiles = nonNilSlice(out.TestFiles)
	out.Tests = nonNilSlice(out.Tests)
	out.TestRuns = nonNilSlice(out.TestRuns)
	out.Communities = nonNilSlice(out.Communities)
	out.Groups = nonNilSlice(out.Groups)
	out.Monitors = nonNilSlice(out.Monitors)
	return out, err
}

func cleanPaths(files []string) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		f = strings.TrimPrefix(path.Clean(strings.TrimSpace(f)), "./")
		if f != "" && f != "." && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// changedInBase returns the base declarations a head branch changes:
// nodes it changes or removes, and the sources of edges it rewires. Added
// nodes have no dependents in base.
func changedInBase(ctx context.Context, q *db.Queries, base, head Graph, out *ChangeImpact) ([]db.CodeNode, error) {
	nodes, err := q.CodeNodeDiff(ctx, db.CodeNodeDiffParams{Base: base.ID, Head: head.ID, MaxRows: maxImpactSeeds})
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	files := map[string]bool{}
	for _, n := range nodes {
		if n.Kind == ChangePairKind || n.Kind == ChurnKind || n.Kind == DocLinkKind || isGroupKind(n.Kind) {
			continue // history or a group moved, not code
		}
		files[n.FilePath] = true
		if n.Change != "added" {
			keys[n.Key] = true
		}
	}
	edges, err := q.CodeEdgeDiff(ctx, db.CodeEdgeDiffParams{Base: base.ID, Head: head.ID, MaxRows: maxImpactSeeds})
	if err != nil {
		return nil, err
	}
	for _, e := range edges {
		if e.Rewired != nil && *e.Rewired {
			keys[e.Src] = true
			files[e.OriginPath] = true
		}
	}
	out.Capped = len(nodes) == maxImpactSeeds || len(edges) == maxImpactSeeds
	for f := range files {
		out.Files = append(out.Files, f)
	}
	slices.Sort(out.Files)
	list := make([]string, 0, len(keys))
	for k := range keys {
		list = append(list, k)
	}
	return q.CodeNodesByKeysFull(ctx, db.CodeNodesByKeysFullParams{GraphID: base.ID, Keys: list})
}

// dependents walks dependency edges backwards from seeds, level by level,
// and fills out's counts. Nodes in the changed files are part of the
// change, not its dependents.
func dependents(ctx context.Context, q *db.Queries, base Graph, seeds []db.CodeNode, depth int, out *ChangeImpact) error {
	changedFiles := map[string]bool{}
	for _, f := range out.Files {
		changedFiles[f] = true
	}
	seen := map[uuid.UUID]bool{}
	frontier := make([]uuid.UUID, 0, len(seeds))
	var decls []db.CodeNode
	for _, n := range seeds {
		seen[n.ID] = true
		frontier = append(frontier, n.ID)
		changedFiles[n.FilePath] = true
		if n.Kind != "file" && n.Kind != "package" {
			decls = append(decls, n)
		}
	}
	out.Changed = len(decls)
	slices.SortFunc(decls, func(a, b db.CodeNode) int {
		return cmp.Or(cmp.Compare(b.Degree, a.Degree), strings.Compare(a.Key, b.Key))
	})
	for _, n := range decls[:min(impactListed, len(decls))] {
		out.ChangedTop = append(out.ChangedTop, nodeView(n, true))
	}
	var reached []uuid.UUID
	for level := 0; level < depth && len(frontier) > 0; level++ {
		ids, err := q.CodeDependentIDs(ctx, db.CodeDependentIDsParams{GraphID: base.ID, Ids: frontier, Kinds: DependencyKinds})
		if err != nil {
			return err
		}
		frontier = frontier[:0]
		for _, id := range ids {
			if seen[id] {
				continue
			}
			if len(seen) >= maxImpactSeeds+maxImpactNodes {
				out.Capped = true
				break
			}
			seen[id] = true
			frontier = append(frontier, id)
			reached = append(reached, id)
		}
	}
	rows, err := q.CodeNodesByID(ctx, reached)
	if err != nil {
		return err
	}
	byFile := map[string]int{}
	tests := map[string]bool{}
	comm := map[int32]*CommunityImpact{}
	touch := func(n db.CodeNode, changed bool) {
		if n.Community == nil {
			return
		}
		c := comm[*n.Community]
		if c == nil {
			c = &CommunityImpact{ID: int(*n.Community)}
			comm[*n.Community] = c
		}
		if changed {
			c.Changed++
		} else {
			c.Dependents++
		}
	}
	for _, n := range decls {
		touch(n, true)
	}
	for _, n := range rows {
		if changedFiles[n.FilePath] || n.Kind == "file" || n.Kind == "package" {
			continue
		}
		out.Dependents++
		byFile[n.FilePath]++
		if isTest(n.Attrs) {
			tests[n.FilePath] = true
		}
		touch(n, false)
	}
	for f, c := range byFile {
		out.DependentFiles = append(out.DependentFiles, FileImpact{Path: f, Nodes: c})
	}
	slices.SortFunc(out.DependentFiles, func(a, b FileImpact) int {
		return cmp.Or(cmp.Compare(b.Nodes, a.Nodes), strings.Compare(a.Path, b.Path))
	})
	nfiles := len(out.DependentFiles)
	out.DependentFiles = out.DependentFiles[:min(impactListed, nfiles)]
	// Tests further out than depth, which the test files and cases
	// include: they are still the ones to run.
	seedIDs := make([]uuid.UUID, 0, len(seeds))
	for _, n := range seeds {
		seedIDs = append(seedIDs, n.ID)
	}
	deep, capped, err := reachTests(ctx, q, base.ID, seedIDs)
	if err != nil {
		return err
	}
	out.TestsCapped = capped
	for _, v := range deep {
		if !changedFiles[v.File] {
			tests[v.File] = true
		}
	}
	for f := range tests {
		out.TestFiles = append(out.TestFiles, f)
	}
	// The dependents' tests, and changed tests themselves (depth 0).
	views := make([]NodeView, 0, len(rows)+len(decls))
	for _, n := range rows {
		views = append(views, nodeView(n, true))
	}
	for _, n := range decls {
		v := nodeView(n, true)
		zero := 0
		v.Depth = &zero
		views = append(views, v)
	}
	out.Tests, out.TestRuns = affectedTests(withTests(views, deep))
	slices.Sort(out.TestFiles)
	ids := make([]int32, 0, len(comm))
	for id := range comm {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	if len(ids) > 0 {
		sums, err := communitySummaries(ctx, q, base.ID, ids, len(ids))
		if err != nil {
			return err
		}
		label := map[int]string{}
		for _, c := range sums {
			label[c.ID] = c.Label
		}
		for _, id := range ids {
			c := comm[id]
			c.Label = label[c.ID]
			out.Communities = append(out.Communities, *c)
		}
		slices.SortFunc(out.Communities, func(a, b CommunityImpact) int {
			return cmp.Or(cmp.Compare(b.Changed+b.Dependents, a.Changed+a.Dependents), cmp.Compare(a.ID, b.ID))
		})
	}
	out.Summary = fmt.Sprintf("%d changed declarations in %d files; %d dependents in %d other files within %d hops, %d of them in tests; %d communities touched",
		out.Changed, len(out.Files), out.Dependents, nfiles, depth, len(out.TestFiles), len(out.Communities))
	if r := out.Rules; r != nil && len(r.Introduced)+len(r.Fixed) > 0 {
		out.Summary += fmt.Sprintf("; architecture rules: %d violations introduced, %d fixed", len(r.Introduced), len(r.Fixed))
	}
	if out.Mode == "files" {
		out.Summary += " (by file: every declaration in a changed file counts; sync the branch for an exact diff)"
	}
	return nil
}
