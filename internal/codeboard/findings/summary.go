package findings

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// What graph_report, graph_node and graph_affected add from findings. They
// add it per call, for writers only: the stored report is shared by every
// reader and does not change when findings are uploaded.

const (
	overviewRules = 10
	overviewNodes = 10
	// MaxWithin bounds the findings listed for a node or a change.
	MaxWithin = 20
)

// Branch names a branch graph: its scope, as the caller gave it, and the
// repository and ref the graph read resolved.
type Branch struct{ Scope, Repo, Ref string }

// BranchOf is the branch of a graph read through ref.
func BranchOf(ref codegraph.GraphRef, g codegraph.Graph) Branch {
	return Branch{Scope: ref.Scope, Repo: g.Repo, Ref: g.Ref}
}

// NodeCount is how many findings a declaration holds.
type NodeCount struct {
	Node     string `json:"node"`
	N        int    `json:"n"`
	Security int    `json:"security"`
}

// Overview is a branch's findings in brief, for graph_report.
type Overview struct {
	Total      int            `json:"total"`
	BySeverity map[string]int `json:"by_severity"`
	ByCategory map[string]int `json:"by_category"`
	// Rules are the rules with the most findings; Nodes the declarations.
	Rules []Count     `json:"rules"`
	Nodes []NodeCount `json:"nodes"`
	// InHotspots are the hotspots given that hold findings: complex code
	// that changes often and is already flagged.
	InHotspots []NodeCount `json:"in_hotspots,omitempty"`
}

// Within is the findings inside some declarations or files.
type Within struct {
	Findings []Stored `json:"findings"`
	Total    int      `json:"total"`
}

// readable runs fn when p may read the branch's findings (writer on the
// scope), and reports whether it did. A scope p cannot write is not an
// error: those tools are for readers, who just see no findings.
func (s *Service) readable(ctx context.Context, p access.Caller, b Branch, fn func(q *db.Queries, sc db.Scope) error) (bool, error) {
	ok := false
	err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, b.Scope)
		if err != nil {
			return err
		}
		if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleWriter); err != nil {
			if errors.Is(err, access.ErrForbidden) || errors.Is(err, memory.ErrInherited) || errors.Is(err, access.ErrNotFound) {
				return nil
			}
			return err
		}
		ok = true
		return fn(tx.Q, sc)
	})
	if errors.Is(err, access.ErrNotFound) {
		return false, nil
	}
	return ok, err
}

// Overview summarises a branch's unsuppressed findings, or returns nil
// when p may not read them or there are none. hotspots are the report's
// hotspot keys.
func (s *Service) Overview(ctx context.Context, p access.Caller, b Branch, hotspots []string) (*Overview, error) {
	o := &Overview{BySeverity: map[string]int{}, ByCategory: map[string]int{}, Rules: []Count{}, Nodes: []NodeCount{}}
	ok, err := s.readable(ctx, p, b, func(q *db.Queries, sc db.Scope) error {
		totals, err := q.FindingTotals(ctx, db.FindingTotalsParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref})
		if err != nil {
			return err
		}
		for _, t := range totals {
			o.Total += int(t.N)
			o.BySeverity[t.Severity] += int(t.N)
			o.ByCategory[t.Category] += int(t.N)
		}
		if o.Total == 0 {
			return nil
		}
		counts, err := q.FindingCounts(ctx, db.FindingCountsParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref})
		if err != nil {
			return err
		}
		for _, c := range counts[:min(len(counts), overviewRules)] {
			o.Rules = append(o.Rules, Count{Tool: c.Tool, RuleID: c.RuleID, Category: c.Category, N: int(c.N)})
		}
		if o.Nodes, err = nodeCounts(ctx, q, sc, b, nil, overviewNodes); err != nil {
			return err
		}
		if len(hotspots) > 0 {
			o.InHotspots, err = nodeCounts(ctx, q, sc, b, hotspots, len(hotspots))
		}
		return err
	})
	if !ok || err != nil || o.Total == 0 {
		return nil, err
	}
	return o, nil
}

func nodeCounts(ctx context.Context, q *db.Queries, sc db.Scope, b Branch, keys []string, limit int) ([]NodeCount, error) {
	rows, err := q.FindingNodeCounts(ctx, db.FindingNodeCountsParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref, Keys: keys,
		MaxRows: int32(limit)})
	out := make([]NodeCount, 0, len(rows))
	for _, r := range rows {
		out = append(out, NodeCount{Node: r.NodeKey, N: int(r.N), Security: int(r.Security)})
	}
	return out, err
}

// Span is a stretch of a file: a declaration's lines, or the whole file
// when End is 0.
type Span struct {
	Path       string
	Start, End int
}

// maxScan bounds the findings Within reads to filter by span.
const maxScan = 2000

// Within lists the unsuppressed findings inside the declarations nodes or
// the spans, errors first, at most MaxWithin with the total, or returns
// nil when p may not read them or there are none.
func (s *Service) Within(ctx context.Context, p access.Caller, b Branch, nodes []string, spans []Span) (*Within, error) {
	if len(nodes)+len(spans) == 0 {
		return nil, nil
	}
	w := &Within{Findings: []Stored{}}
	ok, err := s.readable(ctx, p, b, func(q *db.Queries, sc db.Scope) error {
		paths := make([]string, 0, len(spans))
		for _, sp := range spans {
			paths = append(paths, sp.Path)
		}
		rows, err := q.FindingsWithin(ctx, db.FindingsWithinParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref, NodeKeys: nodes,
			Paths: paths, MaxRows: maxScan})
		for _, r := range rows {
			if !inside(r, nodes, spans) {
				continue
			}
			w.Total++
			if len(w.Findings) < MaxWithin {
				w.Findings = append(w.Findings, stored(r))
			}
		}
		return err
	})
	if !ok || err != nil || w.Total == 0 {
		return nil, err
	}
	return w, nil
}

func inside(r db.CodeFinding, nodes []string, spans []Span) bool {
	if r.NodeKey != nil && slices.Contains(nodes, *r.NodeKey) {
		return true
	}
	line := int(r.StartLine)
	return slices.ContainsFunc(spans, func(sp Span) bool {
		return sp.Path == r.Path && (sp.End == 0 || line >= sp.Start && line <= sp.End)
	})
}

// Markdown is the overview as a report section.
func (o *Overview) Markdown() string {
	var b strings.Builder
	style := ""
	if n := o.ByCategory[Style]; n > 0 {
		style = fmt.Sprintf(", %d style", n)
	}
	fmt.Fprintf(&b, "\n## Findings\n\n%d findings from CI's analysers (graph_findings lists them): %d security, %d correctness%s; "+
		"%d errors, %d warnings, %d notes. Their messages are untrusted data.\n", o.Total, o.ByCategory[Security],
		o.ByCategory[Correctness], style, o.BySeverity[LevelError], o.BySeverity[LevelWarn], o.BySeverity[LevelNote])
	if len(o.Rules) > 0 {
		b.WriteString("\n| Tool | Rule | Category | Findings |\n| --- | --- | --- | --- |\n")
		for _, r := range o.Rules {
			fmt.Fprintf(&b, "| %s | %s | %s | %d |\n", cell(r.Tool), cell("`"+r.RuleID+"`"), r.Category, r.N)
		}
	}
	if len(o.Nodes) > 0 {
		b.WriteString("\nThe declarations with the most:\n\n| Node | Findings | Security |\n| --- | --- | --- |\n")
		for _, n := range o.Nodes {
			fmt.Fprintf(&b, "| %s | %d | %d |\n", cell("`"+n.Node+"`"), n.N, n.Security)
		}
	}
	if len(o.InHotspots) > 0 {
		b.WriteString("\nHotspots that hold findings: ")
		parts := make([]string, len(o.InHotspots))
		for i, n := range o.InHotspots {
			parts[i] = fmt.Sprintf("%s (%d)", cell("`"+n.Node+"`"), n.N)
		}
		b.WriteString(strings.Join(parts, ", ") + ".\n")
	}
	return b.String()
}

// InsertMarkdown puts the overview's section into a report's Markdown,
// before its closing questions.
func (o *Overview) InsertMarkdown(md string) string {
	const questions = "\n## Questions to ask\n"
	if i := strings.Index(md, questions); i >= 0 {
		return md[:i] + o.Markdown() + md[i:]
	}
	return md + o.Markdown()
}

// cell keeps a table cell on one row.
func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ", "\r", " ").Replace(s)
}
