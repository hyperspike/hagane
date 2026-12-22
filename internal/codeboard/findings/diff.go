package findings

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// What graph_diff adds from findings: those introduced and fixed between
// two branches, or on a branch since a commit. Writers only, as always.

const (
	// MaxDiffListed bounds each of the introduced and fixed lists.
	MaxDiffListed = 50
	// maxDiffRows bounds the rows a diff reads per branch or tool.
	maxDiffRows = 200_000
)

// DiffFinding is a finding a diff introduced or fixed.
type DiffFinding struct {
	Key       string `json:"key"`
	Tool      string `json:"tool"`
	RuleID    string `json:"rule_id"`
	Severity  string `json:"severity"`
	Category  string `json:"category"`
	Path      string `json:"path"`
	StartLine int    `json:"start_line,omitempty"`
	Node      string `json:"node,omitempty"`
	Message   string `json:"message,omitempty"`
	// Commit is the upload's commit that introduced or fixed it (a diff
	// since a commit).
	Commit string `json:"commit,omitempty"`
}

// NotCompared is a tool a diff could not compare, and why.
type NotCompared struct {
	Tool   string `json:"tool"`
	Reason string `json:"reason"`
}

// Diff is the findings introduced and fixed, most severe first, with
// totals. Suppressed findings are neither: a finding the tool now
// suppresses is not fixed, and one it suppresses is not introduced.
type Diff struct {
	Introduced      []DiffFinding `json:"introduced"`
	Fixed           []DiffFinding `json:"fixed"`
	IntroducedTotal int           `json:"introduced_total"`
	FixedTotal      int           `json:"fixed_total"`
	// Tools were compared; NotCompared were not.
	Tools       []string      `json:"tools"`
	NotCompared []NotCompared `json:"not_compared,omitempty"`
	// Incomplete means a branch or tool had more rows than a diff reads.
	Incomplete bool `json:"incomplete,omitempty"`
}

func (d *Diff) add(f DiffFinding, introduced bool) {
	list, total := &d.Fixed, &d.FixedTotal
	if introduced {
		list, total = &d.Introduced, &d.IntroducedTotal
	}
	*total++
	*list = append(*list, f)
}

// finish sorts each list, most severe first, and caps it.
func (d *Diff) finish() { d.finishAt(MaxDiffListed) }

func (d *Diff) finishAt(limit int) {
	for _, l := range []*[]DiffFinding{&d.Introduced, &d.Fixed} {
		slices.SortFunc(*l, func(a, b DiffFinding) int {
			if c := severityRank(a.Severity) - severityRank(b.Severity); c != 0 {
				return c
			}
			if a.Path != b.Path {
				return cmpString(a.Path, b.Path)
			}
			if a.StartLine != b.StartLine {
				return a.StartLine - b.StartLine
			}
			return cmpString(a.Key, b.Key)
		})
		*l = (*l)[:min(len(*l), limit)]
	}
	slices.Sort(d.Tools)
	slices.SortFunc(d.NotCompared, func(a, b NotCompared) int { return cmpString(a.Tool, b.Tool) })
}

func severityRank(s string) int {
	switch s {
	case LevelError:
		return 0
	case LevelWarn:
		return 1
	}
	return 2
}

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func diffFinding(r db.CodeFinding) DiffFinding {
	f := DiffFinding{Key: codegraph.FindingKey(r.Tool, r.Fingerprint), Tool: r.Tool, RuleID: r.RuleID, Severity: r.Severity,
		Category: r.Category, Path: r.Path, StartLine: int(r.StartLine), Message: r.Message}
	if r.NodeKey != nil {
		f.Node = *r.NodeKey
	}
	return f
}

// branchTools is the tools that uploaded to a branch: those with findings
// there, and those whose logged uploads found none.
func branchTools(ctx context.Context, q *db.Queries, sc db.Scope, b Branch, rows []db.CodeFinding) (map[string]bool, error) {
	tools := map[string]bool{}
	for _, r := range rows {
		tools[r.Tool] = true
	}
	ups, err := q.BranchFindingUploads(ctx, db.BranchFindingUploadsParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref})
	for _, u := range ups {
		tools[u.Tool] = true
	}
	return tools, err
}

// Branches compares two branches' findings, tool by tool, for the tools
// that uploaded to both. It returns nil when p may not read findings or
// neither branch has any.
func (s *Service) Branches(ctx context.Context, p memory.Principal, base, head Branch) (*Diff, error) {
	return s.branches(ctx, p, base, head, MaxDiffListed)
}

// BranchesAll is Branches without the cap on its lists, for a check that
// must see every introduced finding to filter them.
func (s *Service) BranchesAll(ctx context.Context, p memory.Principal, base, head Branch) (*Diff, error) {
	return s.branches(ctx, p, base, head, maxDiffRows)
}

func (s *Service) branches(ctx context.Context, p memory.Principal, base, head Branch, limit int) (*Diff, error) {
	d := &Diff{Introduced: []DiffFinding{}, Fixed: []DiffFinding{}, Tools: []string{}}
	ok, err := s.readable(ctx, p, head, func(q *db.Queries, sc db.Scope) error {
		read := func(b Branch) ([]db.CodeFinding, map[string]bool, error) {
			rows, err := q.BranchFindings(ctx, db.BranchFindingsParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref, MaxRows: maxDiffRows})
			if err != nil {
				return nil, nil, err
			}
			if len(rows) == maxDiffRows {
				d.Incomplete = true
			}
			tools, err := branchTools(ctx, q, sc, b, rows)
			return rows, tools, err
		}
		baseRows, baseTools, err := read(base)
		if err != nil {
			return err
		}
		headRows, headTools, err := read(head)
		if err != nil {
			return err
		}
		for t := range headTools {
			if baseTools[t] {
				d.Tools = append(d.Tools, t)
			} else {
				d.NotCompared = append(d.NotCompared, NotCompared{Tool: t, Reason: "no upload on " + base.Ref})
			}
		}
		for t := range baseTools {
			if !headTools[t] {
				d.NotCompared = append(d.NotCompared, NotCompared{Tool: t, Reason: "no upload on " + head.Ref})
			}
		}
		keys := func(rows []db.CodeFinding) map[string]bool {
			m := make(map[string]bool, len(rows))
			for _, r := range rows {
				m[codegraph.FindingKey(r.Tool, r.Fingerprint)] = true
			}
			return m
		}
		inBase, inHead := keys(baseRows), keys(headRows)
		for _, r := range headRows {
			if baseTools[r.Tool] && !r.Suppressed && !inBase[codegraph.FindingKey(r.Tool, r.Fingerprint)] {
				d.add(diffFinding(r), true)
			}
		}
		for _, r := range baseRows {
			if headTools[r.Tool] && !r.Suppressed && !inHead[codegraph.FindingKey(r.Tool, r.Fingerprint)] {
				d.add(diffFinding(r), false)
			}
		}
		return nil
	})
	if !ok || err != nil || len(d.Tools)+len(d.NotCompared) == 0 {
		return nil, err
	}
	d.finishAt(limit)
	return d, nil
}

// Since is a branch's findings introduced and fixed since a commit: for
// each tool, the changes logged by its uploads after its last upload at
// that commit or an earlier one the graph ingested, netted (a finding
// introduced and then fixed again is neither). graph is the branch's
// graph and sinceVersion the state version of the commit's ingest.
// It returns nil when p may not read findings or the branch has none.
func (s *Service) Since(ctx context.Context, p memory.Principal, b Branch, graph uuid.UUID, sinceVersion int64, since string) (*Diff, error) {
	d := &Diff{Introduced: []DiffFinding{}, Fixed: []DiffFinding{}, Tools: []string{}}
	ok, err := s.readable(ctx, p, b, func(q *db.Queries, sc db.Scope) error {
		ingests, err := q.CodeGraphCommitsAfter(ctx, db.CodeGraphCommitsAfterParams{GraphID: graph, After: 0})
		if err != nil {
			return err
		}
		before := map[string]bool{since: true}
		for _, in := range ingests {
			if in.StateVersion != nil && *in.StateVersion <= sinceVersion {
				before[in.CommitSha] = true
			}
		}
		ups, err := q.BranchFindingUploads(ctx, db.BranchFindingUploadsParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref})
		if err != nil {
			return err
		}
		rows, err := q.BranchFindings(ctx, db.BranchFindingsParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref, MaxRows: maxDiffRows})
		if err != nil {
			return err
		}
		tools, err := branchTools(ctx, q, sc, b, rows)
		if err != nil {
			return err
		}
		baseUpload := map[string]int64{}
		for _, u := range ups {
			if before[u.CommitSha] {
				baseUpload[u.Tool] = u.ID // the latest, as ups are oldest first
			}
		}
		for tool := range tools {
			id, ok := baseUpload[tool]
			if !ok {
				d.NotCompared = append(d.NotCompared, NotCompared{Tool: tool,
					Reason: fmt.Sprintf("no logged upload at %s or before it (history keeps the last %d uploads per tool)",
						shortCommit(since), keepUploads)})
				continue
			}
			d.Tools = append(d.Tools, tool)
			changes, err := q.FindingChangesAfter(ctx, db.FindingChangesAfterParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref,
				Tool: tool, After: id, MaxRows: maxDiffRows})
			if err != nil {
				return err
			}
			if len(changes) == maxDiffRows {
				d.Incomplete = true
			}
			net(d, changes)
		}
		return nil
	})
	if !ok || err != nil || len(d.Tools)+len(d.NotCompared) == 0 {
		return nil, err
	}
	d.finish()
	return d, nil
}

// net adds one tool's changes, oldest first, to d: a finding changed an
// odd number of times differs from the base, as its last change says.
func net(d *Diff, changes []db.FindingChangesAfterRow) {
	type state struct {
		n    int
		last db.FindingChangesAfterRow
	}
	by := map[string]*state{}
	var order []string
	for _, c := range changes {
		st, ok := by[c.Fingerprint]
		if !ok {
			st = &state{}
			by[c.Fingerprint] = st
			order = append(order, c.Fingerprint)
		}
		st.n++
		st.last = c
	}
	for _, fp := range order {
		st := by[fp]
		c := st.last
		if st.n%2 == 0 || c.Suppressed {
			continue
		}
		f := DiffFinding{Key: codegraph.FindingKey(c.Tool, c.Fingerprint), Tool: c.Tool, RuleID: c.RuleID, Severity: c.Severity,
			Category: c.Category, Path: c.Path, StartLine: int(c.StartLine), Message: c.Message, Commit: c.CommitSha}
		if c.NodeKey != nil {
			f.Node = *c.NodeKey
		}
		d.add(f, c.Change == Introduced)
	}
}

func shortCommit(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return c
}
