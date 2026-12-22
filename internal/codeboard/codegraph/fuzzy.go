package codegraph

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

const (
	// MinFuzzyQueryLen is the shortest query (in runes) that trigram
	// matching accepts. Shorter terms yield too few trigrams to rank by.
	MinFuzzyQueryLen = 3
	// DefaultMinSimilarity is the word_similarity floor for a match. It is a
	// placeholder until measured; see docs/decisions/fuzzy-matching.md.
	DefaultMinSimilarity = 0.4
)

func fuzzyQueryOK(query string) bool { return utf8.RuneCountInString(query) >= MinFuzzyQueryLen }

// FuzzyFindNodes finds nodes whose name or qualified name is similar to
// query, tolerating typos and fragments ("parsConfg" finds parseConfigFile).
// File nodes are named by their path, so path fragments find files.
// Results are ordered by similarity, then degree, and carry a Similarity.
// FindNodes uses the same search as its fallback.
func (s *Service) FuzzyFindNodes(ctx context.Context, p memory.Principal, ref GraphRef, query string, kinds []string, pathPrefix string, limit int) (Graph, []NodeView, error) {
	query = strings.TrimSpace(query)
	if !fuzzyQueryOK(query) {
		return Graph{}, nil, invalidf("query must be at least %d characters", MinFuzzyQueryLen)
	}
	var out []NodeView
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		var err error
		out, err = fuzzyFind(ctx, q, g.ID, query, kinds, pathPrefix, clamp(limit, DefaultLimit, MaxLimit))
		return err
	})
	return g, out, err
}

func fuzzyFind(ctx context.Context, q *db.Queries, graph uuid.UUID, query string, kinds []string, pathPrefix string, limit int) ([]NodeView, error) {
	rows, err := q.FuzzyFindCodeNodes(ctx, db.FuzzyFindCodeNodesParams{GraphID: graph, Query: query,
		Kinds: nonNil(kinds), MinSimilarity: DefaultMinSimilarity, FileLike: fileLike(pathPrefix), MaxRows: int32(limit)})
	out := make([]NodeView, 0, len(rows))
	for _, r := range rows {
		v := nodeView(r.CodeNode, true)
		v.Similarity = &r.Similarity
		out = append(out, v)
	}
	return out, err
}
