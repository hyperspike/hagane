package codegraph

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"vouchersecurity.com/codeboard/internal/advisory"
	"vouchersecurity.com/codeboard/internal/memory"
	"vouchersecurity.com/codeboard/internal/postgres"
	"vouchersecurity.com/codeboard/internal/postgres/db"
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
//     reaches one over calls and references within it.
//
// Matches are computed when asked, from the graph's dependency nodes and
// external references, so no tenant table derives from the advisories.

const (
	maxAdvisoryMatches = 500
	maxReachDepth      = 8
	maxReachNodes      = 50_000
	maxReachUses       = 20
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
func (s *Service) Advisories(ctx context.Context, p memory.Principal, ref GraphRef, in AdvisoryInput) (Graph, AdvisoryReport, error) {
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
		}
		var checked []dep
		var ids []uuid.UUID
		var keys, names []string
		for _, d := range deps {
			var attrs map[string]any
			if json.Unmarshal(d.Attrs, &attrs) != nil {
				continue
			}
			eco, _ := attrs["ecosystem"].(string)
			if depEco != "" && (eco != depEco || !strings.EqualFold(d.Name, depName)) {
				continue
			}
			x := dep{id: d.ID, eco: eco, name: d.Name, normalized: advisory.NormalizeName(eco, d.Name)}
			x.versions = versionsOf(eco, attrs, used[eco+":"+d.Name])
			if len(x.versions) == 0 {
				continue
			}
			checked = append(checked, x)
			ids = append(ids, d.ID)
			keys, names = append(keys, eco+":"+x.normalized), append(names, x.normalized)
		}
		out.Dependencies = len(checked)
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
						m.Why = "no code in this graph imports or uses it (a lockfile or manifest entry only)"
					default:
						m.Level = LevelImported
						req, err := s.reach(ctx, q, g, d.eco, d.name, v.version, used[d.eco+":"+d.name][v.version].resolved, &m)
						if err != nil {
							return err
						}
						if req != nil {
							requests = append(requests, *req)
						}
					}
					if levelRank[m.Level] >= minRank {
						out.Matches = append(out.Matches, m)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return Graph{}, AdvisoryReport{}, err
	}
	if len(requests) > 0 {
		if err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
			for _, r := range requests {
				if err := tx.Q.FileReferenceRequest(ctx, db.FileReferenceRequestParams{Ecosystem: r.eco, Package: r.name,
					Version: r.version, Dirs: r.dirs}); err != nil {
					return memory.MapDBError(err)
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
	dg, err := q.DependencyGraph(ctx, db.DependencyGraphParams{Repo: eco + ":" + name, Ref: version})
	if errors.Is(err, pgx.ErrNoRows) {
		m.Why = "no reference graph of this version"
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	vuln, err := q.AdvisorySymbolNodes(ctx, db.AdvisorySymbolNodesParams{GraphID: dg.ID, Symbols: m.Symbols})
	if err != nil {
		return nil, err
	}
	var req *advisoryRequest
	if eco == advisory.EcoGo && len(vuln) < len(m.Symbols) {
		pkgs, err := q.ReferenceGraphPackages(ctx, dg.ID)
		if err != nil {
			return nil, err
		}
		var missing []string
		for _, sym := range m.Symbols {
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
			req = &advisoryRequest{eco: eco, name: name, version: version, dirs: missing}
		}
	}
	if len(vuln) == 0 {
		if req != nil {
			m.Pending = true
			m.Why = "the reference tier lacks the vulnerable packages (" + strings.Join(req.dirs, ", ") + ") and has been asked for them; ask again shortly"
		} else {
			m.Why = "the dependency's graph has none of the vulnerable symbols the advisory names"
		}
		return req, nil
	}
	direct := map[uuid.UUID]string{}
	var seeds []uuid.UUID
	for _, v := range vuln {
		direct[v.ID] = v.Key
		seeds = append(seeds, v.ID)
	}
	nodes, err := q.NodesReaching(ctx, db.NodesReachingParams{GraphID: dg.ID, Seeds: seeds, MaxDepth: maxReachDepth, MaxRows: maxReachNodes})
	if err != nil {
		return nil, err
	}
	uses, err := q.UsesResolvingTo(ctx, db.UsesResolvingToParams{GraphID: g.ID, Ecosystem: eco, Package: name, Version: version,
		Nodes: nodes, MaxRows: maxReachUses})
	if err != nil {
		return nil, err
	}
	if len(uses) == 0 {
		m.Why = "no use reaches the vulnerable symbols over calls and references within the dependency (at most 8 steps)"
		if req != nil {
			m.Pending = true
			m.Why += "; the reference tier lacks some of their packages (" + strings.Join(req.dirs, ", ") + ") and has been asked for them"
		}
		return req, nil
	}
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
	m.Level, m.Why = LevelReachable, ""
	for _, u := range uses {
		r := AdvisoryReach{Node: u.Key, Kind: u.NodeKind, File: u.FilePath, Line: int(u.Line)}
		if u.ResolvedNode != nil {
			r.Target = targets[*u.ResolvedNode]
			_, r.Direct = direct[*u.ResolvedNode]
		}
		m.Reach = append(m.Reach, r)
	}
	return req, nil
}
