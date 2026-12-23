package codegraph

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Upgrade impact (docs/decisions/reference-graphs.md, build order step 8):
// what moving one dependency to another version touches in a graph. The
// graph's uses of the dependency (its external references) are looked up
// in the version they use and in the new one, both graphs of the reference
// tier: a used symbol the new version lacks breaks, one whose signature
// changed may, and the rest of the API of the packages used is counted.

const (
	maxUpgradeUses    = 2000
	maxUpgradeTargets = 200
	maxUpgradeAPI     = 50
)

// UpgradeInput selects the dependency and versions.
type UpgradeInput struct {
	// Dependency is "ecosystem:name", e.g. go:github.com/spf13/cobra.
	Dependency string
	// To is the version to compare with; From, when set, the version to
	// compare from instead of those the graph's manifests require.
	To, From string
}

// UpgradeImpact is the result. When Pending, a version is not in the tier
// yet: it has been requested, and Note says what to do.
type UpgradeImpact struct {
	Dependency string   `json:"dependency"`
	From       []string `json:"from"`
	To         string   `json:"to"`
	Pending    bool     `json:"pending,omitempty"`
	Note       string   `json:"note,omitempty"`
	// Targets are the used symbols, broken ones first.
	Targets []UpgradeTarget `json:"targets,omitempty"`
	Counts  UpgradeCounts   `json:"counts"`
	// API is the rest of the change to the exported API of the packages
	// the graph uses, beyond what it uses: at most 50 entries.
	API []APIChange `json:"api_changes,omitempty"`
	// Truncated means uses or targets were cut at their limits.
	Truncated bool `json:"truncated,omitempty"`
}

// UpgradeTarget is one used symbol of the dependency.
type UpgradeTarget struct {
	Target string `json:"target"`
	// Change is removed (the old version has the symbol, the new one does
	// not), changed (its signature or kind differs), unchanged, or unknown:
	// neither version's graph has it (reached through a type alias, or in
	// a package the tier did not extract), so nothing is claimed.
	Change string       `json:"change"`
	Kind   string       `json:"kind,omitempty"`
	Before string       `json:"before,omitempty"`
	After  string       `json:"after,omitempty"`
	From   string       `json:"from_version"`
	Uses   []UpgradeUse `json:"uses"`
}

// UpgradeUse is where the graph uses a target.
type UpgradeUse struct {
	Kind string   `json:"edge_kind"`
	Line int      `json:"line,omitempty"`
	Node NodeView `json:"node"`
}

// UpgradeCounts summarises the targets and the uses.
type UpgradeCounts struct {
	Removed     int `json:"removed"`
	Changed     int `json:"changed"`
	Unchanged   int `json:"unchanged"`
	Unknown     int `json:"unknown"`
	Uses        int `json:"uses"`
	BrokenUses  int `json:"uses_of_removed"`
	ChangedUses int `json:"uses_of_changed"`
	Files       int `json:"files_affected"`
	APIAdded    int `json:"api_added"`
	APIRemoved  int `json:"api_removed"`
	APIChanged  int `json:"api_changed"`
}

// APIChange is an exported declaration that differs between the versions.
type APIChange struct {
	Key    string `json:"key"`
	Kind   string `json:"kind"`
	Change string `json:"change"` // added, removed, changed
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

// UpgradeImpact reports what moving in.Dependency to in.To touches in the
// graph ref selects, as p. A version the tier lacks is requested from the
// reference worker and the result is Pending.
func (s *Service) UpgradeImpact(ctx context.Context, p access.Caller, ref GraphRef, in UpgradeInput) (Graph, UpgradeImpact, error) {
	eco, name, ok := strings.Cut(strings.TrimSpace(in.Dependency), ":")
	if !ok || !DependencyRepoName(eco+":"+name) || strings.Contains(name, "@") {
		return Graph{}, UpgradeImpact{}, invalidf("dependency must be ecosystem:name, e.g. go:github.com/spf13/cobra (the version goes in to)")
	}
	if eco != "go" {
		return Graph{}, UpgradeImpact{}, invalidf("upgrade impact covers Go modules only so far")
	}
	for _, v := range []string{in.To, in.From} {
		if v != "" && !semver.IsValid(v) {
			return Graph{}, UpgradeImpact{}, invalidf("%q is not a Go module version such as v1.9.0", v)
		}
	}
	if in.To == "" {
		return Graph{}, UpgradeImpact{}, invalidf("to is required: the version to compare with, e.g. v1.9.0")
	}
	out := UpgradeImpact{Dependency: eco + ":" + name, To: in.To}
	type pending struct {
		version string
		dirs    []string
	}
	var missing []pending
	var notes []string
	var uses []db.UsesOfDependencyRow
	graphs := map[string]uuid.UUID{} // version -> tier graph
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		if g.reference {
			return invalidf("upgrade impact is about a repository's graph; name its scope, repo and ref, not a dependency")
		}
		if globs, err := q.OrgPrivatePatterns(ctx, g.repo.OrgID); err == nil && module.MatchPrefixPatterns(globs, name) {
			return invalidf("%s is listed as private for this organization, so the reference tier never fetches it", name)
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var err error
		uses, err = q.UsesOfDependency(ctx, db.UsesOfDependencyParams{GraphID: g.ID, Ecosystem: eco, Package: name, MaxRows: maxUpgradeUses + 1})
		if err != nil {
			return err
		}
		if len(uses) == 0 {
			return &DependencyNotFoundError{Msg: fmt.Sprintf("%s@%s uses nothing of %s that the extractor records "+
				"(Go: qualified identifiers and composite literal fields of third-party packages)", g.Repo, g.Ref, name)}
		}
		if len(uses) > maxUpgradeUses {
			uses, out.Truncated = uses[:maxUpgradeUses], true
		}
		dirs := map[string]bool{}
		from := map[string]bool{}
		for _, u := range uses {
			dirs[strings.SplitN(u.TargetKey, "::", 2)[0]] = true
			if in.From == "" && u.Version != "" {
				from[u.Version] = true
			}
		}
		if in.From != "" {
			from[in.From] = true
		}
		if len(from) == 0 {
			return invalidf("no manifest says which version of %s this graph uses; pass from", name)
		}
		out.From = slices.Sorted(func(yield func(string) bool) {
			for v := range from {
				if !yield(v) {
					return
				}
			}
		})
		dirList := slices.Sorted(func(yield func(string) bool) {
			for d := range dirs {
				if !yield(d) {
					return
				}
			}
		})
		for _, v := range append(slices.Clone(out.From), in.To) {
			if _, done := graphs[v]; done {
				continue
			}
			r, err := q.DependencyGraph(ctx, db.DependencyGraphParams{Repo: eco + ":" + name, Ref: v})
			switch {
			case err == nil:
				graphs[v] = r.ID
				continue
			case !errors.Is(err, pgx.ErrNoRows):
				return err
			}
			missing = append(missing, pending{v, dirList})
			st, err := q.ReferenceFetchStatus(ctx, db.ReferenceFetchStatusParams{Ecosystem: eco, Package: name, Version: v})
			if err == nil && st.Status == "failed" {
				notes = append(notes, fmt.Sprintf("fetching %s@%s failed (%s); it is retried later", name, v, deref(st.LastError)))
			}
		}
		if len(missing) > 0 {
			return nil
		}
		return s.compareVersions(ctx, q, &out, uses, graphs, dirList)
	})
	if err != nil {
		return Graph{}, UpgradeImpact{}, err
	}
	if why := noRequest(p, g); len(missing) > 0 && why != "" {
		var vs []string
		for _, m := range missing {
			vs = append(vs, m.version)
		}
		out.Note = fmt.Sprintf("the reference tier has no graph of %s@%s, and it isn't fetched, because %s", name,
			strings.Join(vs, ", "), why)
		if len(notes) > 0 {
			out.Note += "; " + strings.Join(notes, "; ")
		}
		return g, out, nil
	}
	if len(missing) > 0 {
		err := postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
			for _, m := range missing {
				if err := tx.Q.FileReferenceRequest(ctx, db.FileReferenceRequestParams{Ecosystem: eco, Package: name,
					Version: m.version, Dirs: m.dirs}); err != nil {
					return access.MapDBError(err)
				}
			}
			return nil
		})
		if err != nil {
			return Graph{}, UpgradeImpact{}, err
		}
		var vs []string
		for _, m := range missing {
			vs = append(vs, m.version)
		}
		out.Pending = true
		out.Note = fmt.Sprintf("the reference tier has no graph of %s@%s yet; it has been requested, so ask again in a "+
			"minute or two (the reference worker fetches it, where it runs)", name, strings.Join(vs, ", "))
		if len(notes) > 0 {
			out.Note += "; " + strings.Join(notes, "; ")
		}
	}
	return g, out, nil
}

// compareVersions fills out from the uses and the versions' graphs.
func (s *Service) compareVersions(ctx context.Context, q *db.Queries, out *UpgradeImpact, uses []db.UsesOfDependencyRow,
	graphs map[string]uuid.UUID, dirs []string) error {
	nodes := func(version string, keys []string) (map[string]db.CodeNode, error) {
		rows, err := q.CodeNodesByKeysFull(ctx, db.CodeNodesByKeysFullParams{GraphID: graphs[version], Keys: keys})
		m := make(map[string]db.CodeNode, len(rows))
		for _, n := range rows {
			m[n.Key] = n
		}
		return m, err
	}
	type tk struct{ target, from string }
	byTarget := map[tk]*UpgradeTarget{}
	var order []tk
	keys := map[string][]string{} // from version -> keys
	for _, u := range uses {
		from := u.Version
		if from == "" || !slices.Contains(out.From, from) {
			from = out.From[0] // in.From given, or no manifest says
		}
		id := tk{u.TargetKey, from}
		t, ok := byTarget[id]
		if !ok {
			if len(byTarget) == maxUpgradeTargets {
				out.Truncated = true
				continue
			}
			t = &UpgradeTarget{Target: u.TargetKey, From: from}
			byTarget[id] = t
			order = append(order, id)
			keys[from] = append(keys[from], symbolKey(u.TargetKey))
		}
		t.Uses = append(t.Uses, UpgradeUse{Kind: u.Kind, Line: int(u.Line), Node: NodeView{Key: u.Key, Kind: u.NodeKind,
			Name: u.Name, File: u.FilePath, StartLine: intOf(u.StartLine)}})
	}
	var all []string
	for _, ks := range keys {
		all = append(all, ks...)
	}
	after, err := nodes(out.To, all)
	if err != nil {
		return err
	}
	files := map[string]bool{}
	for from, ks := range keys {
		before, err := nodes(from, ks)
		if err != nil {
			return err
		}
		for _, id := range order {
			if id.from != from {
				continue
			}
			t := byTarget[id]
			k := symbolKey(t.Target)
			b, hadBefore := before[k]
			a, hasAfter := after[k]
			switch {
			case !hadBefore && !hasAfter:
				t.Change = "unknown"
			case !hasAfter:
				t.Change = "removed"
			case hadBefore && (deref(b.Signature) != deref(a.Signature) || b.Kind != a.Kind):
				t.Change = "changed"
			default:
				t.Change = "unchanged"
			}
			if hadBefore {
				t.Kind, t.Before = b.Kind, deref(b.Signature)
			}
			if hasAfter {
				t.After = deref(a.Signature)
				if t.Kind == "" {
					t.Kind = a.Kind
				}
			}
		}
	}
	for _, id := range order {
		t := byTarget[id]
		n := len(t.Uses)
		out.Counts.Uses += n
		switch t.Change {
		case "removed":
			out.Counts.Removed++
			out.Counts.BrokenUses += n
		case "changed":
			out.Counts.Changed++
			out.Counts.ChangedUses += n
		case "unknown":
			out.Counts.Unknown++
		default:
			out.Counts.Unchanged++
		}
		if t.Change == "removed" || t.Change == "changed" {
			for _, u := range t.Uses {
				files[u.Node.File] = true
			}
		}
		out.Targets = append(out.Targets, *t)
	}
	out.Counts.Files = len(files)
	rank := map[string]int{"removed": 0, "changed": 1, "unknown": 2, "unchanged": 3}
	slices.SortStableFunc(out.Targets, func(a, b UpgradeTarget) int { return rank[a.Change] - rank[b.Change] })

	// The rest of the API of the packages used, from the first version.
	diff, err := q.DependencyAPIDiff(ctx, db.DependencyAPIDiffParams{FromGraph: graphs[out.From[0]], ToGraph: graphs[out.To], Dirs: dirs})
	if err != nil {
		return err
	}
	for _, d := range diff {
		c := APIChange{Key: d.Key, Kind: d.Kind, Before: deref(d.Before), After: deref(d.After), Change: "changed"}
		switch {
		case d.Added:
			c.Change = "added"
			out.Counts.APIAdded++
		case d.Removed:
			c.Change = "removed"
			out.Counts.APIRemoved++
		default:
			out.Counts.APIChanged++
		}
		if len(out.API) < maxUpgradeAPI {
			out.API = append(out.API, c)
		}
	}
	return nil
}

// symbolKey is the node key a target names: an argument slot ("F#1")
// names its function.
func symbolKey(target string) string { k, _, _ := strings.Cut(target, "#"); return k }

// noRequest says why p may not have the reference worker fetch for g's
// graph, or "" when it may. Fetching is the repo's admin's choice
// (migration 00047): with it off, no name leaves for a registry. A
// request is a write, so an anonymous reader of a public repo files none.
func noRequest(p access.Caller, g Graph) string {
	switch {
	case !g.FetchDependencies:
		return "fetching dependencies is off for this repository"
	case p.Kind == "anonymous":
		return "only a signed-in caller can have dependencies fetched"
	}
	return ""
}
