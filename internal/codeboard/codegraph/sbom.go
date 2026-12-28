package codegraph

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// A graph's dependencies as an SBOM lists them (Hagane's
// docs/design/sbom.md): each dependency node with the versions it is at,
// and which depends on which.

// SBOMDependency is one dependency node.
type SBOMDependency struct {
	Key, Ecosystem, Name string
	// Direct says a manifest of the repo declares it.
	Direct bool
	// Scopes are the scopes its manifests give it (dev, build, managed,
	// parent, ...), sorted; none for a normal dependency.
	Scopes []string
	// Versions are what it's at, as the advisories read them (a Go
	// module's required versions, else the locked ones), and VersionFrom
	// says where they came from: required, locked, used or declared.
	Versions    []string
	VersionFrom string
	// Checksums are the lockfiles' checksums by version, as they wrote
	// them; Registry is public or private when a lockfile says.
	Checksums map[string]string
	Registry  string
	// Licences are the SPDX expressions versions declare, by version, as
	// the reference worker read them from what it fetched; a version it
	// hasn't fetched has none.
	Licences map[string]string
	// Manifests are the manifests of the repo that declare it, sorted;
	// none for a dependency only lockfiles name.
	Manifests []string
}

// SBOMEdge says dependency From depends on To, by key.
type SBOMEdge struct{ From, To string }

// Dependencies lists the dependencies of the graph ref selects, as p.
func (s *Service) Dependencies(ctx context.Context, p access.Caller, ref GraphRef) (Graph, []SBOMDependency, []SBOMEdge, error) {
	var deps []SBOMDependency
	var edges []SBOMEdge
	g, err := s.read(ctx, p, ref, func(q *db.Queries, _ pgx.Tx, g Graph) error {
		if g.reference {
			return invalidf("an SBOM is of a repository's graph; name its scope, repo and ref, not a dependency")
		}
		nodes, err := q.GraphDependencyNodes(ctx, g.ID)
		if err != nil {
			return err
		}
		for _, n := range nodes {
			var attrs map[string]any
			if json.Unmarshal(n.Attrs, &attrs) != nil {
				continue
			}
			eco, _ := attrs["ecosystem"].(string)
			d := SBOMDependency{Key: n.Key, Ecosystem: eco, Name: n.Name, Checksums: map[string]string{}}
			d.Direct, _ = attrs["direct"].(bool)
			d.Registry, _ = attrs["registry"].(string)
			if sc, ok := attrs["scope"].(map[string]any); ok {
				set := map[string]bool{}
				for _, v := range sc {
					if s, ok := v.(string); ok && s != "" {
						set[s] = true
					}
				}
				d.Scopes = slices.Sorted(maps.Keys(set))
			}
			if dc, ok := attrs["declared"].(map[string]any); ok {
				d.Manifests = slices.Sorted(maps.Keys(dc))
			}
			for _, v := range versionsOf(eco, attrs, nil) {
				d.Versions = append(d.Versions, v.version)
				d.VersionFrom = v.from
			}
			if cs, ok := attrs["checksums"].(map[string]any); ok {
				for v, c := range cs {
					if s, ok := c.(string); ok && s != "" {
						d.Checksums[v] = s
					}
				}
			}
			deps = append(deps, d)
		}
		var ecos, names, vers []string
		for _, d := range deps {
			for _, v := range d.Versions {
				ecos, names, vers = append(ecos, d.Ecosystem), append(names, d.Name), append(vers, v)
			}
		}
		if len(vers) > 0 {
			lic, err := q.DependencyLicences(ctx, db.DependencyLicencesParams{Ecosystems: ecos, Packages: names, Versions: vers})
			if err != nil {
				return err
			}
			by := map[string]map[string]string{}
			for _, l := range lic {
				k := l.Ecosystem + "\x00" + l.Package
				if by[k] == nil {
					by[k] = map[string]string{}
				}
				by[k][l.Version] = l.Licence
			}
			for i := range deps {
				deps[i].Licences = by[deps[i].Ecosystem+"\x00"+deps[i].Name]
			}
		}
		rows, err := q.GraphDependencyEdges(ctx, g.ID)
		if err != nil {
			return err
		}
		for _, r := range rows {
			edges = append(edges, SBOMEdge{From: r.Src, To: r.Dst})
		}
		return nil
	})
	return g, deps, edges, err
}
