package embeddings

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// CheckRegistered verifies the model exists in embedding_models, enabled,
// with the configured dimensions.
func CheckRegistered(ctx context.Context, pool *pgxpool.Pool, m Model) error {
	// A read-only transaction: serve calls this on the app pool, where the
	// TxGuard flags any statement outside a transaction.
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("check embedding model: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	reg, err := db.New(tx).GetEmbeddingModel(ctx, m.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("embedding model %q is not registered; run `codeboard embeddings add-model --name %s --dimensions %d`",
			m.Name, m.Name, m.Dimensions)
	}
	if err != nil {
		return err
	}
	if int(reg.Dimensions) != m.Dimensions {
		return fmt.Errorf("%w: model %s is registered with %d dimensions but configured with %d",
			ErrDimensionMismatch, m.Name, reg.Dimensions, m.Dimensions)
	}
	if !reg.Enabled {
		// New symbols get no jobs for a disabled model, so serving it would
		// silently drop them from semantic search.
		return fmt.Errorf("embedding model %q is disabled; configure an enabled model or run `codeboard embeddings enable %s`", m.Name, m.Name)
	}
	return nil
}

// Probe embeds a short text to check that the provider is reachable and
// returns the configured dimensions.
func Probe(ctx context.Context, p EmbeddingProvider) error {
	_, err := EmbedQuery(ctx, p, "dimension probe")
	return err
}
