package codegraph

import (
	"context"
	"path"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// The decision record graph (docs/decisions/decision-record-graph.md): a
// repository's decision records and the references between them, from the
// code graph, with the memory imported from each
// (decision-record-memories.md).

// MaxDecisionRecords bounds the records one DecisionGraph returns.
const MaxDecisionRecords = 1000

// DecisionRecord is one record of the graph.
type DecisionRecord struct {
	Path  string `json:"path"`
	Title string `json:"title"`
	// Status is the record's own: accepted, proposed, superseded,
	// rejected, deprecated, or other when its Status line says something
	// else, or "" without one. StatusText is the line itself.
	Status     string `json:"status"`
	StatusText string `json:"status_text,omitempty"`
	// MemoryID, Trust and MemoryStatus describe the memory imported from
	// the record, when there is one the caller can see.
	MemoryID     *uuid.UUID `json:"memory_id,omitempty"`
	Trust        string     `json:"trust,omitempty"`
	MemoryStatus string     `json:"memory_status,omitempty"`
}

// DecisionLink is a directed edge: From cites To ("references"), or From
// is superseded by To ("superseded_by").
type DecisionLink struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Kind       string `json:"kind"`
	Confidence int    `json:"confidence"`
	Mentions   int    `json:"mentions,omitempty"`
}

// DecisionGraph is a repository's records and their links.
type DecisionGraph struct {
	Records   []DecisionRecord `json:"records"`
	Links     []DecisionLink   `json:"links"`
	Truncated bool             `json:"truncated,omitempty"`
}

var (
	statusWord       = regexp.MustCompile(`(?i)^status\s*:\s*\**\s*([a-z]+)`)
	statusSuperseded = regexp.MustCompile(`(?i)^status\s*:\s*\**\s*superseded\s+by\b(.*)`)
	recordTarget     = regexp.MustCompile("(?:\\]\\(|`|\\s|^)([A-Za-z0-9._][A-Za-z0-9._/-]*\\.md)\\b")
	decisionHeading  = regexp.MustCompile(`(?i)^decision\s*(record)?\s*[:\-–—]\s*`)
)

// recordStatus classifies a record's Status line (the start of the file
// node's summary).
func recordStatus(summary string) (status, text string) {
	line, _, _ := strings.Cut(strings.TrimSpace(summary), "\n")
	m := statusWord.FindStringSubmatch(line)
	if m == nil {
		return "", ""
	}
	text = line
	if len(text) > 300 {
		text = text[:300]
	}
	switch w := strings.ToLower(m[1]); w {
	case "accepted", "proposed", "superseded", "rejected", "deprecated":
		return w, text
	case "approved", "adopted", "built", "implemented", "done":
		return "accepted", text
	case "draft", "open":
		return "proposed", text
	}
	return "other", text
}

// supersededTarget is the record a "Status: superseded by X.md" line
// names, relative to the record's directory, or "".
func supersededTarget(file, summary string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(summary), "\n")
	m := statusSuperseded.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	t := recordTarget.FindStringSubmatch(m[1])
	if t == nil || strings.Contains(t[1], "://") {
		return ""
	}
	target, _, _ := strings.Cut(t[1], "#")
	p := path.Join(path.Dir(file), target)
	if strings.HasPrefix(target, "/") {
		p = path.Clean(strings.TrimPrefix(target, "/"))
	}
	if p == file || strings.HasPrefix(p, "../") {
		return ""
	}
	return p
}

// DecisionGraph returns ref's decision records and the links between
// them, as p sees them.
func (s *Service) DecisionGraph(ctx context.Context, p memory.Principal, ref GraphRef) (Graph, DecisionGraph, error) {
	var out DecisionGraph
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		rows, err := q.DecisionRecordNodes(ctx, db.DecisionRecordNodesParams{GraphID: g.ID, MaxRows: MaxDecisionRecords + 1})
		if err != nil {
			return err
		}
		if len(rows) > MaxDecisionRecords {
			rows, out.Truncated = rows[:MaxDecisionRecords], true
		}
		paths := make([]string, 0, len(rows))
		known := map[string]bool{}
		out.Records = make([]DecisionRecord, 0, len(rows))
		for _, r := range rows {
			title := strings.TrimSpace(decisionHeading.ReplaceAllString(r.Heading, ""))
			if title == "" {
				title = strings.TrimSuffix(path.Base(r.Path), path.Ext(r.Path))
			}
			st, text := recordStatus(r.Summary)
			out.Records = append(out.Records, DecisionRecord{Path: r.Path, Title: title, Status: st, StatusText: text,
				MemoryID: r.MemoryID, Trust: r.Trust, MemoryStatus: r.MemoryStatus})
			paths = append(paths, r.Path)
			known[r.Path] = true
		}
		out.Links = []DecisionLink{}
		for i, r := range rows {
			if t := supersededTarget(r.Path, r.Summary); t != "" && known[t] {
				out.Links = append(out.Links, DecisionLink{From: out.Records[i].Path, To: t, Kind: "superseded_by", Confidence: 100})
			}
		}
		if len(paths) == 0 {
			return nil
		}
		edges, err := q.DecisionRecordEdges(ctx, db.DecisionRecordEdgesParams{GraphID: g.ID, Paths: paths})
		if err != nil {
			return err
		}
		for _, e := range edges {
			out.Links = append(out.Links, DecisionLink{From: e.Src, To: e.Dst, Kind: "references",
				Confidence: int(e.Confidence), Mentions: int(e.Mentions)})
		}
		return nil
	})
	return g, out, err
}
