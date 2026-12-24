// Package issuesem is semantic search over Hagane's issues and pull
// requests (docs/design/search.md, P4). The Embedder reads issues changed
// in Hagane's database and embeds their title and body into the code
// graph's database (issue_embeddings, Codeboard migration 00063), where
// pgvector and the model registry are. The Searcher finds the issues
// closest to a query, or to an issue, in the repos it's given: the server
// says which, and reads every hit under its own RLS again.
package issuesem

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"

	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store/db"
)

const (
	// maxText is how much of an issue's title and body is embedded, in
	// runes: the start says what it's about.
	maxText = 4000
	// embedBatch is how many texts go to the provider per call.
	embedBatch = 32
)

// Text is what is embedded for an issue: its title, then its body.
func Text(title, body string) string {
	t := strings.TrimSpace(title)
	if b := strings.TrimSpace(body); b != "" {
		t += "\n\n" + b
	}
	if utf8.RuneCountInString(t) > maxText {
		t = string([]rune(t)[:maxText])
	}
	return t
}

func textHash(m embeddings.Model, text string) []byte {
	sum := sha256.Sum256([]byte(m.DocumentPrefix + "\x00" + text))
	return sum[:]
}

// Embedder keeps issue_embeddings up to date for one model.
type Embedder struct {
	// Hagane is Hagane's database as hagane_app, with no request: a
	// worker (hagane_worker_only).
	Hagane *pgxpool.Pool
	// Graph is the code graph's database as codeboard_worker.
	Graph    *pgxpool.Pool
	Provider embeddings.EmbeddingProvider
	// Lag is how far behind now the embedder reads (30 s when zero): a
	// write that commits later than that after its updated_at is missed
	// until the issue changes again.
	Lag time.Duration
	// Page is how many issues a step reads (200 when zero).
	Page   int
	Now    func() time.Time
	Logger *slog.Logger
}

// Step embeds the next page of changed issues and moves the cursor past
// them. It returns how many it read: 0 when it's caught up.
func (e *Embedder) Step(ctx context.Context) (int, error) {
	m := e.Provider.Model()
	now, lag, page := time.Now, e.Lag, e.Page
	if e.Now != nil {
		now = e.Now
	}
	if lag == 0 {
		lag = 30 * time.Second
	}
	if page == 0 {
		page = 200
	}
	after, afterID := time.Unix(0, 0).UTC(), uuid.Nil
	err := e.Graph.QueryRow(ctx, `SELECT updated_at, issue_id FROM issue_embedding_cursors WHERE model = $1`, m.Name).Scan(&after, &afterID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("issuesem: cursor: %w", err)
	}
	rows, err := db.New(e.Hagane).IssuesChanged(ctx, db.IssuesChangedParams{AfterAt: after, AfterID: afterID,
		UntilAt: now().Add(-lag), Lim: int32(page)})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	type have struct {
		hash []byte
		repo uuid.UUID
		pull bool
	}
	held := map[uuid.UUID]have{}
	hr, err := e.Graph.Query(ctx, `SELECT issue_id, text_hash, repo_id, pull FROM issue_embeddings WHERE model = $1 AND issue_id = ANY($2)`, m.Name, ids)
	if err != nil {
		return 0, fmt.Errorf("issuesem: embeddings: %w", err)
	}
	for hr.Next() {
		var id uuid.UUID
		var h have
		if err := hr.Scan(&id, &h.hash, &h.repo, &h.pull); err != nil {
			return 0, err
		}
		held[id] = h
	}
	if err := hr.Err(); err != nil {
		return 0, err
	}
	var gone []uuid.UUID
	var embed []db.IssuesChangedRow
	var texts []string
	var moved []db.IssuesChangedRow // the same text, in another repo or kind
	for _, r := range rows {
		h, ok := held[r.ID]
		switch {
		case r.Deleted:
			if ok {
				gone = append(gone, r.ID)
			}
		case ok && slices.Equal(h.hash, textHash(m, Text(r.Title, r.Body))):
			if h.repo != r.RepoID || h.pull != r.Pull {
				moved = append(moved, r)
			}
		default:
			embed = append(embed, r)
			texts = append(texts, Text(r.Title, r.Body))
		}
	}
	vecs := make([][]float32, 0, len(texts))
	for i := 0; i < len(texts); i += embedBatch {
		batch := texts[i:min(i+embedBatch, len(texts))]
		in := make([]string, len(batch))
		for j, t := range batch {
			in[j] = m.DocumentPrefix + t
		}
		v, err := e.Provider.Embed(ctx, in)
		if err != nil {
			return 0, fmt.Errorf("issuesem: embed: %w", err)
		}
		if len(v) != len(in) {
			return 0, fmt.Errorf("issuesem: embed: %d vectors for %d texts", len(v), len(in))
		}
		for _, x := range v {
			if len(x) != m.Dimensions {
				return 0, fmt.Errorf("issuesem: embed: %d dimensions, want %d", len(x), m.Dimensions)
			}
		}
		vecs = append(vecs, v...)
	}
	last := rows[len(rows)-1]
	err = pgx.BeginFunc(ctx, e.Graph, func(tx pgx.Tx) error {
		if len(gone) > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM issue_embeddings WHERE model = $1 AND issue_id = ANY($2)`, m.Name, gone); err != nil {
				return err
			}
		}
		for i, r := range embed {
			if _, err := tx.Exec(ctx, `INSERT INTO issue_embeddings (issue_id, repo_id, pull, model, dimensions, text_hash, embedding, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, now())
				ON CONFLICT (issue_id, model) DO UPDATE SET repo_id = EXCLUDED.repo_id, pull = EXCLUDED.pull,
				  text_hash = EXCLUDED.text_hash, embedding = EXCLUDED.embedding, updated_at = now()`,
				r.ID, r.RepoID, r.Pull, m.Name, m.Dimensions, textHash(m, texts[i]), pgvector.NewVector(vecs[i])); err != nil {
				return err
			}
		}
		for _, r := range moved {
			if _, err := tx.Exec(ctx, `UPDATE issue_embeddings SET repo_id = $3, pull = $4 WHERE model = $1 AND issue_id = $2`,
				m.Name, r.ID, r.RepoID, r.Pull); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO issue_embedding_cursors (model, updated_at, issue_id) VALUES ($1, $2, $3)
			ON CONFLICT (model) DO UPDATE SET updated_at = EXCLUDED.updated_at, issue_id = EXCLUDED.issue_id`,
			m.Name, last.UpdatedAt, last.ID)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("issuesem: write: %w", err)
	}
	if e.Logger != nil && (len(embed) > 0 || len(gone) > 0) {
		e.Logger.Debug("issue embeddings", "embedded", len(embed), "dropped", len(gone), "moved", len(moved))
	}
	return len(rows), nil
}

// Run steps until ctx ends, waiting every between steps that find
// nothing, and after a failure.
func (e *Embedder) Run(ctx context.Context, every time.Duration) error {
	for {
		var n int
		err := metrics.Run(ctx, "issue_embeddings", func(ctx context.Context) (err error) { n, err = e.Step(ctx); return err })
		if err != nil && e.Logger != nil && ctx.Err() == nil {
			e.Logger.Warn("issue embeddings", "err", err)
		}
		if n > 0 && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
	}
}

// Searcher finds issues by meaning (server.IssueSemantic).
type Searcher struct {
	// Pool is the code graph's database as codeboard_app.
	Pool *pgxpool.Pool
	// Provider embeds queries: put an embeddings.QueryCache in front.
	Provider embeddings.EmbeddingProvider
	// MinSimilarity is the least cosine similarity a match for a query
	// has, and MinLike that of an issue like another (MinSimilarity when
	// zero): two issues score higher than a query and an issue.
	MinSimilarity, MinLike float64
}

var _ server.IssueSemantic = (*Searcher)(nil)

// SimilarIssues are the issues in repos closest to q's text, or to the
// issue q.Like (itself left out), most similar first.
func (s *Searcher) SimilarIssues(ctx context.Context, repos []uuid.UUID, q server.IssueSemanticQuery) ([]server.IssueSimilar, error) {
	m := s.Provider.Model()
	if len(repos) == 0 || q.Limit <= 0 {
		return nil, nil
	}
	var vec pgvector.Vector
	if q.Like == uuid.Nil {
		v, err := s.Provider.Embed(ctx, []string{m.QueryPrefix + q.Text})
		if err != nil {
			return nil, fmt.Errorf("issuesem: embed the query: %w", err)
		}
		if len(v) != 1 || len(v[0]) != m.Dimensions {
			return nil, fmt.Errorf("issuesem: embed the query: a vector of the wrong size")
		}
		vec = pgvector.NewVector(v[0])
	}
	least := s.MinSimilarity
	if q.Like != uuid.Nil && s.MinLike != 0 {
		least = s.MinLike
	}
	var out []server.IssueSimilar
	// The graph database grants nothing without a principal: as graphsvc
	// does for an anonymous reader, a repo's id stands in, attributing
	// nothing to anyone.
	err := postgres.WithActorReadTx(ctx, s.Pool, postgres.Actor{ID: repos[0], ReadRepos: repos}, func(tx postgres.Tx) error {
		if q.Like != uuid.Nil {
			err := tx.QueryRow(ctx, `SELECT embedding FROM issue_embeddings WHERE issue_id = $1 AND `+m.Predicate(""), q.Like).Scan(&vec)
			if errors.Is(err, pgx.ErrNoRows) {
				return server.ErrIssueNotEmbedded
			}
			if err != nil {
				return err
			}
		}
		// Planned for its own repos, scanning the index for more matches
		// when the repos filter out the nearest (docs/decisions/vector-index-strategy.md).
		if err := embeddings.ApplyVectorSettings(ctx, tx.Tx, "relaxed_order", max(40, q.Limit*2)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT issue_id, 1 - (%s <=> %s) AS similarity FROM issue_embeddings
			WHERE %s AND issue_id <> $2 ORDER BY %s <=> %s LIMIT $3`,
			m.VectorExpr(""), m.ParamExpr(1), m.Predicate(""), m.VectorExpr(""), m.ParamExpr(1)), vec, q.Like, q.Limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r server.IssueSimilar
			if err := rows.Scan(&r.ID, &r.Similarity); err != nil {
				return err
			}
			if r.Similarity >= least {
				out = append(out, r)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	// relaxed_order: nearly in order, so put it in order.
	slices.SortStableFunc(out, func(a, b server.IssueSimilar) int {
		switch {
		case a.Similarity > b.Similarity:
			return -1
		case a.Similarity < b.Similarity:
			return 1
		}
		return 0
	})
	return out, nil
}
