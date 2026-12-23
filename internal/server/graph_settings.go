package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/hyperspike/hagane/internal/api"
)

// GraphSettings are the code graph's settings, kept in the graph
// database (docs/design/s5-graph.md, §3.2): a repo's fetching of its
// public dependencies, and an org's private Go modules. A Graph without
// them (the fake) answers 503.
type GraphSettings interface {
	RepoGraphSettings(ctx context.Context, repo GraphRepo) (api.GraphSettings, error)
	// SetRepoGraphSettings changes repo's settings; name is the repo's,
	// for a repo with no graph yet.
	SetRepoGraphSettings(ctx context.Context, repo GraphRepo, name string, in api.UpdateGraphSettings) (api.GraphSettings, error)
	OrgGraphSettings(ctx context.Context, org GraphOrg) (api.OrgGraphSettings, error)
	SetOrgGraphSettings(ctx context.Context, org GraphOrg, in api.OrgGraphSettings) (api.OrgGraphSettings, error)
}

// GraphOrg is the org a settings call is about, as the handler authorized
// it, and who is calling.
type GraphOrg struct {
	ID     string
	Caller string
}

func (s *Server) graphSettings() (GraphSettings, error) {
	g, ok := s.graph.(GraphSettings)
	if !ok {
		return nil, problem(http.StatusServiceUnavailable, "graph_unavailable", "This server has no code graph database.")
	}
	return g, nil
}

// GetGraphSettings is the getGraphSettings operation.
func (s *Server) GetGraphSettings(ctx context.Context, _ api.GetGraphSettingsRequestObject) (api.GetGraphSettingsResponseObject, error) {
	g, err := s.graphSettings()
	if err != nil {
		return nil, err
	}
	out, err := g.RepoGraphSettings(ctx, graphRepo(ctx, s.repoFrom(ctx)))
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetGraphSettings200JSONResponse(out), nil
}

// UpdateGraphSettings is the updateGraphSettings operation.
func (s *Server) UpdateGraphSettings(ctx context.Context, req api.UpdateGraphSettingsRequestObject) (api.UpdateGraphSettingsResponseObject, error) {
	g, err := s.graphSettings()
	if err != nil {
		return nil, err
	}
	r := s.repoFrom(ctx)
	out, err := g.SetRepoGraphSettings(ctx, graphRepo(ctx, r), r.Name, *req.Body)
	if err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).detail = map[string]any{"fetch_dependencies": out.FetchDependencies}
	return api.UpdateGraphSettings200JSONResponse(out), nil
}

// GetOrgGraphSettings is the getOrgGraphSettings operation.
func (s *Server) GetOrgGraphSettings(ctx context.Context, req api.GetOrgGraphSettingsRequestObject) (api.GetOrgGraphSettingsResponseObject, error) {
	g, err := s.graphSettings()
	if err != nil {
		return nil, err
	}
	org, err := graphOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := g.OrgGraphSettings(ctx, org)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetOrgGraphSettings200JSONResponse(out), nil
}

// UpdateOrgGraphSettings is the updateOrgGraphSettings operation.
func (s *Server) UpdateOrgGraphSettings(ctx context.Context, req api.UpdateOrgGraphSettingsRequestObject) (api.UpdateOrgGraphSettingsResponseObject, error) {
	g, err := s.graphSettings()
	if err != nil {
		return nil, err
	}
	org, err := graphOrg(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := g.SetOrgGraphSettings(ctx, org, *req.Body)
	if inv := (*GraphInvalid)(nil); errors.As(err, &inv) {
		return nil, invalid("private_modules", inv.Msg)
	}
	if err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).detail = map[string]any{"private_modules": out.PrivateModules}
	return api.UpdateOrgGraphSettings200JSONResponse(out), nil
}

func graphOrg(ctx context.Context, login string) (GraphOrg, error) {
	id, err := orgID(ctx, login)
	if err != nil {
		return GraphOrg{}, err
	}
	g := GraphOrg{ID: id.String()}
	if p := principalFrom(ctx); p != nil {
		g.Caller = p.ID
	}
	return g, nil
}
