package reference

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Tier is the deployment's public reference tier (migration 00030): the
// organization holding public dependency graphs, which every authenticated
// principal reads and only codeboard_reference writes, and the service
// principal the reference worker writes as. Both are ids of the graph
// database's own, not Hagane's (migration 00061).
type Tier struct {
	OrgID       uuid.UUID
	PrincipalID uuid.UUID
	CreatedAt   time.Time
}

// ErrNoTier means `codeboard reference init` has not been run.
var ErrNoTier = errors.New("the reference tier is not set up; run `codeboard reference init`")

// LoadTier reads the tier. pool is the operator's or the reference role's.
func LoadTier(ctx context.Context, pool *pgxpool.Pool) (Tier, error) {
	var t Tier
	err := postgres.WithTx(ctx, pool, uuid.Nil, func(tx postgres.Tx) error {
		r, err := tx.Q.GetReferenceTier(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoTier
		}
		if err != nil {
			return err
		}
		t = Tier{OrgID: r.OrgID, PrincipalID: r.PrincipalID, CreatedAt: r.CreatedAt}
		return nil
	})
	return t, err
}

// InitTier creates the tier, on the operator's pool. A deployment has one
// tier: when it exists, InitTier returns it, and created is false.
func InitTier(ctx context.Context, pool *pgxpool.Pool) (t Tier, created bool, err error) {
	if t, err := LoadTier(ctx, pool); err == nil {
		return t, false, nil
	} else if !errors.Is(err, ErrNoTier) {
		return Tier{}, false, err
	}
	err = postgres.WithTx(ctx, pool, uuid.Nil, func(tx postgres.Tx) error {
		return tx.Q.InsertReferenceTier(ctx, db.InsertReferenceTierParams{OrgID: uuid.New(), PrincipalID: uuid.New()})
	})
	if err != nil {
		return Tier{}, false, err
	}
	t, err = LoadTier(ctx, pool)
	return t, err == nil, err
}
