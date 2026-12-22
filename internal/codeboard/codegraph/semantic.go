package codegraph

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pgvector/pgvector-go"

	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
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
// first, each with its cosine Similarity, with documents ranked below code
// (SearchNodesOpts). File nodes are not embedded.
func (s *Service) SearchNodes(ctx context.Context, p memory.Principal, ref GraphRef, query string, kinds []string, limit int) (Graph, []NodeView, SemanticMeta, error) {
	return s.SearchNodesOpts(ctx, p, ref, SearchOptions{Query: query, Kinds: kinds, Limit: limit})
}

// SearchOptions are SearchNodesOpts' inputs.
type SearchOptions struct {
	Query string
	Kinds []string
	Limit int
	// IncludeDocs ranks Markdown, HTML and CSS nodes like code. By default
	// their similarity counts docSearchFactor for ranking, as graph_query
	// demotes them; the reported Similarity is unchanged.
	IncludeDocs bool
	// Names fuses the query's words' name matches (one merged list, at
	// nameWeight, as graph_query seeds) with the vector matches by
	// Reciprocal Rank Fusion, instead of ranking by similarity alone. It
	// helps queries that name part of the answer and hurts descriptive
	// ones, so it is off by default (docs/decisions/code-search-fusion.md).
	// Name-only results have no Similarity.
	Names bool
}

// searchNamesPerTerm is how many name matches each query word adds when
// SearchOptions.Names is set.
const searchNamesPerTerm = 10

// docSearchFactor demotes documents in graph_search. Measured on this
// repository's 33 evaluation queries (bge-small): MRR 0.447 to 0.463,
// recall unchanged (docs/decisions/code-embeddings.md).
const docSearchFactor = 0.90

// SearchNodesOpts is SearchNodes with options.
func (s *Service) SearchNodesOpts(ctx context.Context, p memory.Principal, ref GraphRef, o SearchOptions) (Graph, []NodeView, SemanticMeta, error) {
	query, kinds, limit := strings.TrimSpace(o.Query), o.Kinds, o.Limit
	if query == "" {
		return Graph{}, nil, SemanticMeta{}, invalidf("query is required")
	}
	vec, meta, err := s.embedQuery(ctx, query)
	if err != nil {
		return Graph{}, nil, meta, err
	}
	limit = clamp(limit, DefaultLimit, MaxLimit)
	var out []NodeView
	g, err := s.read(ctx, p, ref, func(q *db.Queries, tx pgx.Tx, g Graph) error {
		// Twice the candidates, so documents ranked down still leave room.
		hits, err := s.semanticMatches(ctx, tx, g, vec, kinds, min(2*limit, MaxLimit))
		if err != nil {
			return err
		}
		weight := func(n db.CodeNode) float64 {
			if !o.IncludeDocs && n.Language != nil && docLanguages[*n.Language] {
				return docSearchFactor
			}
			return 1
		}
		if !o.Names {
			// Most similar first; equal similarities by key, so the order
			// does not depend on the order the index returned them in.
			slices.SortFunc(hits, func(a, b semanticMatch) int {
				if c := cmp.Compare(b.similarity*weight(b.node), a.similarity*weight(a.node)); c != 0 {
					return c
				}
				return strings.Compare(a.node.Key, b.node.Key)
			})
			for _, h := range hits[:min(len(hits), limit)] {
				v := nodeView(h.node, true)
				f := float32(h.similarity)
				v.Similarity = &f
				out = append(out, v)
			}
		} else {
			f := newFusion()
			f.addSemantic(hits)
			names, err := nameMatches(ctx, q, g, queryTerms(query), searchNamesPerTerm, kinds)
			if err != nil {
				return err
			}
			f.addNames(names)
			for _, x := range f.results(weight) {
				if len(out) == limit {
					break
				}
				if x.node.Kind == "file" {
					continue // not embedded, and not what graph_search lists
				}
				v := nodeView(x.node, true)
				if x.similarity != nil {
					s := float32(*x.similarity)
					v.Similarity = &s
				}
				out = append(out, v)
			}
		}
		meta.Pending, err = q.CountCodeNodesWithoutEmbedding(ctx, db.CountCodeNodesWithoutEmbeddingParams{GraphID: g.ID, Model: meta.Model})
		return err
	})
	return g, out, meta, err
}

// embedQuery embeds a query with the configured provider, or reports
// ErrSemanticUnavailable.
func (s *Service) embedQuery(ctx context.Context, query string) ([]float32, SemanticMeta, error) {
	sem := s.Semantic
	if sem.Provider == nil {
		return nil, SemanticMeta{}, fmt.Errorf("%w: no embedding provider is configured; use graph_find to search by name", ErrSemanticUnavailable)
	}
	meta := SemanticMeta{Model: sem.Provider.Model().Name, MinSimilarity: sem.MinSimilarity}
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
		return nil, meta, fmt.Errorf("%w: the query could not be embedded; use graph_find to search by name", ErrSemanticUnavailable)
	}
	return vec, meta, nil
}

type semanticMatch struct {
	node       db.CodeNode
	similarity float64
}

// semanticMatches returns the symbols nearest vec, most similar first,
// above the configured minimum similarity.
func (s *Service) semanticMatches(ctx context.Context, tx pgx.Tx, g Graph, vec []float32, kinds []string, limit int) ([]semanticMatch, error) {
	sem := s.Semantic
	m := sem.Provider.Model()
	scan, ef := sem.IterativeScan, sem.EFSearch
	if scan == "" {
		scan = "relaxed_order"
	}
	if ef <= 0 {
		ef = 100
	}
	if err := embeddings.ApplyVectorSettings(ctx, tx, scan, ef); err != nil {
		return nil, err
	}
	// The model name is inlined (Model.Predicate) so the partial HNSW
	// index can match; Model.Validate restricts it to safe characters.
	sql := fmt.Sprintf(`SELECT n.id, n.key, n.kind, n.name, n.qualified_name, n.file_path, n.language, n.start_line, n.end_line,
       n.signature, n.summary, n.degree, n.community, n.attrs, 1 - (%[1]s <=> %[2]s) AS similarity
FROM code_node_embeddings e
JOIN code_nodes n ON n.id = e.node_id
WHERE %[3]s AND e.graph_id = $2 AND (cardinality($3::text[]) = 0 OR n.kind = ANY($3::text[]))
ORDER BY %[1]s <=> %[2]s
LIMIT $4`, m.VectorExpr("e"), m.ParamExpr(1), m.Predicate("e"))
	rows, err := tx.Query(ctx, sql, pgvector.NewVector(vec), g.ID, nonNil(kinds), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []semanticMatch
	for rows.Next() {
		var h semanticMatch
		n := &h.node
		if err := rows.Scan(&n.ID, &n.Key, &n.Kind, &n.Name, &n.QualifiedName, &n.FilePath, &n.Language, &n.StartLine, &n.EndLine,
			&n.Signature, &n.Summary, &n.Degree, &n.Community, &n.Attrs, &h.similarity); err != nil {
			return nil, err
		}
		if h.similarity >= sem.MinSimilarity {
			out = append(out, h)
		}
	}
	return out, rows.Err()
}
