package reference

import (
	"context"
	"errors"
	"fmt"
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
// principal the reference worker writes as.
type Tier struct {
	OrgID       uuid.UUID
	PrincipalID uuid.UUID
	Path        string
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
		t = Tier{OrgID: r.OrgID, PrincipalID: r.PrincipalID, Path: r.Path, CreatedAt: r.CreatedAt}
		return nil
	})
	return t, err
}

// InitTier creates the tier's organization (slug, with no members) and
// service principal, on the operator's pool. A deployment has one tier:
// when it exists, InitTier returns it, and created is false. The slug must
// be free; an existing organization cannot become the tier.
func InitTier(ctx context.Context, pool *pgxpool.Pool, slug, name string) (t Tier, created bool, err error) {
	if t, err := LoadTier(ctx, pool); err == nil {
		return t, false, nil
	} else if !errors.Is(err, ErrNoTier) {
		return Tier{}, false, err
	}
	err = postgres.WithTx(ctx, pool, uuid.Nil, func(tx postgres.Tx) error {
		p, err := tx.Q.CreatePrincipal(ctx, db.CreatePrincipalParams{Kind: "service", DisplayName: "Reference worker"})
		if err != nil {
			return fmt.Errorf("create the reference principal: %w", err)
		}
		root, err := tx.Q.CreateRootScope(ctx, db.CreateRootScopeParams{
			ID: uuid.New(), Level: "organization", Slug: slug, Name: name, CreatedBy: &p.ID})
		if err != nil {
			return fmt.Errorf("create organization %q: %w", slug, err)
		}
		if _, err := tx.Q.InsertOrgSettings(ctx, db.InsertOrgSettingsParams{OrgID: root.ID,
			AllowedLevels: []string{"organization"}, MaxDepth: 1, OwnerPrincipalID: p.ID}); err != nil {
			return err
		}
		if err := tx.Q.InsertReferenceTier(ctx, db.InsertReferenceTierParams{OrgID: root.ID, PrincipalID: p.ID}); err != nil {
			return err
		}
		t = Tier{OrgID: root.ID, PrincipalID: p.ID, Path: root.Path}
		return nil
	})
	if err != nil {
		return Tier{}, false, err
	}
	t, err = LoadTier(ctx, pool)
	return t, err == nil, err
}
