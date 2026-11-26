package codegraph

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pgvector/pgvector-go"

	"vouchersecurity.com/codeboard/internal/embeddings"
	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/postgres/db"
)

// Semantic configures natural-language search over graph symbols. The
// vectors are computed by the embedding worker from node names, signatures,
// doc comments and paths (embeddings.CodeNodeText); see
// docs/decisions/code-embeddings.md.
type Semantic struct {
	// Provider embeds queries with the same model the worker used. Nil
	// disables semantic search.
	Provider embeddings.EmbeddingProvider
	// QueryTimeout bounds query embedding (default 2s).
	QueryTimeout time.Duration
	// MinSimilarity drops matches below this cosine similarity.
	MinSimilarity float64
	// IterativeScan and EFSearch are pgvector's HNSW settings, as for
	// memory search (defaults relaxed_order, 100).
	IterativeScan string
	EFSearch      int
	Logger        *slog.Logger
}

// ErrSemanticUnavailable means semantic search is not configured or the
// query could not be embedded. Name search (FindNodes) still works.
var ErrSemanticUnavailable = errors.New("semantic code search is unavailable")

// SemanticMeta describes how a semantic search ran.
type SemanticMeta struct {
	Model         string  `json:"model"`
	MinSimilarity float64 `json:"min_similarity"`
	// Pending counts the graph's symbols that have no vector yet (the
	// worker has not caught up with the latest ingest); they cannot match.
	Pending int64 `json:"pending_embeddings"`
}

// SearchNodes finds the graph's symbols closest in meaning to a
// natural-language query ("where are rate limits enforced?"), most similar
// first, each with its cosine Similarity. File nodes are not embedded.
func (s *Service) SearchNodes(ctx context.Context, p memory.Principal, ref GraphRef, query string, kinds []string, limit int) (Graph, []NodeView, SemanticMeta, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return Graph{}, nil, SemanticMeta{}, invalidf("query is required")
	}
	sem := s.Semantic
	if sem.Provider == nil {
		return Graph{}, nil, SemanticMeta{}, fmt.Errorf("%w: no embedding provider is configured; use graph_find to search by name", ErrSemanticUnavailable)
	}
	m := sem.Provider.Model()
	meta := SemanticMeta{Model: m.Name, MinSimilarity: sem.MinSimilarity}
	limit = clamp(limit, DefaultLimit, MaxLimit)
	timeout := sem.QueryTimeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	ectx, cancel := context.WithTimeout(ctx, timeout)
	vec, err := embeddings.EmbedQuery(ectx, sem.Provider, query)
	cancel()
	if err != nil {
		if sem.Logger != nil {
			sem.Logger.Warn("code search query embedding failed", "err", err)
		}
		return Graph{}, nil, meta, fmt.Errorf("%w: the query could not be embedded; use graph_find to search by name", ErrSemanticUnavailable)
	}
	scan, ef := sem.IterativeScan, sem.EFSearch
	if scan == "" {
		scan = "relaxed_order"
	}
	if ef <= 0 {
		ef = 100
	}
	var out []NodeView
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		if err := embeddings.ApplyVectorSettings(ctx, tx, scan, ef); err != nil {
			return err
		}
		// The model name is inlined (Model.Predicate) so the partial HNSW
		// index can match; Model.Validate restricts it to safe characters.
		sql := fmt.Sprintf(`SELECT n.key, n.kind, n.name, n.qualified_name, n.file_path, n.language, n.start_line, n.end_line,
       n.signature, n.summary, n.degree, n.community, 1 - (%[1]s <=> %[2]s) AS similarity
FROM code_node_embeddings e
JOIN code_nodes n ON n.id = e.node_id
WHERE %[3]s AND e.graph_id = $2 AND (cardinality($3::text[]) = 0 OR n.kind = ANY($3::text[]))
ORDER BY %[1]s <=> %[2]s
LIMIT $4`, m.VectorExpr("e"), m.ParamExpr(1), m.Predicate("e"))
		rows, err := tx.Query(ctx, sql, pgvector.NewVector(vec), g.ID, nonNil(kinds), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n db.CodeNode
			var sim float64
			if err := rows.Scan(&n.Key, &n.Kind, &n.Name, &n.QualifiedName, &n.FilePath, &n.Language, &n.StartLine, &n.EndLine,
				&n.Signature, &n.Summary, &n.Degree, &n.Community, &sim); err != nil {
				return err
			}
			if sim < sem.MinSimilarity {
				continue
			}
			v := nodeView(n, true)
			f := float32(sim)
			v.Similarity = &f
			out = append(out, v)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		meta.Pending, err = q.CountCodeNodesWithoutEmbedding(ctx, db.CountCodeNodesWithoutEmbeddingParams{GraphID: g.ID, Model: m.Name})
		return err
	})
	return g, out, meta, err
}
