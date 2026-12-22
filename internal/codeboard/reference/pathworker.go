package reference

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Ecosystems whose uses resolve by path, not node key (migration 00037):
// a Rust use names "value::Value", which the crate's graph knows by its
// qualified name, serde_json::value::Value, or by a re-export
// (serde_json::Value). A package is fetched and extracted whole.

// PackageFetcher fetches and extracts one package version whole
// (CargoFetcher; npm, PyPI and Maven's fetchers).
type PackageFetcher interface {
	Fetch(ctx context.Context, name, version string) (*GoModule, error)
}

// pathEcosystem says how one ecosystem's graphs name their declarations
// (codegraph.PathEcosystems, which advisory matching shares).
type pathEcosystem = codegraph.PathEcosystem

var pathEcosystems = codegraph.PathEcosystems

func newPathIndex(pe pathEcosystem, rows []db.ReferenceGraphIndexRow) *codegraph.PathIndex {
	return codegraph.NewPathIndex(pe, rows)
}

// runPathEcosystems runs the pass for each path ecosystem with a fetcher,
// or, without one, resolves against the graphs already fetched.
func (w *Worker) runPathEcosystems(ctx context.Context, graphs *codegraph.Service, tier Tier, private PrivateModules,
	budget int, pass *Pass) error {
	for _, pe := range pathEcosystems {
		fetcher := w.Packages[pe.Eco]
		var wanted []wantedVersion
		if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
			rows, err := tx.Query(ctx, `SELECT package, version, uses FROM cb_reference_wanted($1)`, pe.Eco)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var v wantedVersion
				if err := rows.Scan(&v.Package, &v.Version, &v.Uses); err != nil {
					return err
				}
				wanted = append(wanted, v)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			// What the dependency graphs tenants reach use in turn, at the
			// versions those tenants are at (migration 00045).
			via, err := tx.Query(ctx, `SELECT package, version FROM cb_reference_wanted_via($1)`, pe.Eco)
			if err != nil {
				return err
			}
			vs, err := pgx.CollectRows(via, pgx.RowToStructByPos[viaPath])
			if err != nil {
				return err
			}
			for _, v := range vs {
				if !containsVersion(wanted, v.Package, v.Version) {
					pass.Via++
					wanted = append(wanted, wantedVersion{Package: v.Package, Version: v.Version})
				}
			}
			stale, err := tx.Q.StaleReferenceGraphs(ctx, db.StaleReferenceGraphsParams{Extractor: extract.Version, MaxRows: 20})
			for _, g := range stale {
				if name, ok := strings.CutPrefix(g.Repo, pe.Eco+":"); ok && !containsVersion(wanted, name, g.Ref) {
					wanted = append(wanted, wantedVersion{Package: name, Version: g.Ref})
				}
			}
			return err
		}); err != nil {
			return err
		}
		pass.Versions += len(wanted)
		b := budget
		if fetcher == nil {
			b = 0
		}
		for _, v := range wanted {
			if err := ctx.Err(); err != nil {
				return err
			}
			if private.Private(v.Package) {
				pass.Private++
				continue
			}
			fetched, deferred, err := w.pathVersion(ctx, graphs, tier, pe, fetcher, v, &b, pass)
			switch {
			case err != nil:
				pass.Failed++
				w.logger().Warn("reference fetch failed", "ecosystem", pe.Eco, "package", v.Package, "version", v.Version, "err", err)
			case deferred:
				pass.Deferred++
			case fetched:
				pass.Fetched++
			}
		}
		// Uses still unresolved whose versions the tier has: resolved,
		// never fetched (migration 00050).
		var resolvable []wantedVersion
		if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
			rows, err := tx.Query(ctx, `SELECT package, version, uses FROM cb_reference_resolvable($1)`, pe.Eco)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				v := wantedVersion{ResolveOnly: true}
				if err := rows.Scan(&v.Package, &v.Version, &v.Uses); err != nil {
					return err
				}
				resolvable = append(resolvable, v)
			}
			return rows.Err()
		}); err != nil {
			return err
		}
		for _, v := range resolvable {
			if err := ctx.Err(); err != nil {
				return err
			}
			if private.Private(v.Package) {
				continue
			}
			pass.ResolveOnly++
			if _, _, err := w.pathVersion(ctx, graphs, tier, pe, fetcher, v, &b, pass); err != nil {
				pass.Failed++
				w.logger().Warn("reference resolve failed", "ecosystem", pe.Eco, "package", v.Package, "version", v.Version, "err", err)
			}
		}
		if pe.Eco == EcosystemMaven {
			if err := w.repointMaven(ctx, tier, pe, pass); err != nil {
				return err
			}
		}
	}
	return nil
}

// viaPath is a package version dependency graphs use in turn.
type viaPath struct{ Package, Version string }

func containsVersion(vs []wantedVersion, name, version string) bool {
	for _, v := range vs {
		if v.Package == name && v.Version == version {
			return true
		}
	}
	return false
}

// pathVersion fetches v whole when the tier lacks it (or an older
// extractor built it), then resolves its uses through the graph's index.
func (w *Worker) pathVersion(ctx context.Context, graphs *codegraph.Service, tier Tier, pe pathEcosystem, fetcher PackageFetcher,
	v wantedVersion, budget *int, pass *Pass) (fetched, deferred bool, err error) {
	repo := pe.Eco + ":" + v.Package
	var graph db.ReferenceGraphRow
	var state *db.ReferenceFetch
	err = postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		st, err := tx.Q.GetReferenceFetch(ctx, db.GetReferenceFetchParams{Ecosystem: pe.Eco, Package: v.Package, Version: v.Version})
		switch {
		case err == nil:
			state = &st
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		graph, err = tx.Q.ReferenceGraph(ctx, db.ReferenceGraphParams{ScopeID: tier.OrgID, Repo: repo, Ref: v.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return false, false, err
	}
	if (graph.HeadCommit == "" || graph.Extractor != extract.Version) && !v.ResolveOnly {
		if state != nil && state.Status == "failed" && state.NextAttemptAt != nil && time.Now().Before(*state.NextAttemptAt) {
			return false, true, nil
		}
		if *budget == 0 {
			return false, graph.HeadCommit == "", nil
		}
		*budget--
		id, err := w.fetchAndIngest(ctx, graphs, tier, pe.Eco, v, repo, graph.HeadCommit,
			func(ctx context.Context) (*GoModule, error) { return fetcher.Fetch(ctx, v.Package, v.Version) })
		if err != nil {
			w.recordFailure(ctx, tier, pe.Eco, v, err)
			return false, false, err
		}
		graph.ID, fetched = id, true
	}
	if graph.ID == uuid.Nil {
		return fetched, false, nil
	}
	err = postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		mark := db.MarkExternalRefsParams{Ecosystem: pe.Eco, Package: v.Package, Version: v.Version}
		if fetched {
			if _, err := tx.Q.MarkExternalRefs(ctx, mark); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT t FROM cb_reference_targets($1, $2, $3) AS t`, pe.Eco, v.Package, v.Version)
		if err != nil {
			return err
		}
		targets, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(targets) > 0 {
			nodes, err := tx.Q.ReferenceGraphIndex(ctx, graph.ID)
			if err != nil {
				return err
			}
			ix := newPathIndex(pe, nodes)
			var ts []string
			var ns []uuid.UUID
			for _, t := range targets {
				if id, ok := ix.Resolve(t); ok {
					ts, ns = append(ts, t), append(ns, id)
				}
			}
			if len(ts) > 0 {
				n, err := tx.Q.ResolveExternalRefsMap(ctx, db.ResolveExternalRefsMapParams{GraphID: graph.ID, Ecosystem: pe.Eco,
					Package: v.Package, Version: v.Version, Targets: ts, Nodes: ns})
				if err != nil {
					return err
				}
				pass.Resolved += n
			}
		}
		mark.Attempted = true
		m, err := tx.Q.MarkExternalRefs(ctx, mark)
		pass.Missed += m
		return err
	})
	return fetched, false, err
}
