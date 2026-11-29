package reference

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/postgres"
	"vouchersecurity.com/codeboard/internal/postgres/db"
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

// pathEcosystem says how one ecosystem's graphs name their declarations.
type pathEcosystem struct {
	eco string
	// sep separates a path's segments.
	sep string
	// paths are the paths a node answers to; alias normalizes a
	// re-export's side.
	paths func(r db.ReferenceGraphIndexRow) []string
	alias func(string) string
}

// stripCrate drops the crate's own name in front of a qualified name:
// "serde_json::value::Value" is "value::Value" to the crate's users, and
// its root glob "serde_json::*" is "*".
func stripCrate(q string) string {
	first, rest, ok := strings.Cut(q, "::")
	if !ok || first == "" {
		return ""
	}
	return rest
}

var pathEcosystems = []pathEcosystem{
	{eco: EcosystemCargo, sep: "::",
		paths: func(r db.ReferenceGraphIndexRow) []string { return []string{r.Path, stripCrate(r.QualifiedName)} },
		alias: stripCrate},
	// npm: a declaration is "file:<its key>" ("file:index.d.ts::Button"),
	// and package.json's node maps the package's subpaths to their entry
	// files (".::*" is "file:index.d.ts::*"), extractNPM.
	{eco: EcosystemNPM, sep: "::",
		paths: func(r db.ReferenceGraphIndexRow) []string { return []string{"file:" + r.Key} },
		alias: func(s string) string { return s }},
	// PyPI: a declaration's dotted qualified name, with its module
	// ("requests.sessions.Session"); __init__ files list what their
	// package re-exports ("requests.Session", "requests.*").
	{eco: EcosystemPyPI, sep: ".",
		paths: func(r db.ReferenceGraphIndexRow) []string { return []string{r.QualifiedName} },
		alias: func(s string) string { return s }},
	// Maven: Java's and Kotlin's keys are package-qualified
	// ("org.slf4j.LoggerFactory.getLogger"), as tenants' uses name them.
	{eco: EcosystemMaven, sep: ".",
		paths: func(r db.ReferenceGraphIndexRow) []string { return []string{r.Key} },
		alias: func(s string) string { return s }},
	// NuGet: C# keys are file-based, so a declaration answers to its
	// qualified name ("Newtonsoft.Json.JsonConvert.SerializeObject").
	{eco: EcosystemNuGet, sep: ".",
		paths: func(r db.ReferenceGraphIndexRow) []string { return []string{r.QualifiedName} },
		alias: func(s string) string { return s }},
}

// runPathEcosystems runs the pass for each path ecosystem with a fetcher,
// or, without one, resolves against the graphs already fetched.
func (w *Worker) runPathEcosystems(ctx context.Context, graphs *codegraph.Service, tier Tier, private PrivateModules,
	budget int, pass *Pass) error {
	for _, pe := range pathEcosystems {
		fetcher := w.Packages[pe.eco]
		var wanted []wantedVersion
		if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
			rows, err := tx.Query(ctx, `SELECT package, version, uses FROM cb_reference_wanted($1)`, pe.eco)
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
			stale, err := tx.Q.StaleReferenceGraphs(ctx, db.StaleReferenceGraphsParams{Extractor: extract.Version, MaxRows: 20})
			for _, g := range stale {
				if name, ok := strings.CutPrefix(g.Repo, pe.eco+":"); ok && !containsVersion(wanted, name, g.Ref) {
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
				w.logger().Warn("reference fetch failed", "ecosystem", pe.eco, "package", v.Package, "version", v.Version, "err", err)
			case deferred:
				pass.Deferred++
			case fetched:
				pass.Fetched++
			}
		}
		if pe.eco == EcosystemMaven {
			if err := w.repointMaven(ctx, tier, pe, pass); err != nil {
				return err
			}
		}
	}
	return nil
}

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
	repo := pe.eco + ":" + v.Package
	var graph db.ReferenceGraphRow
	var state *db.ReferenceFetch
	err = postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		st, err := tx.Q.GetReferenceFetch(ctx, db.GetReferenceFetchParams{Ecosystem: pe.eco, Package: v.Package, Version: v.Version})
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
	if graph.HeadCommit == "" || graph.Extractor != extract.Version {
		if state != nil && state.Status == "failed" && state.NextAttemptAt != nil && time.Now().Before(*state.NextAttemptAt) {
			return false, true, nil
		}
		if *budget == 0 {
			return false, graph.HeadCommit == "", nil
		}
		*budget--
		id, err := w.fetchAndIngest(ctx, graphs, tier, pe.eco, v, repo, graph.HeadCommit,
			func(ctx context.Context) (*GoModule, error) { return fetcher.Fetch(ctx, v.Package, v.Version) })
		if err != nil {
			w.recordFailure(ctx, tier, pe.eco, v, err)
			return false, false, err
		}
		graph.ID, fetched = id, true
	}
	if graph.ID == uuid.Nil {
		return fetched, false, nil
	}
	err = postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		mark := db.MarkExternalRefsParams{Ecosystem: pe.eco, Package: v.Package, Version: v.Version}
		if fetched {
			if _, err := tx.Q.MarkExternalRefs(ctx, mark); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT t FROM cb_reference_targets($1, $2, $3) AS t`, pe.eco, v.Package, v.Version)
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
				if id, ok := ix.resolve(t); ok {
					ts, ns = append(ts, t), append(ns, id)
				}
			}
			if len(ts) > 0 {
				n, err := tx.Q.ResolveExternalRefsMap(ctx, db.ResolveExternalRefsMapParams{GraphID: graph.ID, Ecosystem: pe.eco,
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

// pathIndex maps the paths a package's users write to its graph's nodes.
type pathIndex struct {
	sep     string
	paths   map[string]uuid.UUID
	aliases [][2]string // re-exports, stripped; a glob ends in sep+"*"
}

// Kinds a path names before others of the same path (a type before an
// impl block of it, a module's items before the module).
var pathKindRank = map[string]int{"struct": 0, "enum": 0, "trait": 0, "union": 0, "type_alias": 0, "function": 0,
	"constant": 0, "variable": 0, "macro": 0, "class": 0, "interface": 0, "method": 1, "field": 1}

func newPathIndex(pe pathEcosystem, rows []db.ReferenceGraphIndexRow) *pathIndex {
	ix := &pathIndex{sep: pe.sep, paths: map[string]uuid.UUID{}}
	rank := map[string]int{}
	for _, r := range rows {
		if list, ok := r.Reexports.([]any); ok {
			for _, p := range list {
				pair, ok := p.([]any)
				if !ok || len(pair) != 2 {
					continue
				}
				a, _ := pair[0].(string)
				b, _ := pair[1].(string)
				if a, b = pe.alias(a), pe.alias(b); a != "" && b != "" {
					ix.aliases = append(ix.aliases, [2]string{a, b})
				}
			}
		}
		if r.Kind == "file" || r.Kind == "package" {
			continue
		}
		for _, q := range pe.paths(r) {
			if q == "" {
				continue
			}
			k, ok := pathKindRank[r.Kind]
			if !ok {
				k = 2
			}
			if prev, seen := rank[q]; !seen || k < prev {
				ix.paths[q], rank[q] = r.ID, k
			}
		}
	}
	return ix
}

// resolve finds target's node, through re-exports up to a few deep.
func (ix *pathIndex) resolve(target string) (uuid.UUID, bool) { return ix.resolveDepth(target, 0) }

func (ix *pathIndex) resolveDepth(t string, depth int) (uuid.UUID, bool) {
	if id, ok := ix.paths[t]; ok {
		return id, true
	}
	if depth >= 6 {
		return uuid.Nil, false
	}
	for _, a := range ix.aliases {
		from, to := a[0], a[1]
		var next string
		switch {
		case from == "*" || strings.HasSuffix(from, ix.sep+"*"):
			pf := strings.TrimSuffix(strings.TrimSuffix(from, "*"), ix.sep)
			pt := strings.TrimSuffix(strings.TrimSuffix(to, "*"), ix.sep)
			rest := t
			if pf != "" {
				r, ok := strings.CutPrefix(t, pf+ix.sep)
				if !ok {
					continue
				}
				rest = r
			}
			next = rest
			if pt != "" {
				next = pt + ix.sep + rest
			}
		case t == from:
			next = to
		case strings.HasPrefix(t, from+ix.sep):
			next = to + strings.TrimPrefix(t, from)
		default:
			continue
		}
		if next == t || next == "" {
			continue
		}
		if id, ok := ix.resolveDepth(next, depth+1); ok {
			return id, true
		}
	}
	return uuid.Nil, false
}
