package reference

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Correcting Maven artifacts (migration 00042): the extractor guesses
// which artifact provides a Java package (org.slf4j is in slf4j-api and
// slf4j-simple). A use its guess lacks is tried against the other
// artifacts the same graphs use, once fetched: when one's package list
// has the use's package and its graph the declaration, the use moves to
// that artifact, resolved, provenance inferred.

// maxRepointChecked bounds the pairs a worker remembers having checked.
const maxRepointChecked = 100_000

func (w *Worker) repointMaven(ctx context.Context, tier Tier, pe pathEcosystem, pass *Pass) error {
	type ver struct{ pkg, version string }
	var missed []ver
	if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		rows, err := tx.Query(ctx, `SELECT package, version FROM cb_reference_missed($1)`, pe.Eco)
		if err != nil {
			return err
		}
		missed, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ver, error) {
			var v ver
			return v, r.Scan(&v.pkg, &v.version)
		})
		return err
	}); err != nil {
		return err
	}
	if w.repointChecked == nil || len(w.repointChecked) > maxRepointChecked {
		w.repointChecked = map[string]bool{}
	}
	for _, a := range missed {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
			rows, err := tx.Query(ctx, `SELECT package, version FROM cb_reference_siblings($1, $2, $3)`, pe.Eco, a.pkg, a.version)
			if err != nil {
				return err
			}
			sibs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ver, error) {
				var v ver
				return v, r.Scan(&v.pkg, &v.version)
			})
			if err != nil {
				return err
			}
			var targets []string
			for _, s := range sibs {
				g, err := tx.Q.ReferenceGraph(ctx, db.ReferenceGraphParams{ScopeID: tier.OrgID, Repo: pe.Eco + ":" + s.pkg, Ref: s.version})
				if errors.Is(err, pgx.ErrNoRows) || err == nil && g.HeadCommit == "" {
					continue // not fetched (yet)
				}
				if err != nil {
					return err
				}
				key := a.pkg + "@" + a.version + "\x00" + g.ID.String() + "\x00" + g.HeadCommit
				if w.repointChecked[key] {
					continue
				}
				w.repointChecked[key] = true
				if targets == nil {
					rows, err := tx.Query(ctx, `SELECT t FROM cb_reference_missed_targets($1, $2, $3) AS t`, pe.Eco, a.pkg, a.version)
					if err != nil {
						return err
					}
					if targets, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
						return err
					}
				}
				pkgs, err := tx.Q.ReferenceGraphPackages(ctx, g.ID)
				if err != nil {
					return err
				}
				have := map[string]bool{}
				for _, p := range pkgs {
					have[p] = true
				}
				var cand []string
				for _, t := range targets {
					if inPackages(t, have) {
						cand = append(cand, t)
					}
				}
				if len(cand) == 0 {
					continue
				}
				nodes, err := tx.Q.ReferenceGraphIndex(ctx, g.ID)
				if err != nil {
					return err
				}
				ix := newPathIndex(pe, nodes)
				var ts []string
				var ns []uuid.UUID
				for _, t := range cand {
					if id, ok := ix.Resolve(t); ok {
						ts, ns = append(ts, t), append(ns, id)
					}
				}
				if len(ts) == 0 {
					continue
				}
				var n int64
				if err := tx.QueryRow(ctx, `SELECT cb_reference_repoint($1, $2, $3, $4, $5, $6)`, g.ID, pe.Eco, a.pkg, a.version, ts, ns).Scan(&n); err != nil {
					return err
				}
				pass.Repointed += n
				if n > 0 {
					w.logger().Info("reference uses moved", "from", a.pkg+"@"+a.version, "to", s.pkg+"@"+s.version, "uses", n)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// inPackages reports whether a qualified target ("org.slf4j.Logger.info")
// is in one of the packages: its longest dotted prefix that is one.
func inPackages(t string, pkgs map[string]bool) bool {
	for i := strings.LastIndexByte(t, '.'); i > 0; i = strings.LastIndexByte(t[:i], '.') {
		if pkgs[t[:i]] {
			return true
		}
	}
	return false
}
