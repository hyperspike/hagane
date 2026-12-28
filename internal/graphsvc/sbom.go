package graphsvc

import (
	"context"

	"github.com/hyperspike/hagane/internal/sbom"
	"github.com/hyperspike/hagane/internal/server"
)

// SBOM is the dependencies of the branch's graph, for an SBOM
// (docs/design/sbom.md); the server names the repo and renders it.
func (s *Service) SBOM(ctx context.Context, r server.GraphRepo, ref string) (sbom.Doc, error) {
	c, err := read(r, ref, "")
	if err != nil {
		return sbom.Doc{}, err
	}
	g, deps, edges, err := s.graph.Dependencies(ctx, c.Caller, c.ref)
	if err != nil {
		return sbom.Doc{}, c.mapErr(err)
	}
	d := sbom.Doc{Ref: g.Ref, Commit: g.HeadCommit, Created: g.UpdatedAt}
	for _, x := range deps {
		d.Deps = append(d.Deps, sbom.Dep{Key: x.Key, Ecosystem: x.Ecosystem, Name: x.Name, Direct: x.Direct, Scopes: x.Scopes,
			Versions: x.Versions, VersionFrom: x.VersionFrom, Checksums: x.Checksums, Registry: x.Registry, Licences: x.Licences, Manifests: x.Manifests})
	}
	for _, e := range edges {
		d.Edges = append(d.Edges, sbom.Edge{From: e.From, To: e.To})
	}
	return d, nil
}
