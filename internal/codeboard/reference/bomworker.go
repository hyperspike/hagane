package reference

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// runMavenBOMs reads the BOMs and external parent POMs tenants' builds
// name, within the pass's fetch budget, stores what they manage, and gives
// Maven uses without a version the managed one (migration 00041), before
// the path ecosystems' pass looks the uses up. Without a Maven fetcher it
// only fills from the BOMs already read.
func (w *Worker) runMavenBOMs(ctx context.Context, tier Tier, private PrivateModules, budget *int, pass *Pass) error {
	mf, _ := w.Packages[EcosystemMaven].(*MavenFetcher)
	if mf != nil {
		var wanted []wantedVersion
		if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
			rows, err := tx.Query(ctx, `SELECT bom, version FROM cb_reference_wanted_boms()`)
			if err != nil {
				return err
			}
			wanted, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (wantedVersion, error) {
				var v wantedVersion
				return v, r.Scan(&v.Package, &v.Version)
			})
			if err != nil {
				return err
			}
			// Only those not read yet, or whose failure's back-off is over.
			wanted = slices.DeleteFunc(wanted, func(v wantedVersion) bool {
				st, err := tx.Q.GetReferenceFetch(ctx, db.GetReferenceFetchParams{Ecosystem: EcosystemMavenBOM, Package: v.Package, Version: v.Version})
				if errors.Is(err, pgx.ErrNoRows) {
					return false
				}
				return err != nil || st.Status == "ok" || st.NextAttemptAt != nil && st.NextAttemptAt.After(time.Now())
			})
			return nil
		}); err != nil {
			return err
		}
		for _, v := range wanted {
			if err := ctx.Err(); err != nil {
				return err
			}
			if private.Private(v.Package) {
				pass.Private++
				continue
			}
			if *budget == 0 {
				pass.Deferred++
				continue
			}
			*budget--
			bom, err := mf.ResolveBOM(ctx, v.Package, v.Version)
			if err != nil {
				pass.Failed++
				w.logger().Warn("reference BOM read failed", "bom", v.Package, "version", v.Version, "err", err)
				w.recordFailure(ctx, tier, EcosystemMavenBOM, v, err)
				continue
			}
			if err := w.storeBOM(ctx, tier, bom); err != nil {
				return err
			}
			pass.BOMs++
			w.logger().Info("reference BOM read", "bom", bom.Name, "version", bom.Version, "managed", len(bom.Managed), "poms", bom.POMs)
		}
	}
	return postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		var n int64
		if err := tx.QueryRow(ctx, `SELECT cb_reference_bom_fill()`).Scan(&n); err != nil {
			return err
		}
		pass.Versioned += n
		return nil
	})
}

// storeBOM replaces what bom@version manages and records the read.
func (w *Worker) storeBOM(ctx context.Context, tier Tier, bom *BOM) error {
	arts, vers := make([]string, 0, len(bom.Managed)), make([]string, 0, len(bom.Managed))
	for _, a := range slices.Sorted(func(yield func(string) bool) {
		for k := range bom.Managed {
			if !yield(k) {
				return
			}
		}
	}) {
		if v := bom.Managed[a]; len(a) <= 512 && len(v) <= 128 && a != "" && v != "" {
			arts, vers = append(arts, a), append(vers, v)
		}
	}
	return postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM reference_maven_boms WHERE bom = $1 AND bom_version = $2`, bom.Name, bom.Version); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO reference_maven_boms (bom, bom_version, artifact, version)
			SELECT $1, $2, a, v FROM unnest($3::text[], $4::text[]) AS u(a, v)`, bom.Name, bom.Version, arts, vers); err != nil {
			return err
		}
		verified := VerifiedChecksum
		return tx.Q.RecordReferenceFetchOK(ctx, db.RecordReferenceFetchOKParams{Ecosystem: EcosystemMavenBOM, Package: bom.Name,
			Version: bom.Version, Verified: &verified, Missing: []string{}})
	})
}
