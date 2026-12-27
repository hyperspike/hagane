package reference

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/secrets"
)

// The reference worker (docs/decisions/reference-graphs.md, build order
// step 4): it finds the Go dependency versions tenants' code uses through
// external references, fetches and verifies the packages those uses name,
// ingests them into the public reference tier with their source, and
// resolves the uses to the new nodes. It connects as codeboard_reference,
// which writes the tier and nothing else.

// ModuleFetcher fetches and extracts one module version's packages
// (GoFetcher; a fake in tests).
type ModuleFetcher interface {
	Fetch(ctx context.Context, modPath, version string, packages []string, want string) (*GoModule, error)
}

// Worker runs passes over unresolved Go external references.
type Worker struct {
	Pool    *pgxpool.Pool // codeboard_reference
	Fetcher ModuleFetcher
	Log     *slog.Logger
	// Observe, when set, runs each of Run's passes (pass), to time, count
	// or trace it; hagane serve sets it. A pass with no tier to work on
	// isn't a failure to it.
	Observe func(ctx context.Context, pass func(context.Context) error) error
	// Packages fetch whole packages for the ecosystems whose uses resolve
	// by path, by ecosystem (pathworker.go); one left out is only resolved
	// against graphs already fetched.
	Packages map[string]PackageFetcher
	// MaxFetches bounds the archives fetched in one pass per ecosystem
	// (default 20).
	MaxFetches int
	// Advisories, when set, imports OSV's bulk downloads daily
	// (advisories.go).
	Advisories *Advisories
	// Private, in GOPRIVATE syntax, lists modules that are never fetched,
	// whatever the organizations list: Hagane's own host, whose modules
	// are its repos.
	Private string
	// PruneAfter, when positive, removes the dependency versions no
	// tenant's graph needs, once their graph is that old (prune.go).
	PruneAfter time.Duration

	lastPass  atomic.Int64 // unix nanoseconds
	lastPrune time.Time
	// repointChecked are the (version, sibling graph) pairs repointMaven
	// has checked, so a pass does not check them again.
	repointChecked map[string]bool
}

// LastPass is when the last pass completed (zero before the first).
func (w *Worker) LastPass() time.Time {
	if n := w.lastPass.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

// Run runs a pass every interval until ctx ends. A failed pass is logged
// and retried at the next tick.
func (w *Worker) Run(ctx context.Context, interval time.Duration) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		var (
			pass Pass
			err  error
		)
		run := func(ctx context.Context) error {
			pass, err = w.RunOnce(ctx)
			if errors.Is(err, ErrNoTier) {
				return nil
			}
			return err
		}
		if w.Observe != nil {
			_ = w.Observe(ctx, run)
		} else {
			_ = run(ctx)
		}
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, ErrNoTier):
			w.logger().Warn("reference worker idle", "err", err)
			w.lastPass.Store(time.Now().UnixNano())
		case err != nil:
			w.logger().Error("reference pass failed", "err", err)
		default:
			w.lastPass.Store(time.Now().UnixNano())
			if pass.Versions > 0 || pass.ResolveOnly > 0 || pass.Pruned > 0 {
				w.logger().Info("reference pass", "versions", pass.Versions, "resolve_only", pass.ResolveOnly,
					"fetched", pass.Fetched, "failed", pass.Failed, "private", pass.Private, "deferred", pass.Deferred,
					"resolved", pass.Resolved, "missed", pass.Missed, "pruned", pass.Pruned)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Pass reports one pass.
type Pass struct {
	Versions int `json:"versions"` // dependency versions with uses to look up
	// ResolveOnly are versions resolved into graphs the tier already has,
	// for repositories that do not fetch dependencies (migration 00050).
	ResolveOnly int `json:"resolve_only"`
	Fetched     int `json:"fetched"` // archives fetched and ingested
	Failed      int `json:"failed"`
	// Private are versions skipped because an organization lists the
	// module as private; Deferred those waiting out a failure's back-off
	// or this pass's fetch budget.
	Private  int   `json:"private"`
	Deferred int   `json:"deferred"`
	Resolved int64 `json:"resolved"` // uses resolved
	Missed   int64 `json:"missed"`   // uses looked up and not found
	// Via are versions wanted because dependency graphs tenants reach use
	// them, at the versions those tenants are at.
	Via int `json:"via"`
	// BOMs are Maven BOMs and parent POMs read; Versioned the Maven uses
	// they gave a version (bomworker.go).
	BOMs      int   `json:"boms"`
	Versioned int64 `json:"versioned"`
	// Repointed are Maven uses moved to the artifact that has them
	// (repoint.go).
	Repointed int64 `json:"repointed"`
	// Advisories are OSV records imported (advisories.go).
	Advisories int `json:"advisories"`
	// Pruned are dependency versions removed as unused (prune.go).
	Pruned int `json:"pruned"`
}

const maxSourceBytes = 1 << 20

// RunOnce runs one pass.
func (w *Worker) RunOnce(ctx context.Context) (Pass, error) {
	var pass Pass
	tier, err := LoadTier(ctx, w.Pool)
	if err != nil {
		return pass, err
	}
	private, err := LoadPrivateModules(ctx, w.Pool)
	if err != nil {
		return pass, err
	}
	if w.Private != "" {
		private[uuid.Nil] = w.Private
	}
	// Before anything is fetched or extracted again: an unused version
	// isn't.
	if err := w.runPrune(ctx, tier, &pass); err != nil {
		return pass, err
	}
	var wanted []wantedVersion
	if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		// Not through sqlc, which cannot type a set-returning function.
		rows, err := tx.Query(ctx, `SELECT package, version, dirs, uses FROM cb_reference_wanted_go()`)
		if err != nil {
			return err
		}
		wanted, err = pgx.CollectRows(rows, pgx.RowToStructByPos[wantedVersion])
		return err
	}); err != nil {
		return pass, err
	}
	// Graphs an older extractor built are extracted again, with the
	// packages they have, when something still needs them as pruning
	// counts it (migration 00068): a rebuild restarts a graph's idle time,
	// so rebuilding unused graphs would keep them from ever going.
	if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		stale, err := staleGraphs(ctx, tx)
		for _, g := range stale {
			mod, ok := strings.CutPrefix(g.Repo, EcosystemGo+":")
			if !ok || slices.ContainsFunc(wanted, func(v wantedVersion) bool { return v.Package == mod && v.Version == g.Ref }) {
				continue
			}
			wanted = append(wanted, wantedVersion{Package: mod, Version: g.Ref})
		}
		return err
	}); err != nil {
		return pass, err
	}
	// Packages the dependency graphs tenants reach use in turn, at the
	// versions those tenants require (migration 00045), so advisory
	// matching can walk from tenant code through one dependency into
	// another (docs/decisions/dependency-advisories.md).
	if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		rows, err := tx.Query(ctx, `SELECT package, version, dirs FROM cb_reference_wanted_go_via()`)
		if err != nil {
			return err
		}
		via, err := pgx.CollectRows(rows, pgx.RowToStructByPos[viaVersion])
		for _, v := range via {
			pass.Via++
			i := slices.IndexFunc(wanted, func(x wantedVersion) bool { return x.Package == v.Package && x.Version == v.Version })
			if i < 0 {
				wanted = append(wanted, wantedVersion{Package: v.Package, Version: v.Version, Dirs: v.Dirs})
				continue
			}
			for _, d := range v.Dirs {
				if !slices.Contains(wanted[i].Dirs, d) {
					wanted[i].Dirs = append(wanted[i].Dirs, d)
				}
			}
		}
		return err
	}); err != nil {
		return pass, err
	}
	// Versions asked for by upgrade impact (migration 00036), with the
	// package directories the asking graph uses.
	requested := map[[2]string]bool{}
	if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		reqs, err := tx.Q.ReferenceRequests(ctx, EcosystemGo)
		for _, r := range reqs {
			requested[[2]string{r.Package, r.Version}] = true
			i := slices.IndexFunc(wanted, func(v wantedVersion) bool { return v.Package == r.Package && v.Version == r.Version })
			if i < 0 {
				wanted = append(wanted, wantedVersion{Package: r.Package, Version: r.Version, Dirs: r.Dirs})
				continue
			}
			for _, d := range r.Dirs {
				if !slices.Contains(wanted[i].Dirs, d) {
					wanted[i].Dirs = append(wanted[i].Dirs, d)
				}
			}
		}
		return err
	}); err != nil {
		return pass, err
	}
	pass.Versions = len(wanted)
	budget := w.MaxFetches
	if budget <= 0 {
		budget = 20
	}
	goBudget := budget
	if w.Fetcher == nil {
		goBudget = 0 // fetching is off: resolve against graphs already fetched
	}
	graphs := codegraph.NewService(w.Pool)
	for _, v := range wanted {
		if err := ctx.Err(); err != nil {
			return pass, err
		}
		// A request is done once tried, fetched or not: a failure is in
		// reference_fetches, and asking again files it again (backed off).
		// Kept, failed requests would hold up those behind them for good.
		done := func() {
			if !requested[[2]string{v.Package, v.Version}] {
				return
			}
			if derr := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
				return tx.Q.DeleteReferenceRequest(ctx, db.DeleteReferenceRequestParams{Ecosystem: EcosystemGo,
					Package: v.Package, Version: v.Version})
			}); derr != nil {
				w.logger().Warn("delete reference request", "err", derr)
			}
		}
		if private.Private(v.Package) {
			pass.Private++
			done()
			continue
		}
		fetched, deferred, err := w.version(ctx, graphs, tier, v, &goBudget, &pass)
		if !deferred {
			done()
		}
		switch {
		case err != nil:
			pass.Failed++
			w.logger().Warn("reference fetch failed", "module", v.Package, "version", v.Version, "err", err)
		case deferred:
			pass.Deferred++
		case fetched:
			pass.Fetched++
		}
	}
	// Uses still unresolved whose versions the tier has, whichever
	// repository's turn fetched them: resolved, never fetched (00050).
	var resolvable []wantedVersion
	if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		rows, err := tx.Query(ctx, `SELECT package, version, dirs, uses FROM cb_reference_resolvable_go()`)
		if err != nil {
			return err
		}
		resolvable, err = pgx.CollectRows(rows, pgx.RowToStructByPos[wantedVersion])
		return err
	}); err != nil {
		return pass, err
	}
	for _, v := range resolvable {
		if err := ctx.Err(); err != nil {
			return pass, err
		}
		if private.Private(v.Package) {
			continue
		}
		v.ResolveOnly = true
		pass.ResolveOnly++
		if _, _, err := w.version(ctx, graphs, tier, v, &goBudget, &pass); err != nil {
			pass.Failed++
			w.logger().Warn("reference resolve failed", "module", v.Package, "version", v.Version, "err", err)
		}
	}
	// Maven BOMs first: the versions they give are looked up below.
	if err := w.runMavenBOMs(ctx, tier, private, &budget, &pass); err != nil {
		return pass, err
	}
	// Ecosystems whose uses resolve by path (pathworker.go).
	if err := w.runPathEcosystems(ctx, graphs, tier, private, budget, &pass); err != nil {
		return pass, err
	}
	if err := w.runAdvisories(ctx, tier, &pass); err != nil {
		return pass, err
	}
	return pass, nil
}

// viaVersion is a Go version dependency graphs use in turn, with the
// package directories not yet fetched (migration 00045).
type viaVersion struct {
	Package, Version string
	Dirs             []string
}

// wantedVersion is a Go dependency version with uses to look up, and the
// package directories they name (migration 00032, cb_reference_wanted_go).
type wantedVersion struct {
	Package, Version string
	Dirs             []string
	Uses             int64
	// ResolveOnly resolves uses into the graph the tier has, as it is:
	// nothing is fetched or re-extracted (cb_reference_resolvable_go).
	ResolveOnly bool `db:"-"`
}

// version brings one dependency version's graph up to the packages its
// uses name, then resolves the uses.
func (w *Worker) version(ctx context.Context, graphs *codegraph.Service, tier Tier, v wantedVersion,
	budget *int, pass *Pass) (fetched, deferred bool, err error) {
	repo := EcosystemGo + ":" + v.Package
	var graph db.ReferenceGraphRow
	var have []string
	var state *db.ReferenceFetch
	err = postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		st, err := tx.Q.GetReferenceFetch(ctx, db.GetReferenceFetchParams{Ecosystem: EcosystemGo, Package: v.Package, Version: v.Version})
		switch {
		case err == nil:
			state = &st
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		graph, err = tx.Q.ReferenceGraph(ctx, db.ReferenceGraphParams{OrgID: tier.OrgID, Repo: repo, Ref: v.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		have, err = tx.Q.ReferenceGraphPackages(ctx, graph.ID)
		return err
	})
	if err != nil {
		return false, false, err
	}
	stale := graph.HeadCommit != "" && graph.Extractor != extract.Version
	if graph.HeadCommit == "" {
		have = nil // created but never ingested
	}
	known := map[string]bool{}
	for _, p := range have {
		known[p] = true
	}
	if state != nil {
		for _, p := range state.Missing {
			known[p] = true
		}
	}
	var need []string
	for _, d := range v.Dirs {
		ip := v.Package
		if d != "." {
			ip += "/" + d
		}
		if !known[ip] {
			need = append(need, ip)
		}
	}
	if (len(need) > 0 || stale && len(have) > 0) && !v.ResolveOnly {
		if state != nil && state.Status == "failed" && state.NextAttemptAt != nil && time.Now().Before(*state.NextAttemptAt) {
			return false, true, nil
		}
		if *budget == 0 {
			return false, true, nil
		}
		*budget--
		packages := slices.Sorted(slices.Values(append(slices.Clone(have), need...)))
		graphID, err := w.fetchAndIngest(ctx, graphs, tier, EcosystemGo, v, repo, graph.HeadCommit,
			func(ctx context.Context) (*GoModule, error) {
				return w.Fetcher.Fetch(ctx, v.Package, v.Version, packages, "")
			})
		if err != nil {
			w.recordFailure(ctx, tier, EcosystemGo, v, err)
			return false, false, err
		}
		graph.ID, fetched = graphID, true
	}
	if graph.ID == uuid.Nil {
		return fetched, false, nil
	}
	err = postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		mark := db.MarkExternalRefsParams{Ecosystem: EcosystemGo, Package: v.Package, Version: v.Version}
		if fetched {
			// The graph grew: uses missed before may resolve now.
			if _, err := tx.Q.MarkExternalRefs(ctx, mark); err != nil {
				return err
			}
		}
		n, err := tx.Q.ResolveExternalRefs(ctx, db.ResolveExternalRefsParams{GraphID: graph.ID, Ecosystem: EcosystemGo,
			Package: v.Package, Version: v.Version})
		if err != nil {
			return err
		}
		pass.Resolved += n
		mark.Attempted = true
		m, err := tx.Q.MarkExternalRefs(ctx, mark)
		pass.Missed += m
		return err
	})
	return fetched, false, err
}

// fetchAndIngest fetches v with fetch, stores its source in the tier, and
// replaces the version's graph with it.
func (w *Worker) fetchAndIngest(ctx context.Context, graphs *codegraph.Service, tier Tier, eco string, v wantedVersion,
	repo, head string, fetch func(context.Context) (*GoModule, error)) (uuid.UUID, error) {
	m, err := fetch(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	if err := w.storeSource(ctx, tier, repo, m); err != nil {
		return uuid.Nil, err
	}
	// A commit id for the graph's log: the archive and what was taken
	// from it, so a fetch of more packages is a new commit.
	sum := sha256.Sum256([]byte(m.Hash + "\x00" + extract.Version + "\x00" + strings.Join(m.Packages, ",")))
	in := codegraph.IngestInput{Repo: repo, Ref: v.Version,
		Commit: hex.EncodeToString(sum[:20]), BaseCommit: head, Full: true, Extractor: extract.Version, Files: m.Files}
	res, err := graphs.IngestReference(ctx, tier.PrincipalID, tier.OrgID, in)
	if err != nil {
		return uuid.Nil, fmt.Errorf("ingest %s@%s: %w", v.Package, v.Version, err)
	}
	// Callback summaries: which callback fields each exported function
	// may end up invoking, for the graph worker's through edges.
	var summaries int64
	if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		if err := tx.Q.DeleteCallbackSummaries(ctx, res.GraphID); err != nil {
			return err
		}
		if summaries, err = tx.Q.InsertCallbackSummaries(ctx, res.GraphID); err != nil {
			return err
		}
		_, err = tx.Q.TouchReferenceUsers(ctx, res.GraphID)
		return err
	}); err != nil {
		return uuid.Nil, fmt.Errorf("callback summaries of %s@%s: %w", v.Package, v.Version, err)
	}
	missing := m.Missing
	if missing == nil {
		missing = []string{}
	}
	verified := m.Verified
	var licence *string
	if m.Licence != "" {
		licence = &m.Licence
	}
	err = postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		return tx.Q.RecordReferenceFetchOK(ctx, db.RecordReferenceFetchOKParams{Ecosystem: eco, Package: v.Package,
			Version: v.Version, Hash: &m.Hash, Verified: &verified, Missing: missing, Licence: licence})
	})
	w.logger().Info("reference graph ingested", "module", v.Package, "version", v.Version, "packages", len(m.Packages),
		"missing", len(m.Missing), "nodes", res.NodesWritten, "callback_summaries", summaries, "verified", m.Verified)
	return res.GraphID, err
}

// storeSource stores the extracted files' text, redacted, in the tier and
// names it on each file node (attrs.blob), as clients do in full mode.
// A file that is not text, too large, or still scans as holding a
// credential after redaction is not stored.
func (w *Worker) storeSource(ctx context.Context, tier Tier, repo string, m *GoModule) error {
	id := codegraph.ReferenceRepoID(tier.OrgID, repo)
	return postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		// The blobs are the repo's (migration 00061), so it exists first.
		if err := tx.Q.EnsureCodeRepo(ctx, db.EnsureCodeRepoParams{ID: id, OrgID: tier.OrgID, Name: repo, CreatedBy: tier.PrincipalID}); err != nil {
			return err
		}
		for i := range m.Files {
			f := &m.Files[i]
			b, ok := m.Source[f.Path]
			if !ok || len(b) > maxSourceBytes || !utf8.Valid(b) || slices.Contains(b, 0) {
				continue
			}
			red, _ := secrets.Redact(string(b))
			if len(secrets.Scan(map[string]string{"file": red})) > 0 {
				continue
			}
			content := []byte(red)
			if _, err := tx.Q.InsertCodeBlob(ctx, db.InsertCodeBlobParams{RepoID: id, OrgID: tier.OrgID,
				Content: content, CreatedBy: tier.PrincipalID}); err != nil {
				return err
			}
			sum := sha256.Sum256(content)
			for j := range f.Nodes {
				if n := &f.Nodes[j]; n.Kind == "file" && n.Key == f.Path {
					if n.Attrs == nil {
						n.Attrs = map[string]any{}
					}
					n.Attrs["blob"] = hex.EncodeToString(sum[:])
				}
			}
		}
		return nil
	})
}

func (w *Worker) recordFailure(ctx context.Context, tier Tier, eco string, v wantedVersion, cause error) {
	msg := cause.Error()
	if len(msg) > 2000 {
		msg = strings.ToValidUTF8(msg[:2000], "")
	}
	if err := postgres.WithTx(ctx, w.Pool, tier.PrincipalID, func(tx postgres.Tx) error {
		return tx.Q.RecordReferenceFetchFailed(ctx, db.RecordReferenceFetchFailedParams{Ecosystem: eco,
			Package: v.Package, Version: v.Version, LastError: &msg})
	}); err != nil {
		w.logger().Warn("record reference fetch failure", "err", err)
	}
}

func (w *Worker) logger() *slog.Logger {
	if w.Log == nil {
		return slog.Default()
	}
	return w.Log
}

// staleGraph is a tier graph an older extractor built (cb_reference_stale).
type staleGraph struct {
	Repo string
	Ref  string
}

// staleGraphs is up to 20 tier graphs, of any ecosystem, that an older
// extractor built and something still needs, to extract again.
func staleGraphs(ctx context.Context, tx postgres.Tx) ([]staleGraph, error) {
	rows, err := tx.Query(ctx, `SELECT repo, ref FROM cb_reference_stale($1, $2)`, extract.Version, 20)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[staleGraph])
}
