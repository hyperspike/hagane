package kms

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// CheckEvery is how often the key worker checks each enterprise's key.
const CheckEvery = time.Minute

// checkTimeout bounds one key's check.
const checkTimeout = 10 * time.Second

// Status is an enterprise's key, as hagane kms status prints it.
type Status = db.TenantKeysRow

// CheckAll checks every enterprise's key once, in one process at a time:
// it unwraps the enterprise's own DEK, the permission Hagane needs, and
// records what happened (hagane_tenant_key_check turns the enterprise
// unavailable or back, audits it and tells its owners). checked is false
// when another process held the turn.
func (k *Keyring) CheckAll(ctx context.Context, pool *pgxpool.Pool) (checked bool, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('hagane_tenant_key_check', 0))`).Scan(&checked); err != nil || !checked {
			return err
		}
		q := db.New(tx)
		rows, err := q.TenantKeys(ctx)
		if err != nil {
			return err
		}
		avail, unavail := 0, 0
		for _, r := range rows {
			st := r.State
			if r.DekID != uuid.Nil {
				c, perr := ParseConfig(r.Provider, r.Key, r.Options)
				cerr := perr
				if cerr == nil {
					cctx, cancel := context.WithTimeout(ctx, checkTimeout)
					cerr = k.Check(cctx, r.EnterpriseID, c, r.Generation, r.DekID, secrets.Scope{Kind: r.DekScope, ID: r.DekScopeID}, r.Wrapped)
					cancel()
				}
				msg := ""
				if cerr != nil {
					msg = cerr.Error()
				}
				next, err := q.TenantKeyCheck(ctx, db.TenantKeyCheckParams{EnterpriseID: r.EnterpriseID, Ok: cerr == nil,
					Refused: errors.Is(cerr, ErrRefused), Error: msg, At: k.now()})
				if err != nil {
					return err
				}
				if next != "" {
					st = next
					slog.Warn("kms: an enterprise's key changed state", "enterprise", r.Slug, "state", next, "err", cerr)
					k.Drop(r.EnterpriseID)
				} else if cerr != nil {
					slog.Warn("kms: an enterprise's key didn't answer", "enterprise", r.Slug, "err", cerr)
				}
			}
			if st == "unavailable" {
				unavail++
			} else {
				avail++
			}
		}
		metrics.TenantKeys(avail, unavail)
		return nil
	})
	return checked, err
}

// resealBatch is how many due values of each column a pass takes.
const resealBatch = 100

// Reseal seals again a batch of values due (customer-kms.md §5): those
// under a retired DEK, and those the instance's store sealed in an
// enterprise that has its own key since. n is how many were put back. A
// value that won't open is skipped and logged; it stays as it is.
func (k *Keyring) Reseal(ctx context.Context) (n int, err error) {
	rows, err := k.q.TenantResealCandidates(ctx, resealBatch)
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		v, changed, err := k.ResealValue(ctx, r.Value, r.Aad, secrets.Scope{Kind: r.Scope, ID: r.ScopeID})
		if err != nil {
			slog.Warn("kms: can't seal a value again", "table", r.Tbl, "row", r.Pk, "err", err)
			continue
		}
		if !changed {
			continue
		}
		put, err := k.q.TenantResealPut(ctx, db.TenantResealPutParams{Tbl: r.Tbl, Pk: r.Pk, Old: r.Value, New: v})
		if err != nil {
			return n, err
		}
		if put {
			n++
		}
	}
	return n, nil
}

// Run checks the keys every CheckEvery and seals again what is due, until
// ctx ends.
func (k *Keyring) Run(ctx context.Context, pool *pgxpool.Pool) {
	t := time.NewTicker(CheckEvery)
	defer t.Stop()
	for {
		if _, err := k.CheckAll(ctx, pool); err != nil && ctx.Err() == nil {
			slog.Error("kms: checking the enterprises' keys", "err", err)
		}
		for ctx.Err() == nil {
			n, err := k.Reseal(ctx)
			if err != nil && ctx.Err() == nil {
				slog.Error("kms: sealing again under the enterprises' keys", "err", err)
			}
			if n > 0 {
				slog.Info("kms: sealed again under the enterprises' keys", "values", n)
			}
			if err != nil || n < resealBatch {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
