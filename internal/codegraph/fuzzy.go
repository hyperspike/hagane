package codegraph

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/postgres/db"
)

const (
	// MinFuzzyQueryLen is the shortest query (in runes) that trigram
	// matching accepts. Shorter terms yield too few trigrams to rank by.
	MinFuzzyQueryLen = 3
	// DefaultMinSimilarity is the word_similarity floor for a match. It is a
	// placeholder until measured; see docs/decisions/fuzzy-matching.md.
	DefaultMinSimilarity = 0.4
)

// FuzzyMatch is a node found by trigram similarity.
type FuzzyMatch struct {
	Node NodeView `json:"node"`
	// Similarity is the best pg_trgm word_similarity of the query against
	// the node's name or qualified name, in [0, 1].
	Similarity float32 `json:"similarity"`
}

// FuzzyFindNodes finds nodes whose name or qualified name is similar to
// query, tolerating typos and fragments ("parsConfg" finds parseConfigFile).
// File nodes are named by their path, so path fragments find files.
// Results are ordered by similarity, then degree.
func (s *Service) FuzzyFindNodes(ctx context.Context, p memory.Principal, ref GraphRef, query string, kinds []string, limit int) (Graph, []FuzzyMatch, error) {
	query = strings.TrimSpace(query)
	if utf8.RuneCountInString(query) < MinFuzzyQueryLen {
		return Graph{}, nil, invalidf("query must be at least %d characters", MinFuzzyQueryLen)
	}
	var out []FuzzyMatch
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		rows, err := q.FuzzyFindCodeNodes(ctx, db.FuzzyFindCodeNodesParams{GraphID: g.ID, Query: query,
			Kinds: nonNil(kinds), MinSimilarity: DefaultMinSimilarity, MaxRows: int32(clamp(limit, DefaultLimit, MaxLimit))})
		for _, r := range rows {
			out = append(out, FuzzyMatch{Node: nodeView(r.CodeNode, true), Similarity: r.Similarity})
		}
		return err
	})
	return g, out, err
}
