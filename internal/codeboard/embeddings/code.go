package embeddings

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"

	"github.com/hyperspike/hagane/internal/codeboard/jobs"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// CodeJobKind is the jobs.kind value of code graph embedding jobs.
const CodeJobKind = "embed_code"

// CodeKeyPrefix is the dedupe-key prefix of a model's code embedding jobs:
// embed_code:<model>|<graph>:<state_version>[:<part>].
func CodeKeyPrefix(model string) string { return "embed_code:" + model + "|" }

// DefaultCodeJobBudget is how many nodes one code embedding job embeds
// before it hands the rest to a continuation job, so a first full ingest of
// a large repository does not outlive the job lease.
const DefaultCodeJobBudget = 2000

// codePage is how many nodes are read per query.
const codePage = 5000

// codeEmbedBatch is how many texts go to the provider per call.
const codeEmbedBatch = 32

type codeJobPayload struct {
	GraphID      uuid.UUID `json:"graph_id"`
	StateVersion int64     `json:"state_version"`
	Model        string    `json:"model"`
	Part         int       `json:"part,omitempty"`
}

// CodeNodeText is the text embedded for a code graph node: what the server
// already holds about a symbol (no source code). Kind and qualified name
// lead, so a query naming the concept matches the declaration; the path adds
// the package and file vocabulary.
func CodeNodeText(kind, name, qualifiedName, filePath, signature, summary string) string {
	var b strings.Builder
	b.WriteString(kind)
	b.WriteByte(' ')
	if qualifiedName != "" {
		b.WriteString(qualifiedName)
	} else {
		b.WriteString(name)
	}
	if signature != "" {
		b.WriteString("\n")
		b.WriteString(signature)
	}
	if summary != "" {
		b.WriteString("\n")
		b.WriteString(summary)
	}
	b.WriteString("\nin ")
	b.WriteString(filePath)
	return b.String()
}

// codeTextHash identifies what an embedding was computed from: the model's
// document prefix and the node text.
func codeTextHash(m Model, text string) []byte {
	sum := sha256.Sum256([]byte(m.DocumentPrefix + "\x00" + text))
	return sum[:]
}

// CodeIndexer embeds code graph nodes for one model. A job brings its whole
// graph up to date: it embeds nodes that have no vector or whose text
// changed since theirs was computed. Deleted nodes lose their vectors by
// cascade. Running a job twice, or jobs for several versions of one graph,
// is harmless.
type CodeIndexer struct {
	pool     *pgxpool.Pool
	provider EmbeddingProvider
	model    Model
	// Budget is the most nodes one job embeds (DefaultCodeJobBudget when 0).
	Budget int
	Logger *slog.Logger
}

// NewCodeIndexer checks the model registration like NewIndexer.
func NewCodeIndexer(ctx context.Context, pool *pgxpool.Pool, p EmbeddingProvider) (*CodeIndexer, error) {
	m := p.Model()
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := CheckRegistered(ctx, pool, m); err != nil {
		return nil, err
	}
	return &CodeIndexer{pool: pool, provider: p, model: m, Logger: slog.New(slog.DiscardHandler)}, nil
}

// Backfill enqueues a job for each graph version that has none for this
// model yet.
func (ix *CodeIndexer) Backfill(ctx context.Context) (int64, error) {
	return db.New(ix.pool).BackfillCodeEmbedJobs(ctx, ix.model.Name)
}

// Worker returns a jobs worker that processes only this model's code jobs,
// one per claim: a job may embed up to Budget nodes, and every job of a
// claim shares one lease.
func (ix *CodeIndexer) Worker(cfg jobs.Config) *jobs.Worker {
	cfg.KeyPrefix = CodeKeyPrefix(ix.model.Name)
	cfg.BatchSize = 1
	return jobs.NewWorker(ix.pool, CodeJobKind, ix.Handle, cfg)
}

// Handle processes code jobs one at a time; each may embed many nodes.
func (ix *CodeIndexer) Handle(ctx context.Context, batch []jobs.Job) []jobs.Outcome {
	out := make([]jobs.Outcome, len(batch))
	for i, j := range batch {
		var p codeJobPayload
		if err := json.Unmarshal(j.Payload, &p); err != nil || p.GraphID == uuid.Nil {
			out[i] = jobs.Outcome{Err: fmt.Errorf("invalid embed_code payload %s", j.Payload), Permanent: true}
			continue
		}
		if p.Model != ix.model.Name {
			out[i] = jobs.Outcome{Err: fmt.Errorf("job for model %q claimed by %q worker", p.Model, ix.model.Name), Permanent: true}
			continue
		}
		err := ix.syncGraph(ctx, p)
		out[i] = jobs.Outcome{Err: err, Permanent: errors.Is(err, ErrDimensionMismatch)}
	}
	return out
}

type codeWork struct {
	id   uuid.UUID
	text string
	hash []byte
}

// syncGraph embeds the graph's stale nodes, up to the budget, and enqueues
// a continuation when more remain.
func (ix *CodeIndexer) syncGraph(ctx context.Context, p codeJobPayload) error {
	q := db.New(ix.pool)
	g, err := q.GetCodeGraphForEmbedding(ctx, p.GraphID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // graph deleted: nothing to embed
	}
	if err != nil {
		return err
	}
	budget := ix.Budget
	if budget <= 0 {
		budget = DefaultCodeJobBudget
	}
	var work []codeWork
	more := false
	for after := uuid.Nil; ; {
		rows, err := q.ListCodeNodesForEmbedding(ctx, db.ListCodeNodesForEmbeddingParams{
			Model: ix.model.Name, GraphID: g.ID, AfterID: after, MaxRows: codePage})
		if err != nil {
			return err
		}
		for _, r := range rows {
			text := CodeNodeText(r.Kind, r.Name, deref(r.QualifiedName), r.FilePath, deref(r.Signature), deref(r.Summary))
			h := codeTextHash(ix.model, text)
			if string(h) == string(r.TextHash) {
				continue
			}
			if len(work) == budget {
				more = true
				break
			}
			work = append(work, codeWork{id: r.ID, text: text, hash: h})
		}
		if more || len(rows) < codePage {
			break
		}
		after = rows[len(rows)-1].ID
	}
	for start := 0; start < len(work); start += codeEmbedBatch {
		chunk := work[start:min(start+codeEmbedBatch, len(work))]
		texts := make([]string, len(chunk))
		for i, w := range chunk {
			texts[i] = w.text
		}
		vecs, err := EmbedDocuments(ctx, ix.provider, texts)
		if err != nil {
			return err // stored chunks are kept; a retry skips them
		}
		if err := ix.store(ctx, chunk, vecs); err != nil {
			return err
		}
	}
	if more {
		next := p
		next.Part++
		payload, _ := json.Marshal(next)
		key := fmt.Sprintf("%s%s:%d:%d", CodeKeyPrefix(ix.model.Name), g.ID, p.StateVersion, next.Part)
		if err := q.InsertCodeEmbedContinuation(ctx, db.InsertCodeEmbedContinuationParams{
			OrgID: g.OrgID, DedupeKey: key, Payload: payload}); err != nil {
			return fmt.Errorf("enqueue continuation: %w", err)
		}
	}
	ix.Logger.Debug("code graph embedded", "graph", g.ID, "model", ix.model.Name, "nodes", len(work), "more", more)
	return nil
}

// store upserts one chunk of vectors in one transaction. A node whose text
// changed while it was being embedded keeps the old hash and is re-embedded
// by the job its ingest enqueued.
func (ix *CodeIndexer) store(ctx context.Context, chunk []codeWork, vecs [][]float32) error {
	return postgres.WithTx(ctx, ix.pool, uuid.Nil, func(tx postgres.Tx) error {
		for i, w := range chunk {
			if _, err := tx.Q.UpsertCodeNodeEmbedding(ctx, db.UpsertCodeNodeEmbeddingParams{
				Model: ix.model.Name, Dimensions: int32(ix.model.Dimensions), TextHash: w.hash, // #nosec G115 -- NewCodeIndexer ran Model.Validate, which keeps dimensions within 1..2000
				Embedding: pgvector.NewVector(vecs[i]), NodeID: w.id,
			}); err != nil {
				return fmt.Errorf("store code embedding: %w", err)
			}
		}
		return nil
	})
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
