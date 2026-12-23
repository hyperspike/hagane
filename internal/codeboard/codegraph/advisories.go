package codegraph

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/advisory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Advisory matching (docs/decisions/dependency-advisories.md): which OSV
// advisories affect the versions a graph's dependencies are at, and how
// far the graph's code reaches into them. Each match states the level it
// reached, exactly, and why it went no further:
//
//   - pinned: a version of the dependency the graph is at falls in an
//     affected range. The versions are the ones the lockfiles lock (Go:
//     the ones go.mod requires, since go.sum keeps old ones), else those
//     its uses carry (a BOM's managed version, a Gradle declaration), else
//     an exact declared one.
//   - imported: the graph's code imports the dependency, or uses it.
//   - reachable: the advisory names vulnerable declarations, and a use
//     resolves to one, or to a declaration of the dependency's graph that
//     reaches one over calls and references within it, or to one that
//     reaches one through other dependencies: a dependency the graph is at
//     whose own uses of the vulnerable one reach it, and so on (via). A
//     dependency no code of the graph uses directly (a Go "// indirect"
//     requirement, a transitive lockfile entry) can be reachable this way.
//
// Matches are computed when asked, from the graph's dependency nodes and
// external references, so no tenant table derives from the advisories.

const (
	maxAdvisoryMatches = 500
	maxReachDepth      = 8
	maxReachNodes      = 50_000
	maxReachUses       = 20
	maxUsageSites      = 50
	// maxViaHops bounds the dependencies a path goes through between the
	// graph's code and the vulnerable dependency.
	maxViaHops = 6
	maxViaRefs = 20_000
)

// askedFor ends a reason a match is pending; notFetched and noRequest's
// reason replace it when no request may be filed.
const (
	askedFor   = "has been asked for them"
	notFetched = "isn't fetched, because "
)

// Levels, weakest first.
const (
	LevelPinned    = "pinned"
	LevelImported  = "imported"
	LevelReachable = "reachable"
)

var levelRank = map[string]int{LevelPinned: 1, LevelImported: 2, LevelReachable: 3}

// codeLanguages are the languages whose files' imports are code, not
// manifests.
var codeLanguages = []string{"go", "rust", "typescript", "javascript", "tsx", "jsx", "python", "java", "kotlin", "csharp",
	"svelte", "vue", "astro"}

// AdvisoryInput filters a report.
type AdvisoryInput struct {
	// Advisory is an OSV id or an alias (CVE-..., GHSA-...).
	Advisory string
	// Dependency is "ecosystem:name".
	Dependency string
	// MinLevel is pinned (default), imported or reachable.
	MinLevel string
	Limit    int
}

// AdvisoryReport is the matches, worst first.
type AdvisoryReport struct {
	Matches []AdvisoryMatch `json:"matches"`
	// Dependencies are the dependency nodes checked; Sources when each
	// ecosystem's advisories were last imported.
	Dependencies int               `json:"dependencies_checked"`
	Sources      map[string]string `json:"advisories_imported,omitempty"`
	Note         string            `json:"note,omitempty"`
	Truncated    bool              `json:"truncated,omitempty"`
	// Usage is, by ecosystem:name, where the graph's code imports and uses
	// the dependencies the matches count imports or uses of, at most
	// maxUsageSites of each.
	Usage map[string]DependencyUsage `json:"usage,omitempty"`
}

// DependencyUsage is where a graph's code imports and uses a dependency.
type DependencyUsage struct {
	Imports []AdvisorySite `json:"imports"`
	Uses    []AdvisorySite `json:"uses"`
}

// AdvisorySite is a node of the graph that imports or uses a dependency.
type AdvisorySite struct {
	Node string `json:"node"`
	Kind string `json:"node_kind"`
	File string `json:"file"`
	Line int    `json:"line,omitempty"`
	// Use, Target, Version and Resolved describe a use: its kind (calls,
	// references, binds), the symbol it names, the dependency version it
	// is of, and the dependency graph's node it resolved to.
	Use      string `json:"use,omitempty"`
	Target   string `json:"target,omitempty"`
	Version  string `json:"version,omitempty"`
	Resolved string `json:"resolves_to,omitempty"`
}

// AdvisoryMatch is one advisory affecting one version of a dependency.
type AdvisoryMatch struct {
	Advisory string   `json:"advisory"`
	Aliases  []string `json:"aliases,omitempty"`
	Summary  string   `json:"summary,omitempty"`
	Severity string   `json:"severity,omitempty"`
	Scores   []string `json:"scores,omitempty"`
	URL      string   `json:"url"`
	Dep      string   `json:"dependency"`
	Version  string   `json:"version"`
	// VersionFrom says where the version came from: locked, required (Go),
	// used (a use's version: a BOM's, a Gradle declaration) or declared.
	VersionFrom string `json:"version_from"`
	Fixed       string `json:"fixed,omitempty"`
	Level       string `json:"level"`
	// Why says why the match went no further than its level.
	Why     string          `json:"why_not_further,omitempty"`
	Imports int64           `json:"imports,omitempty"`
	Uses    int64           `json:"uses,omitempty"`
	Symbols []string        `json:"vulnerable_symbols,omitempty"`
	Reach   []AdvisoryReach `json:"reaching_uses,omitempty"`
	// Via are the dependencies a reachable path goes through, from the one
	// the graph's code uses (reaching_uses resolve into it) towards the
	// vulnerable one, at the versions the graph is at. Empty when the
	// graph's code uses the vulnerable dependency itself.
	Via []AdvisoryHop `json:"via,omitempty"`
	// Unparsed: a version could not be compared, so the advisory may or
	// may not apply; it is reported, never guessed.
	Unparsed bool `json:"unparsed,omitempty"`
	// Pending: the reference tier lacks the packages the vulnerable
	// symbols are in, and has been asked for them; ask again shortly.
	Pending bool `json:"pending,omitempty"`
}

// advisoryRequest is a dependency version's package directories to ask
// the reference worker for.
type advisoryRequest struct {
	eco, name, version string
	dirs               []string
}

// AdvisoryHop is a dependency a reachable path goes through.
type AdvisoryHop struct {
	// Dependency is ecosystem:name@version.
	Dependency string `json:"dependency"`
	// Provenance of its uses of the next dependency on the path: extracted
	// when they were extracted against the version the graph is at,
	// inferred when against another one (the minimum its own manifest
	// asks for) and matched by key at the graph's version.
	Provenance string `json:"provenance"`
}

// AdvisoryReach is a use in the graph that reaches a vulnerable symbol.
type AdvisoryReach struct {
	Node   string `json:"node"`
	Kind   string `json:"node_kind"`
	File   string `json:"file"`
	Line   int    `json:"line,omitempty"`
	Target string `json:"resolves_to"`
	// Direct: the use resolves to a vulnerable symbol itself, not to a
	// declaration that reaches one.
	Direct bool `json:"direct,omitempty"`
}

// refUsage counts a dependency version's uses and how many resolved.
type refUsage struct{ uses, resolved int64 }

type depVersion struct {
	version, from string
}

// Advisories reports the advisories affecting the dependencies of the
// graph ref selects, as p.
func (s *Service) Advisories(ctx context.Context, p access.Caller, ref GraphRef, in AdvisoryInput) (Graph, AdvisoryReport, error) {
	out := AdvisoryReport{Matches: []AdvisoryMatch{}}
	minRank := 1
	if in.MinLevel != "" {
		r, ok := levelRank[in.MinLevel]
		if !ok {
			return Graph{}, out, invalidf("min_level is pinned, imported or reachable")
		}
		minRank = r
	}
	limit := in.Limit
	if limit <= 0 || limit > maxAdvisoryMatches {
		limit = 100
	}
	var depEco, depName string
	if in.Dependency != "" {
		var ok bool
		if depEco, depName, ok = strings.Cut(strings.TrimSpace(in.Dependency), ":"); !ok || depName == "" {
			return Graph{}, out, invalidf("dependency must be ecosystem:name, e.g. maven:org.apache.logging.log4j:log4j-core")
		}
	}
	wantAdv := strings.ToUpper(strings.TrimSpace(in.Advisory))
	var requests []advisoryRequest
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		if g.reference {
			return invalidf("advisories are about a repository's graph; name its scope, repo and ref, not a dependency")
		}
		srcs, err := q.AdvisorySources(ctx)
		if err != nil {
			return err
		}
		out.Sources = map[string]string{}
		for _, src := range srcs {
			if src.ImportedAt != nil {
				out.Sources[src.Ecosystem] = src.ImportedAt.UTC().Format(time.RFC3339)
			}
		}
		if len(out.Sources) == 0 {
			out.Note = "no advisories have been imported yet: the reference worker imports OSV daily, or run " +
				"`codeboard reference advisories import`"
		}
		deps, err := q.GraphDependencyNodes(ctx, g.ID)
		if err != nil {
			return err
		}
		refs, err := q.GraphExternalRefVersions(ctx, g.ID)
		if err != nil {
			return err
		}
		used := map[string]map[string]refUsage{} // eco:name -> version -> counts
		usesOf := map[string]int64{}
		for _, r := range refs {
			k := r.Ecosystem + ":" + r.Package
			if used[k] == nil {
				used[k] = map[string]refUsage{}
			}
			used[k][r.Version] = refUsage{r.Uses, r.Resolved}
			usesOf[k] += r.Uses
		}
		type dep struct {
			id         uuid.UUID
			eco, name  string
			normalized string
			versions   []depVersion
			indirect   bool
		}
		var checked []dep
		var ids []uuid.UUID
		var keys, names []string
		// at is the versions every dependency is at, for walks through them.
		at := map[string][]string{}
		for _, d := range deps {
			var attrs map[string]any
			if json.Unmarshal(d.Attrs, &attrs) != nil {
				continue
			}
			eco, _ := attrs["ecosystem"].(string)
			x := dep{id: d.ID, eco: eco, name: d.Name, normalized: advisory.NormalizeName(eco, d.Name)}
			x.versions = versionsOf(eco, attrs, used[eco+":"+d.Name])
			for _, v := range x.versions {
				at[eco+":"+d.Name] = append(at[eco+":"+d.Name], v.version)
			}
			if direct, ok := attrs["direct"].(bool); ok && !direct {
				x.indirect = true
			}
			if depEco != "" && (eco != depEco || !strings.EqualFold(d.Name, depName)) {
				continue
			}
			if len(x.versions) == 0 {
				continue
			}
			checked = append(checked, x)
			ids = append(ids, d.ID)
			keys, names = append(keys, eco+":"+x.normalized), append(names, x.normalized)
		}
		out.Dependencies = len(checked)
		via := newViaWalker(q, g, at)
		if len(checked) == 0 {
			return nil
		}
		imports := map[uuid.UUID]int64{}
		rows, err := q.CodeImportsOfDependencies(ctx, db.CodeImportsOfDependenciesParams{GraphID: g.ID, Deps: ids, Languages: codeLanguages})
		if err != nil {
			return err
		}
		for _, r := range rows {
			imports[r.Dst] = r.Imports
		}
		advs, err := q.AdvisoriesForPackages(ctx, db.AdvisoriesForPackagesParams{Packages: names, Keys: keys})
		if err != nil {
			return err
		}
		byPkg := map[string][]db.AdvisoriesForPackagesRow{}
		for _, a := range advs {
			if wantAdv != "" && !strings.EqualFold(a.ID, wantAdv) && !slices.ContainsFunc(a.Aliases, func(x string) bool { return strings.EqualFold(x, wantAdv) }) {
				continue
			}
			byPkg[a.Ecosystem+":"+a.Package] = append(byPkg[a.Ecosystem+":"+a.Package], a)
		}
		for _, d := range checked {
			for _, a := range byPkg[d.eco+":"+d.normalized] {
				var ranges []advisory.Range
				_ = json.Unmarshal(a.Ranges, &ranges)
				for _, v := range d.versions {
					hit, ok := advisory.Affects(d.eco, v.version, ranges, a.Versions)
					if !hit && ok {
						continue
					}
					m := AdvisoryMatch{Advisory: a.ID, Aliases: a.Aliases, Summary: a.Summary, Severity: a.DatabaseSeverity,
						URL: "https://osv.dev/vulnerability/" + a.ID, Dep: d.eco + ":" + d.name, Version: v.version,
						VersionFrom: v.from, Level: LevelPinned, Unparsed: !ok, Symbols: a.Symbols}
					if hit {
						m.Fixed = advisory.Fixed(d.eco, v.version, ranges)
					}
					var sev []advisory.Severity
					if json.Unmarshal(a.Severity, &sev) == nil {
						for _, x := range sev {
							m.Scores = append(m.Scores, x.Type+" "+x.Score)
						}
					}
					m.Imports, m.Uses = imports[d.id], usesOf[d.eco+":"+d.name]
					switch {
					case !hit:
						m.Why = "the version could not be compared with the advisory's ranges"
					case m.Imports == 0 && m.Uses == 0:
						if d.indirect {
							m.Why = "no code in this graph imports or uses it; other dependencies require it"
						} else {
							m.Why = "no code in this graph imports or uses it (a lockfile or manifest entry only)"
						}
						req, err := via.reachVia(ctx, d.eco, d.name, v.version, &m)
						if err != nil {
							return err
						}
						if req != nil {
							requests = append(requests, *req)
						}
					default:
						m.Level = LevelImported
						req, err := s.reach(ctx, q, g, d.eco, d.name, v.version, used[d.eco+":"+d.name][v.version].resolved, &m)
						if err != nil {
							return err
						}
						if req != nil {
							requests = append(requests, *req)
						}
						if m.Level != LevelReachable && len(m.Symbols) > 0 {
							// The graph's own uses do not reach it; other
							// dependencies' may. The direct uses' reason
							// stands when they do not either.
							why := m.Why
							if _, err := via.reachVia(ctx, d.eco, d.name, v.version, &m); err != nil {
								return err
							}
							if m.Level != LevelReachable {
								m.Why = why
							}
						}
					}
					if levelRank[m.Level] >= minRank {
						out.Matches = append(out.Matches, m)
					}
				}
			}
		}
		// Where the graph's code imports and uses each dependency a match
		// counts imports or uses of, for the counts to open on.
		for _, d := range checked {
			k := d.eco + ":" + d.name
			if _, done := out.Usage[k]; done || !slices.ContainsFunc(out.Matches, func(m AdvisoryMatch) bool {
				return m.Dep == k && (m.Imports > 0 || m.Uses > 0)
			}) {
				continue
			}
			u := DependencyUsage{Imports: []AdvisorySite{}, Uses: []AdvisorySite{}}
			if imports[d.id] > 0 {
				rows, err := q.CodeImportSitesOfDependency(ctx, db.CodeImportSitesOfDependencyParams{GraphID: g.ID, Dep: d.id,
					Languages: codeLanguages, MaxRows: maxUsageSites})
				if err != nil {
					return err
				}
				for _, r := range rows {
					u.Imports = append(u.Imports, AdvisorySite{Node: r.Key, Kind: r.Kind, File: r.FilePath, Line: int(r.Line)})
				}
			}
			if usesOf[k] > 0 {
				rows, err := q.UseSitesOfPackage(ctx, db.UseSitesOfPackageParams{GraphID: g.ID, Ecosystem: d.eco, Package: d.name,
					MaxRows: maxUsageSites})
				if err != nil {
					return err
				}
				for _, r := range rows {
					site := AdvisorySite{Node: r.Key, Kind: r.NodeKind, File: r.FilePath, Line: int(r.Line), Use: r.Kind,
						Target: r.TargetKey, Version: r.Version}
					if r.ResolvedKey != nil {
						site.Resolved = *r.ResolvedKey
					}
					u.Uses = append(u.Uses, site)
				}
			}
			if out.Usage == nil {
				out.Usage = map[string]DependencyUsage{}
			}
			out.Usage[k] = u
		}
		return nil
	})
	if err != nil {
		return Graph{}, AdvisoryReport{}, err
	}
	if why := noRequest(p, g); len(requests) > 0 && why != "" {
		for i := range out.Matches {
			if m := &out.Matches[i]; m.Pending {
				m.Pending = false
				m.Why = strings.ReplaceAll(strings.ReplaceAll(m.Why, askedFor+"; ask again shortly", notFetched+why), askedFor, notFetched+why)
			}
		}
		requests = nil
	}
	if len(requests) > 0 {
		if err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
			for _, r := range requests {
				if err := tx.Q.FileReferenceRequest(ctx, db.FileReferenceRequestParams{Ecosystem: r.eco, Package: r.name,
					Version: r.version, Dirs: r.dirs}); err != nil {
					return access.MapDBError(err)
				}
			}
			return nil
		}); err != nil {
			return Graph{}, AdvisoryReport{}, err
		}
	}
	sevRank := map[string]int{"CRITICAL": 4, "HIGH": 3, "MODERATE": 2, "MEDIUM": 2, "LOW": 1}
	slices.SortStableFunc(out.Matches, func(a, b AdvisoryMatch) int {
		if c := levelRank[b.Level] - levelRank[a.Level]; c != 0 {
			return c
		}
		if c := sevRank[b.Severity] - sevRank[a.Severity]; c != 0 {
			return c
		}
		return strings.Compare(a.Dep+a.Advisory, b.Dep+b.Advisory)
	})
	if len(out.Matches) > limit {
		out.Matches, out.Truncated = out.Matches[:limit], true
	}
	return g, out, nil
}

// versionsOf is the versions of a dependency the graph is at.
func versionsOf(eco string, attrs map[string]any, used map[string]refUsage) []depVersion {
	strs := func(v any) []string {
		var out []string
		switch l := v.(type) {
		case []any:
			for _, x := range l {
				if s, ok := x.(string); ok && s != "" {
					out = append(out, s)
				}
			}
		case map[string]any:
			for _, x := range l {
				if s, ok := x.(string); ok && s != "" {
					out = append(out, s)
				}
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	var out []depVersion
	add := func(vs []string, from string) {
		for _, v := range vs {
			if !slices.ContainsFunc(out, func(d depVersion) bool { return d.version == v }) {
				out = append(out, depVersion{v, from})
			}
		}
	}
	if eco == advisory.EcoGo {
		// go.mod lists the version each module is built at; go.sum also
		// keeps versions no longer used.
		add(strs(attrs["declared"]), "required")
		if len(out) == 0 {
			add(strs(attrs["locked"]), "locked")
		}
		return out
	}
	add(strs(attrs["locked"]), "locked")
	if len(out) > 0 {
		return out
	}
	var fromUses []string
	for v := range used {
		if v != "" {
			fromUses = append(fromUses, v)
		}
	}
	slices.Sort(fromUses)
	add(fromUses, "used")
	if len(out) > 0 {
		return out
	}
	// An exact declared version: a POM's, a NuGet PackageReference's.
	for _, v := range strs(attrs["declared"]) {
		if !strings.ContainsAny(v, "^~<>=*[](), |$") {
			add([]string{v}, "declared")
		}
	}
	return out
}

// reach fills the reachable level of m, or why it stops at imported. For
// Go, whose reference graphs hold only the packages uses name, it returns
// the vulnerable symbols' package directories to request when the graph
// lacks them.
func (s *Service) reach(ctx context.Context, q *db.Queries, g Graph, eco, name, version string, resolved int64,
	m *AdvisoryMatch) (*advisoryRequest, error) {
	if len(m.Symbols) == 0 {
		m.Why = "the advisory names no vulnerable symbols"
		return nil, nil
	}
	if resolved == 0 {
		m.Why = "no use of this version resolves into its graph (not fetched into the reference tier, or the uses are of packages it lacks)"
		return nil, nil
	}
	vr, err := vulnerableReach(ctx, q, eco, name, version, m.Symbols)
	if err != nil {
		return nil, err
	}
	req := vr.request
	if vr.why != "" {
		m.Why, m.Pending = vr.why, vr.pending
		return req, nil
	}
	direct, nodes := vr.direct, vr.nodes
	uses, err := q.UsesResolvingTo(ctx, db.UsesResolvingToParams{GraphID: g.ID, Ecosystem: eco, Package: name, Version: version,
		Nodes: nodes, MaxRows: maxReachUses})
	if err != nil {
		return nil, err
	}
	if len(uses) == 0 {
		m.Why = "no use reaches the vulnerable symbols over calls and references within the dependency (at most 8 steps)"
		if req != nil {
			m.Pending = true
			m.Why += "; the reference tier lacks some of their packages (" + strings.Join(req.dirs, ", ") + ") and " + askedFor
		}
		return req, nil
	}
	setUses(ctx, q, m, LevelReachable, "", uses, direct)
	return req, nil
}

// setUses puts m at level by uses, which resolve to nodes; those in
// direct are vulnerable symbols themselves.
func setUses(ctx context.Context, q *db.Queries, m *AdvisoryMatch, level, why string, uses []db.UsesResolvingToRow, direct map[uuid.UUID]string) {
	targets := map[uuid.UUID]string{}
	var ids []uuid.UUID
	for _, u := range uses {
		if u.ResolvedNode != nil {
			ids = append(ids, *u.ResolvedNode)
		}
	}
	if ns, err := q.CodeNodesByIDs(ctx, ids); err == nil {
		for _, n := range ns {
			targets[n.ID] = n.Key
		}
	}
	m.Level, m.Why, m.Pending = level, why, false
	m.Reach = nil
	for _, u := range uses {
		r := AdvisoryReach{Node: u.Key, Kind: u.NodeKind, File: u.FilePath, Line: int(u.Line)}
		if u.ResolvedNode != nil {
			r.Target = targets[*u.ResolvedNode]
			_, r.Direct = direct[*u.ResolvedNode]
		}
		m.Reach = append(m.Reach, r)
	}
}

// vulnReach is what a dependency version's graph says about an
// advisory's symbols: the nodes that are them (direct) and the nodes that
// reach them within the graph (nodes, direct included), or why there are
// none (why, and pending when the tier has been asked for packages).
type vulnReach struct {
	graph   uuid.UUID
	direct  map[uuid.UUID]string
	nodes   []uuid.UUID
	request *advisoryRequest
	why     string
	pending bool
}

// vulnerableReach looks symbols up in eco:name@version's reference graph.
// For Go, whose reference graphs hold only the packages uses name (and
// those they import within the module), it asks for the symbols' package
// directories the graph lacks.
func vulnerableReach(ctx context.Context, q *db.Queries, eco, name, version string, symbols []string) (vulnReach, error) {
	var vr vulnReach
	dg, err := q.DependencyGraph(ctx, db.DependencyGraphParams{Repo: eco + ":" + name, Ref: version})
	if errors.Is(err, pgx.ErrNoRows) {
		vr.why = "no reference graph of this version"
		return vr, nil
	}
	if err != nil {
		return vr, err
	}
	vr.graph = dg.ID
	vuln, err := q.AdvisorySymbolNodes(ctx, db.AdvisorySymbolNodesParams{GraphID: dg.ID, Symbols: symbols})
	if err != nil {
		return vr, err
	}
	if eco == advisory.EcoGo && len(vuln) < len(symbols) {
		pkgs, err := q.ReferenceGraphPackages(ctx, dg.ID)
		if err != nil {
			return vr, err
		}
		var missing []string
		for _, sym := range symbols {
			dir, _, _ := strings.Cut(sym, "::")
			path := name
			if dir != "." {
				path = name + "/" + dir
			}
			if !slices.Contains(pkgs, path) && !slices.Contains(missing, dir) {
				missing = append(missing, dir)
			}
		}
		if len(missing) > 0 {
			slices.Sort(missing)
			vr.request = &advisoryRequest{eco: eco, name: name, version: version, dirs: missing}
		}
	}
	if len(vuln) == 0 {
		if vr.request != nil {
			vr.pending = true
			vr.why = "the reference tier lacks the vulnerable packages (" + strings.Join(vr.request.dirs, ", ") + ") and " + askedFor + "; ask again shortly"
		} else {
			vr.why = "the dependency's graph has none of the vulnerable symbols the advisory names"
		}
		return vr, nil
	}
	vr.direct = map[uuid.UUID]string{}
	var seeds []uuid.UUID
	for _, v := range vuln {
		vr.direct[v.ID] = v.Key
		seeds = append(seeds, v.ID)
	}
	vr.nodes, err = q.NodesReaching(ctx, db.NodesReachingParams{GraphID: dg.ID, Seeds: seeds, MaxDepth: maxReachDepth, MaxRows: maxReachNodes})
	return vr, err
}

// viaWalker walks through a graph's dependencies (reachVia), caching per
// advisory report the dependency graphs at the graph's versions and the
// path indexes it builds.
type viaWalker struct {
	q       *db.Queries
	g       Graph
	at      map[string][]string // ecosystem:name -> the versions the graph is at
	cands   map[string]map[uuid.UUID]graphAt
	indexes map[uuid.UUID]*PathIndex
}

// graphAt is a dependency graph's package and version.
type graphAt struct{ name, version string }

func newViaWalker(q *db.Queries, g Graph, at map[string][]string) *viaWalker {
	return &viaWalker{q: q, g: g, at: at, cands: map[string]map[uuid.UUID]graphAt{}, indexes: map[uuid.UUID]*PathIndex{}}
}

// graphs are the reference tier's graphs of eco's dependencies at the
// versions the graph is at.
func (w *viaWalker) graphs(ctx context.Context, eco string) (map[uuid.UUID]graphAt, error) {
	if c, ok := w.cands[eco]; ok {
		return c, nil
	}
	var repos, refs []string
	for k, vs := range w.at {
		if !strings.HasPrefix(k, eco+":") {
			continue
		}
		for _, v := range vs {
			repos, refs = append(repos, k), append(refs, v)
		}
	}
	c := map[uuid.UUID]graphAt{}
	if len(repos) > 0 {
		rows, err := w.q.ReferenceGraphsAt(ctx, db.ReferenceGraphsAtParams{Repos: repos, Refs: refs})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			c[r.ID] = graphAt{strings.TrimPrefix(r.Repo, eco+":"), r.Ref}
		}
	}
	w.cands[eco] = c
	return c, nil
}

func (w *viaWalker) index(ctx context.Context, pe PathEcosystem, graph uuid.UUID) (*PathIndex, error) {
	if ix, ok := w.indexes[graph]; ok {
		return ix, nil
	}
	rows, err := w.q.ReferenceGraphIndex(ctx, graph)
	if err != nil {
		return nil, err
	}
	ix := NewPathIndex(pe, rows)
	w.indexes[graph] = ix
	return ix, nil
}

// reachVia looks for m's dependency through the graph's other
// dependencies. It walks back from the nodes of eco:name@version's graph
// that reach the vulnerable symbols to the dependency graphs, at the
// versions the graph is at, whose own uses resolve to them (by key for Go,
// by path elsewhere: PathEcosystems), then to the nodes of those graphs
// that reach the uses, and so on, until a use by the graph's code resolves
// to one, at most maxViaHops dependencies away; each dependency is visited
// once, at the fewest hops. A path makes m reachable, with Via.
//
// When the advisory names no symbols, or the vulnerable version's graph
// lacks them, it can only ask whether the graph's code uses the
// dependency through others: the walk starts from every use of the
// package, and a path makes a pinned m imported, with Via. Otherwise m
// is left at its level, with why added to m.Why.
func (w *viaWalker) reachVia(ctx context.Context, eco, name, version string, m *AdvisoryMatch) (*advisoryRequest, error) {
	q := w.q
	var vr vulnReach
	usesOnly := len(m.Symbols) == 0
	if !usesOnly {
		var err error
		if vr, err = vulnerableReach(ctx, q, eco, name, version, m.Symbols); err != nil {
			return nil, err
		}
		if vr.why != "" {
			m.Pending = m.Pending || vr.pending
			if m.Level != LevelPinned {
				m.Why += "; not traced through other dependencies: " + vr.why
				return vr.request, nil
			}
			usesOnly = true
		}
	}
	if usesOnly && m.Level != LevelPinned {
		return vr.request, nil // the graph's code uses it itself
	}
	cands, err := w.graphs(ctx, eco)
	if err != nil {
		return nil, err
	}
	pe, byPath := PathEcosystemOf(eco)
	type step struct {
		graph         uuid.UUID // uuid.Nil: any use of the package
		name, version string
		nodes         []uuid.UUID
		via           []AdvisoryHop
	}
	frontier := []step{{graph: vr.graph, name: name, version: version, nodes: vr.nodes}}
	if usesOnly {
		frontier[0].graph, frontier[0].nodes = uuid.Nil, nil
	}
	visited := map[uuid.UUID]bool{vr.graph: true}
	for id, c := range cands {
		if c.name == name {
			visited[id] = true // the dependency itself, at any version
		}
	}
	searched := 0
	for hop := 0; hop < maxViaHops && len(frontier) > 0; hop++ {
		var next []step
		for _, f := range frontier {
			var open []uuid.UUID
			for id := range cands {
				if !visited[id] {
					open = append(open, id)
				}
			}
			if len(open) == 0 {
				break
			}
			srcs := map[uuid.UUID][]uuid.UUID{}
			exact := map[uuid.UUID]bool{}
			add := func(graph, src uuid.UUID, ver string) {
				srcs[graph] = append(srcs[graph], src)
				if ver == f.version {
					exact[graph] = true
				}
			}
			switch {
			case f.graph == uuid.Nil || byPath:
				rows, err := q.RefsOfPackage(ctx, db.RefsOfPackageParams{Graphs: open, Ecosystem: eco, Package: f.name, MaxRows: maxViaRefs})
				if err != nil {
					return nil, err
				}
				if f.graph == uuid.Nil {
					for _, r := range rows {
						add(r.GraphID, r.Src, r.Version)
					}
					break
				}
				ix, err := w.index(ctx, pe, f.graph)
				if err != nil {
					return nil, err
				}
				in := make(map[uuid.UUID]bool, len(f.nodes))
				for _, id := range f.nodes {
					in[id] = true
				}
				for _, r := range rows {
					if id, ok := ix.Resolve(r.TargetKey); ok && in[id] {
						add(r.GraphID, r.Src, r.Version)
					}
				}
			default:
				rows, err := q.RefsIntoNodes(ctx, db.RefsIntoNodesParams{TargetGraph: f.graph, Graphs: open, Ecosystem: eco,
					Package: f.name, Nodes: f.nodes, MaxRows: maxViaRefs})
				if err != nil {
					return nil, err
				}
				for _, r := range rows {
					add(r.GraphID, r.Src, r.Version)
				}
			}
			ids := slices.SortedFunc(maps.Keys(srcs), func(a, b uuid.UUID) int {
				return strings.Compare(cands[a].name+"@"+cands[a].version, cands[b].name+"@"+cands[b].version)
			})
			for _, id := range ids {
				visited[id] = true
				searched++
				c := cands[id]
				prov := ProvenanceInferred
				if exact[id] {
					prov = ProvenanceExtracted
				}
				via := append([]AdvisoryHop{{Dependency: eco + ":" + c.name + "@" + c.version, Provenance: prov}}, f.via...)
				nodes, err := q.NodesReaching(ctx, db.NodesReachingParams{GraphID: id, Seeds: srcs[id], MaxDepth: maxReachDepth, MaxRows: maxReachNodes})
				if err != nil {
					return nil, err
				}
				uses, err := q.UsesResolvingTo(ctx, db.UsesResolvingToParams{GraphID: w.g.ID, Ecosystem: eco, Package: c.name,
					Version: c.version, Nodes: nodes, MaxRows: maxReachUses})
				if err != nil {
					return nil, err
				}
				if len(uses) > 0 {
					if usesOnly {
						why := "the advisory names no vulnerable symbols"
						if vr.why != "" {
							why = vr.why
						}
						setUses(ctx, q, m, LevelImported, why, uses, nil)
					} else {
						setUses(ctx, q, m, LevelReachable, "", uses, nil)
					}
					m.Via = via
					return vr.request, nil
				}
				next = append(next, step{graph: id, name: c.name, version: c.version, nodes: nodes, via: via})
			}
		}
		frontier = next
	}
	switch {
	case usesOnly && searched == 0:
		m.Why += "; no dependency graph at this graph's versions uses it"
	case usesOnly:
		m.Why += "; no use by this graph's code reaches it through the " + strconv.Itoa(searched) + " dependency graphs that use it"
	case searched == 0:
		m.Why += "; no dependency graph at this graph's versions uses the code that reaches the vulnerable symbols"
	default:
		m.Why += "; no use reaches them through the " + strconv.Itoa(searched) + " dependency graphs whose uses lead to them"
	}
	return vr.request, nil
}
