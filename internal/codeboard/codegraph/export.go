package codegraph

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// exportPage is how many nodes one export query reads; their outgoing edges
// are read together.
const exportPage = 2000

// DefaultExportMaxNodes bounds an export unless the caller sets its own
// limit: past it the export stops early and reports truncation.
const DefaultExportMaxNodes = 500_000

// SyntheticEdgeKinds and SyntheticNodeKinds are what analytics add on top
// of extraction: similarity and co-change edges, and the change-pair,
// flow, change-set and churn nodes with their member edges. Exports leave them
// out unless asked, as hubs and communities do.
var (
	SyntheticEdgeKinds = []string{SimilarKind, "changes_with", MemberKind, DocumentsKind, DocumentedInKind}
	SyntheticNodeKinds = []string{ChangePairKind, DocLinkKind, FlowKind, ChangeSetKind, ChurnKind}
)

// ExportOptions selects what an export includes.
type ExportOptions struct {
	// Synthetic includes SyntheticEdgeKinds and SyntheticNodeKinds.
	Synthetic bool
	// MaxNodes stops the export after this many nodes (DefaultExportMaxNodes
	// when zero). Edges are then limited to those between exported nodes.
	MaxNodes int
}

// ExportSink receives a graph export: Begin once, every node, then every
// edge, then End. Nodes arrive in key order, edges by source key. An error
// from the sink stops the export.
type ExportSink interface {
	Begin(g Graph) error
	Node(n NodeView) error
	Edge(e EdgeView) error
	// End reports whether the export stopped at the node limit.
	End(truncated bool) error
}

// CommunitySink is an ExportSink that also wants the graph's community
// summaries (labels, sizes), largest first, up to MaxExportCommunities.
// Export passes them after Begin, before any node.
type CommunitySink interface {
	ExportSink
	Communities(cs []Community) error
}

// MaxExportCommunities bounds the community summaries an export carries.
const MaxExportCommunities = 5000

// Export streams a whole graph to sink inside one read-only snapshot, so
// nodes and edges are consistent with each other. It runs as p under
// row-level security like every other read.
func (s *Service) Export(ctx context.Context, p memory.Principal, ref GraphRef, opt ExportOptions, sink ExportSink) (Graph, error) {
	maxNodes := opt.MaxNodes
	if maxNodes <= 0 {
		maxNodes = DefaultExportMaxNodes
	}
	return s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		if err := sink.Begin(g); err != nil {
			return err
		}
		if cs, ok := sink.(CommunitySink); ok {
			summaries, err := communitySummaries(ctx, q, g.ID, nil, MaxExportCommunities)
			if err != nil {
				return err
			}
			if err := cs.Communities(summaries); err != nil {
				return err
			}
		}
		pos, err := positions(ctx, q, g.ID)
		if err != nil {
			return err
		}
		// Pass 1: nodes. The ids are kept to read edges by source in pass 2,
		// and the keys to drop edges to nodes past the limit.
		var (
			pages     [][]uuid.UUID
			exported  = map[string]struct{}{}
			truncated bool
			after     string
			count     int
		)
	nodes:
		for {
			rows, err := q.CodeExportNodes(ctx, db.CodeExportNodesParams{GraphID: g.ID, After: after,
				IncludeSynthetic: opt.Synthetic, SyntheticNodeKinds: SyntheticNodeKinds, MaxRows: exportPage})
			if err != nil {
				return err
			}
			ids := make([]uuid.UUID, 0, len(rows))
			for _, n := range rows {
				if count >= maxNodes {
					truncated = true
					pages = append(pages, ids)
					break nodes
				}
				v := nodeView(n, false)
				if p, ok := pos[n.ID]; ok {
					v.Position = &p
				}
				if err := sink.Node(v); err != nil {
					return err
				}
				ids = append(ids, n.ID)
				exported[n.Key] = struct{}{}
				count++
			}
			pages = append(pages, ids)
			if len(rows) < exportPage {
				break
			}
			after = rows[len(rows)-1].Key
		}
		// Pass 2: the outgoing edges of each page of exported nodes.
		for _, ids := range pages {
			if len(ids) == 0 {
				continue
			}
			edges, err := q.CodeExportEdgesFrom(ctx, db.CodeExportEdgesFromParams{SrcIds: ids, GraphID: g.ID,
				IncludeSynthetic: opt.Synthetic, SyntheticKinds: SyntheticEdgeKinds, SyntheticNodeKinds: SyntheticNodeKinds})
			if err != nil {
				return err
			}
			for _, e := range edges {
				if _, ok := exported[e.DstKey]; truncated && !ok {
					continue
				}
				if err := sink.Edge(EdgeView{Src: e.SrcKey, Dst: e.DstKey, Kind: e.Kind, Provenance: e.Provenance,
					Confidence: int(e.Confidence), File: e.OriginPath, Line: intOf(e.Line)}); err != nil {
					return err
				}
			}
		}
		return sink.End(truncated)
	})
}
