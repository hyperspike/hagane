package codegraph

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// A module diff (docs/roadmap/archify-gaps.md, section 5) is what a change
// does to the module graph rules are checked against: the modules it adds,
// removes or changes, the dependencies between modules it adds or removes,
// and the architecture rules it breaks or fixes. It is drawn as a diagram
// (export.DiffMermaid), and computed by one pure function from two module
// graphs, so the server (from two branches' graphs) and a client (from two
// extractions) draw the same picture of the same change.

// Module diff limits: past MaxDiagramModules a diagram stops being
// readable, so the least relevant modules are left out.
const (
	DefaultDiagramModules = 40
	MaxDiagramModules     = 150
	// diagramEdgesPerModule bounds the edges kept relative to the modules.
	diagramEdgesPerModule = 3
)

// Module and dependency statuses in a module diff.
const (
	DiffAdded     = "added"
	DiffRemoved   = "removed"
	DiffChanged   = "changed"
	DiffUnchanged = "unchanged"
)

// DiffModule is one module of a module diff.
type DiffModule struct {
	Key string `json:"key"`
	// Status is added, removed, changed (declarations in it were added,
	// removed or changed) or unchanged (shown because a changed
	// dependency or a rule's import chain reaches it).
	Status string `json:"status"`
	// External marks a dependency (a dep: key), not the repository's code.
	External bool `json:"external,omitempty"`
	// Added, Removed and Changed count the declarations the change adds,
	// removes or changes in the module's files.
	Added   int64 `json:"added,omitempty"`
	Removed int64 `json:"removed,omitempty"`
	Changed int64 `json:"changed,omitempty"`
}

// DiffDependency is one dependency between modules (From imports To).
type DiffDependency struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Status is added, removed or unchanged (shown as part of a rule's
	// import chain).
	Status string `json:"status"`
	// File and Line are the first import that makes the dependency: in the
	// head for added and unchanged ones, in the base for removed ones.
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`
	// Breaks and Fixes list the rules (by their text) whose violations,
	// introduced or fixed by the change, run through this dependency.
	Breaks []string `json:"breaks,omitempty"`
	Fixes  []string `json:"fixes,omitempty"`
}

// DiffViolation is a rule violation the change introduces or fixes.
type DiffViolation struct {
	Rule   string `json:"rule"`
	Line   int    `json:"line"`
	Reason string `json:"reason,omitempty"`
	RuleViolation
}

// ModuleDiffCounts are a module diff's totals, before any truncation.
type ModuleDiffCounts struct {
	ModulesAdded        int `json:"modules_added"`
	ModulesRemoved      int `json:"modules_removed"`
	ModulesChanged      int `json:"modules_changed"`
	DependenciesAdded   int `json:"dependencies_added"`
	DependenciesRemoved int `json:"dependencies_removed"`
	RulesBroken         int `json:"violations_introduced"`
	RulesFixed          int `json:"violations_fixed"`
	// OtherFiles counts changed files outside every module, such as
	// documents and configuration, which a module diagram does not draw.
	OtherFiles int `json:"other_files"`
}

// ModuleDiff is a change drawn at module level.
type ModuleDiff struct {
	Base   Graph            `json:"base"`
	Head   Graph            `json:"head"`
	Counts ModuleDiffCounts `json:"counts"`
	// Modules and Dependencies are what a diagram draws, sorted by key.
	Modules      []DiffModule     `json:"modules"`
	Dependencies []DiffDependency `json:"dependencies"`
	// Introduced and Fixed are the rule violations the change adds and
	// removes: the head's rules checked against both module graphs.
	Introduced []DiffViolation `json:"introduced"`
	Fixed      []DiffViolation `json:"fixed"`
	// Truncated is set when modules or dependencies were left out at the
	// limit; the counts are complete.
	Truncated bool `json:"truncated,omitempty"`
	// Warning is set when the graphs come from different extractor
	// versions, so some differences are the extractor's.
	Warning string `json:"warning,omitempty"`
}

// DiffModuleGraphs computes the module diff from base to head. changed
// lists the files with declaration changes (from Diff's Files, or an
// extraction's); rules are the head's, checked against both graphs as a
// baseline check does, so violations of the base only are fixed and those
// of the head only are introduced. Every file in changed marks its
// module changed, counts or not, so a pull request's paths can be passed
// for edits that change no declaration. maxModules bounds the modules kept
// (DefaultDiagramModules when zero). Imports from test code are left out,
// as rules leave them out by default.
func DiffModuleGraphs(base, head ModuleGraph, changed []FileDiff, rules []Rule, maxModules int) ModuleDiff {
	maxModules = clamp(maxModules, DefaultDiagramModules, MaxDiagramModules)
	bm, hm := moduleSet(base), moduleSet(head)
	be, he := dependencyPairs(base), dependencyPairs(head)
	var d ModuleDiff

	mods := map[string]*DiffModule{}
	module := func(k string) *DiffModule {
		if m := mods[k]; m != nil {
			return m
		}
		m := &DiffModule{Key: k, Status: DiffUnchanged, External: external(k)}
		switch {
		case hm[k] && !bm[k]:
			m.Status = DiffAdded
		case bm[k] && !hm[k]:
			m.Status = DiffRemoved
		}
		mods[k] = m
		return m
	}
	for _, f := range changed {
		k := moduleOfFile(f.File, head, base, hm, bm)
		if k == "" {
			d.Counts.OtherFiles++
			continue
		}
		m := module(k)
		m.Added += f.Added
		m.Removed += f.Removed
		m.Changed += f.Changed
		if m.Status == DiffUnchanged {
			m.Status = DiffChanged
		}
	}
	for k := range hm {
		if !bm[k] {
			module(k)
		}
	}
	for k := range bm {
		if !hm[k] {
			module(k)
		}
	}

	deps := map[[2]string]*DiffDependency{}
	dependency := func(p [2]string, status string, e importEdge) *DiffDependency {
		if x := deps[p]; x != nil {
			return x
		}
		x := &DiffDependency{From: p[0], To: p[1], Status: status, File: e.file, Line: e.line}
		deps[p] = x
		module(p[0])
		module(p[1])
		return x
	}
	for p, e := range he {
		if _, ok := be[p]; !ok {
			dependency(p, DiffAdded, e)
		}
	}
	for p, e := range be {
		if _, ok := he[p]; !ok {
			dependency(p, DiffRemoved, e)
		}
	}
	for _, x := range deps {
		if x.Status == DiffAdded {
			d.Counts.DependenciesAdded++
		} else {
			d.Counts.DependenciesRemoved++
		}
	}

	// Rules: every hop of an introduced or fixed violation's chain is drawn.
	d.Introduced, d.Fixed = RuleChanges(rules, base, head)
	for i, vs := range [][]DiffViolation{d.Introduced, d.Fixed} {
		for _, v := range vs {
			for _, h := range v.Path {
				p := [2]string{h.From, h.To}
				x := deps[p]
				if x == nil {
					x = dependency(p, DiffUnchanged, importEdge{file: h.File, line: h.Line})
				}
				if i == 1 {
					x.Fixes = appendOnce(x.Fixes, v.Rule)
				} else {
					x.Breaks = appendOnce(x.Breaks, v.Rule)
				}
			}
		}
	}
	d.Counts.RulesBroken, d.Counts.RulesFixed = len(d.Introduced), len(d.Fixed)

	for _, m := range mods {
		switch m.Status {
		case DiffAdded:
			d.Counts.ModulesAdded++
		case DiffRemoved:
			d.Counts.ModulesRemoved++
		case DiffChanged:
			d.Counts.ModulesChanged++
		}
	}
	d.Modules, d.Dependencies, d.Truncated = keepRelevant(mods, deps, maxModules)
	d.Introduced = nonNilSlice(d.Introduced)
	d.Fixed = nonNilSlice(d.Fixed)
	return d
}

// RuleChanges checks rules (the head's) against both module graphs, each
// the other's baseline, as graph_rules with baseline does: violations only
// the head has are introduced, those only the base has are fixed. Both
// are nil without rules.
func RuleChanges(rules []Rule, base, head ModuleGraph) (introduced, fixed []DiffViolation) {
	if len(rules) == 0 {
		return nil, nil
	}
	collect := func(results []RuleResult) []DiffViolation {
		var out []DiffViolation
		for _, r := range results {
			for _, v := range r.Violations {
				if !v.InBaseline {
					out = append(out, DiffViolation{Rule: r.Text, Line: r.Line, Reason: r.Reason, RuleViolation: v})
				}
			}
		}
		return out
	}
	return collect(CheckRules(rules, head, ViolationKeys(rules, base), 0)), collect(CheckRules(rules, base, ViolationKeys(rules, head), 0))
}

// RulesDiff is the rule violations a change introduces and fixes, for
// graph_diff and graph_impact.
type RulesDiff struct {
	Introduced []DiffViolation `json:"introduced"`
	Fixed      []DiffViolation `json:"fixed"`
}

// rulesDiff reads both graphs' module graphs and the head's rules, and
// compares them; nil when the head has no rules.
func rulesDiff(ctx context.Context, q *db.Queries, base, head Graph) (*RulesDiff, error) {
	rules, err := storedRules(ctx, q, head)
	if err != nil || len(rules) == 0 {
		return nil, err
	}
	bmg, err := moduleGraph(ctx, q, base)
	if err != nil {
		return nil, err
	}
	hmg, err := moduleGraph(ctx, q, head)
	if err != nil {
		return nil, err
	}
	in, fx := RuleChanges(rules, bmg, hmg)
	return &RulesDiff{Introduced: nonNilSlice(in), Fixed: nonNilSlice(fx)}, nil
}

// moduleSet is every module of g: its packages and every end of an import.
func moduleSet(g ModuleGraph) map[string]bool {
	s := make(map[string]bool, len(g.Modules))
	for _, m := range g.Modules {
		s[m] = true
	}
	for _, e := range g.Edges {
		s[e.From], s[e.To] = true, true
	}
	delete(s, "")
	return s
}

// dependencyPairs is g's dependencies between distinct modules, without
// test code, each with its first import (by file, then line).
func dependencyPairs(g ModuleGraph) map[[2]string]importEdge {
	out := map[[2]string]importEdge{}
	for _, e := range g.Edges {
		if e.Test || e.From == e.To || e.From == "" || e.To == "" {
			continue
		}
		p := [2]string{e.From, e.To}
		ie := importEdge{e.From, e.To, e.File, e.Line}
		if old, ok := out[p]; !ok || cmp.Or(strings.Compare(ie.file, old.file), cmp.Compare(ie.line, old.line)) < 0 {
			out[p] = ie
		}
	}
	return out
}

// moduleOfFile is the module a changed file belongs to: its package, or
// the file itself where it is a module; "" for a file that is neither.
func moduleOfFile(file string, head, base ModuleGraph, hm, bm map[string]bool) string {
	if u, ok := head.Units[file]; ok {
		return u
	}
	if u, ok := base.Units[file]; ok {
		return u
	}
	if hm[file] || bm[file] {
		return file
	}
	return ""
}

// keepRelevant sorts the diff's modules and dependencies by key and, past
// maxModules, keeps the most relevant: modules on a broken or fixed
// rule's chain, then added and removed ones, then changed ones by how
// much changed, then those shown only as a dependency's other end.
func keepRelevant(mods map[string]*DiffModule, deps map[[2]string]*DiffDependency, maxModules int) ([]DiffModule, []DiffDependency, bool) {
	ruled := map[string]bool{}
	for _, x := range deps {
		if len(x.Breaks)+len(x.Fixes) > 0 {
			ruled[x.From], ruled[x.To] = true, true
		}
	}
	rank := func(m *DiffModule) int {
		switch {
		case ruled[m.Key]:
			return 0
		case m.Status == DiffAdded || m.Status == DiffRemoved:
			return 1
		case m.Status == DiffChanged:
			return 2
		}
		return 3
	}
	all := make([]*DiffModule, 0, len(mods))
	for _, m := range mods {
		all = append(all, m)
	}
	slices.SortFunc(all, func(a, b *DiffModule) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(b.Added+b.Removed+b.Changed, a.Added+a.Removed+a.Changed),
			strings.Compare(a.Key, b.Key))
	})
	truncated := len(all) > maxModules
	if truncated {
		all = all[:maxModules]
	}
	kept := make(map[string]bool, len(all))
	out := make([]DiffModule, len(all))
	for i, m := range all {
		kept[m.Key], out[i] = true, *m
	}
	slices.SortFunc(out, func(a, b DiffModule) int { return strings.Compare(a.Key, b.Key) })

	var edges []DiffDependency
	for _, x := range deps {
		if kept[x.From] && kept[x.To] {
			edges = append(edges, *x)
		} else {
			truncated = true
		}
	}
	// Past the edge limit, rule chains and changed dependencies first.
	edgeRank := func(x DiffDependency) int {
		switch {
		case len(x.Breaks)+len(x.Fixes) > 0:
			return 0
		case x.Status != DiffUnchanged:
			return 1
		}
		return 2
	}
	slices.SortFunc(edges, func(a, b DiffDependency) int {
		return cmp.Or(cmp.Compare(edgeRank(a), edgeRank(b)), strings.Compare(a.From, b.From), strings.Compare(a.To, b.To))
	})
	if maxEdges := maxModules * diagramEdgesPerModule; len(edges) > maxEdges {
		edges, truncated = edges[:maxEdges], true
	}
	slices.SortFunc(edges, func(a, b DiffDependency) int {
		return cmp.Or(strings.Compare(a.From, b.From), strings.Compare(a.To, b.To))
	})
	return out, nonNilSlice(edges), truncated
}

func appendOnce(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

// ModuleDiff draws a branch (head) against the branch it merges into
// (base, default main or master) at module level: DiffModuleGraphs over
// both branches' module graphs, with the files Diff finds changed plus
// files, the paths a pull request names (body-only edits change no
// declaration, so the graph alone cannot see them).
func (s *Service) ModuleDiff(ctx context.Context, p memory.Principal, scope, repo, base, head string, files []string, maxModules int) (ModuleDiff, error) {
	head = strings.TrimSpace(head)
	if head == "" {
		return ModuleDiff{}, invalidf("head is required (the branch to compare)")
	}
	var d ModuleDiff
	err := postgres.WithActorReadTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		q := tx.Q
		hg, err := resolveGraph(ctx, q, GraphRef{Scope: scope, Repo: repo, Ref: head})
		if err != nil {
			return err
		}
		bg, err := resolveGraph(ctx, q, GraphRef{Scope: scope, Repo: hg.Repo, Ref: strings.TrimSpace(base)})
		if err != nil {
			return err
		}
		if bg.ID == hg.ID {
			return invalidf("base and head are the same graph (%s@%s)", hg.Repo, hg.Ref)
		}
		rows, err := q.CodeNodeDiffFiles(ctx, db.CodeNodeDiffFilesParams{Base: bg.ID, Head: hg.ID})
		if err != nil {
			return err
		}
		changed := make([]FileDiff, 0, len(rows)+len(files))
		seen := map[string]bool{}
		for _, r := range rows {
			seen[r.FilePath] = true
			changed = append(changed, FileDiff{File: r.FilePath, Added: r.Added, Removed: r.Removed, Changed: r.Changed})
		}
		for _, f := range files {
			if f = strings.TrimSpace(f); f != "" && !seen[f] {
				seen[f] = true
				changed = append(changed, FileDiff{File: f})
			}
		}
		bmg, err := moduleGraph(ctx, q, bg)
		if err != nil {
			return err
		}
		hmg, err := moduleGraph(ctx, q, hg)
		if err != nil {
			return err
		}
		rules, err := storedRules(ctx, q, hg)
		if err != nil {
			return err
		}
		d = DiffModuleGraphs(bmg, hmg, changed, rules, maxModules)
		d.Base, d.Head = bg, hg
		if bg.Extractor != hg.Extractor {
			d.Warning = "the graphs were extracted by different versions (" + bg.Extractor + " and " + hg.Extractor +
				"), so some differences come from the extractor; re-sync both branches for a clean diff"
		}
		return nil
	})
	return d, err
}

// FileDiffs counts, per file, the declarations added, removed or changed
// (kind or signature) from base to head, matched by key, as Diff does
// between two stored graphs: the changed files DiffModuleGraphs takes,
// from two extractions. A node counts under its head file, or its base
// file when removed. Sorted by file.
func FileDiffs(base, head []File) []FileDiff {
	type sig struct{ file, kind, signature string }
	index := func(files []File) map[string]sig {
		m := map[string]sig{}
		for _, f := range files {
			for _, n := range f.Nodes {
				m[n.Key] = sig{f.Path, n.Kind, n.Signature}
			}
		}
		return m
	}
	b, h := index(base), index(head)
	counts := map[string]*FileDiff{}
	at := func(file string) *FileDiff {
		if c := counts[file]; c != nil {
			return c
		}
		c := &FileDiff{File: file}
		counts[file] = c
		return c
	}
	for k, hn := range h {
		bn, ok := b[k]
		switch {
		case !ok:
			at(hn.file).Added++
		case bn.kind != hn.kind || bn.signature != hn.signature:
			at(hn.file).Changed++
		}
	}
	for k, bn := range b {
		if _, ok := h[k]; !ok {
			at(bn.file).Removed++
		}
	}
	out := make([]FileDiff, 0, len(counts))
	for _, c := range counts {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(x, y FileDiff) int { return strings.Compare(x.File, y.File) })
	return out
}
