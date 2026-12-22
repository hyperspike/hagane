package codegraph

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// Dependency graphs are the reference tier's graphs of public dependency
// versions (docs/decisions/reference-graphs.md): repository
// "<ecosystem>:<name>" at ref = the version, in an organization with no
// members that every authenticated principal reads. Tools name one with
// GraphRef.Dependency, "go:github.com/spf13/cobra@v1.8.1", instead of a
// scope, repository and ref.

// ParseDependency splits "ecosystem:name@version" into the dependency's
// repository name and version.
func ParseDependency(s string) (repo, version string, err error) {
	s = strings.TrimSpace(s)
	i := strings.LastIndexByte(s, '@')
	if i <= 0 || i == len(s)-1 {
		return "", "", invalidf("dependency must be ecosystem:name@version, e.g. go:github.com/spf13/cobra@v1.8.1")
	}
	repo, version = s[:i], s[i+1:]
	if !DependencyRepoName(repo) {
		return "", "", invalidf("dependency must be ecosystem:name@version, e.g. go:github.com/spf13/cobra@v1.8.1")
	}
	if err := validRef(version); err != nil {
		return "", "", err
	}
	return repo, version, nil
}

// FormatDependency is ParseDependency's inverse.
func FormatDependency(ecosystem, name, version string) string {
	return ecosystem + ":" + name + "@" + version
}

// resolveDependencyGraph finds a dependency version's graph in the tier.
func resolveDependencyGraph(ctx context.Context, q *db.Queries, dep string) (Graph, error) {
	repo, version, err := ParseDependency(dep)
	if err != nil {
		return Graph{}, err
	}
	r, err := q.DependencyGraph(ctx, db.DependencyGraphParams{Repo: repo, Ref: version})
	if errors.Is(err, pgx.ErrNoRows) {
		versions, verr := q.DependencyGraphVersions(ctx, repo)
		if verr != nil {
			return Graph{}, verr
		}
		msg := fmt.Sprintf("%s has no graph in the reference tier: it is fetched once a synced repository uses it, "+
			"unless fetching is off or an organization lists it as private", dep)
		if len(versions) > 0 {
			msg += "; versions there: " + strings.Join(versions, ", ")
		}
		return Graph{}, &DependencyNotFoundError{Msg: msg}
	}
	if err != nil {
		return Graph{}, err
	}
	g := Graph{ID: r.ID, Repo: r.Repo, Ref: r.Ref, HeadCommit: deref(r.HeadCommit), Extractor: deref(r.Extractor),
		StateVersion: r.StateVersion, AnalyticsPending: r.AnalyticsDue, UpdatedAt: r.UpdatedAt,
		Dependency: repo + "@" + version, ThirdParty: true}
	// The tier's organization holds every dependency graph, a repo per
	// package.
	g.repo = access.Repo{ID: r.RepoID, OrgID: r.OrgID, Name: repo}
	g.reference = true
	return g, nil
}

// DependencyNotFoundError is a dependency version the tier has no graph
// for; it is access.ErrNotFound with a message saying why that may be.
type DependencyNotFoundError struct{ Msg string }

func (e *DependencyNotFoundError) Error() string { return e.Msg }
func (e *DependencyNotFoundError) Unwrap() error { return access.ErrNotFound }

// ExternalUse is a node's use of a symbol in a dependency outside its
// repository, and the dependency graph's node it resolved to.
type ExternalUse struct {
	Kind string `json:"edge_kind"`
	// Dependency is "ecosystem:name@version", as graph_node and
	// graph_source take it; empty version: no manifest says which.
	Dependency string `json:"dependency"`
	Target     string `json:"target"`
	Line       int    `json:"line,omitempty"`
	// Resolved is the target in the dependency's graph, once the
	// reference worker fetched that version; Provenance says how
	// (extracted: the exact version).
	Resolved   *NodeView `json:"resolved,omitempty"`
	Provenance string    `json:"provenance,omitempty"`
}

// ExternalUser is code in the caller's repos that uses a dependency node.
type ExternalUser struct {
	Kind   string    `json:"edge_kind"`
	Line   int       `json:"line,omitempty"`
	RepoID uuid.UUID `json:"repo_id"`
	Repo   string    `json:"repo"`
	Ref    string    `json:"ref"`
	Node   NodeView  `json:"node"`
}

// externalUses lists n's uses of dependency symbols.
func externalUses(ctx context.Context, q *db.Queries, n uuid.UUID, limit int) ([]ExternalUse, error) {
	rows, err := q.ExternalUsesOf(ctx, db.ExternalUsesOfParams{Src: n, MaxRows: int32(limit)})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	var ids []uuid.UUID
	for _, r := range rows {
		if r.ResolvedNode != nil {
			ids = append(ids, *r.ResolvedNode)
		}
	}
	resolved := map[uuid.UUID]db.CodeNode{}
	if len(ids) > 0 {
		nodes, err := q.CodeNodesByIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, x := range nodes {
			resolved[x.ID] = x
		}
	}
	out := make([]ExternalUse, 0, len(rows))
	for _, r := range rows {
		u := ExternalUse{Kind: r.Kind, Dependency: FormatDependency(r.Ecosystem, r.Package, r.Version), Target: r.TargetKey,
			Line: int(r.Line), Provenance: deref(r.ResolvedProvenance)}
		if r.ResolvedNode != nil {
			if x, ok := resolved[*r.ResolvedNode]; ok {
				v := nodeView(x, true)
				u.Resolved = &v
			}
		}
		out = append(out, u)
	}
	return out, nil
}

// externalUsers lists the caller's code that uses dependency node n.
func externalUsers(ctx context.Context, q *db.Queries, n uuid.UUID, limit int) ([]ExternalUser, error) {
	rows, err := q.ExternalUsersOf(ctx, db.ExternalUsersOfParams{Node: &n, MaxRows: int32(limit)})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	out := make([]ExternalUser, 0, len(rows))
	for _, r := range rows {
		out = append(out, ExternalUser{Kind: r.Kind, Line: int(r.Line), RepoID: r.RepoID, Repo: r.Repo, Ref: r.Ref,
			Node: NodeView{Key: r.Key, Kind: r.NodeKind, Name: r.Name, QualifiedName: deref(r.QualifiedName), File: r.FilePath,
				StartLine: intOf(r.StartLine)}})
	}
	return out, nil
}

// ReferenceRepoID is the id of a reference-tier repo: one per package name,
// under the tier's organization, so the worker finds or creates it by name.
func ReferenceRepoID(org uuid.UUID, name string) uuid.UUID {
	return uuid.NewSHA1(org, []byte(name))
}
