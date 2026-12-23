package graphsvc

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/server"
)

var _ server.GraphSettings = (*Service)(nil)

// settingsCaller is who changes r's or org's settings: the request's
// principal, attributed, with admin on the one repo or org the handler
// authorized, and nothing else.
func settingsCaller(caller string, repo, org uuid.UUID) access.Caller {
	id, err := uuid.Parse(caller)
	if err != nil {
		id = repo
		if id == uuid.Nil {
			id = org
		}
	}
	c := access.Caller{ID: id, Kind: "human"}
	if repo != uuid.Nil {
		c.Grants.AdminRepos = []uuid.UUID{repo}
	}
	if org != uuid.Nil {
		c.Grants.ReadOrgs = []uuid.UUID{org}
	}
	return c
}

func ids(repo, org string) (uuid.UUID, uuid.UUID, error) {
	r, err := uuid.Parse(repo)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("graph: repo id %q: %w", repo, err)
	}
	o, err := uuid.Parse(org)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("graph: org id %q: %w", org, err)
	}
	return r, o, nil
}

// RepoGraphSettings is r's settings.
func (s *Service) RepoGraphSettings(ctx context.Context, r server.GraphRepo) (api.GraphSettings, error) {
	c, repo, err := caller(r)
	if err != nil {
		return api.GraphSettings{}, err
	}
	st, err := s.graph.GetRepoSettings(ctx, c, repo)
	return api.GraphSettings{FetchDependencies: st.FetchDependencies}, err
}

// SetRepoGraphSettings changes r's settings, recording the repo first if
// it has no graph yet.
func (s *Service) SetRepoGraphSettings(ctx context.Context, r server.GraphRepo, name string, in api.UpdateGraphSettings) (api.GraphSettings, error) {
	repo, org, err := ids(r.ID, r.OrgID)
	if err != nil {
		return api.GraphSettings{}, err
	}
	c := settingsCaller(r.Caller, repo, org)
	if in.FetchDependencies != nil {
		if err := s.graph.EnsureRepo(ctx, c, repo, org, name); err != nil {
			return api.GraphSettings{}, err
		}
		if _, err := s.graph.SetFetchDependencies(ctx, c, repo, *in.FetchDependencies); err != nil {
			return api.GraphSettings{}, err
		}
	}
	st, err := s.graph.GetRepoSettings(ctx, c, repo)
	return api.GraphSettings{FetchDependencies: st.FetchDependencies}, err
}

// OrgGraphSettings is org's settings.
func (s *Service) OrgGraphSettings(ctx context.Context, o server.GraphOrg) (api.OrgGraphSettings, error) {
	org, err := uuid.Parse(o.ID)
	if err != nil {
		return api.OrgGraphSettings{}, err
	}
	c := settingsCaller(o.Caller, uuid.Nil, org)
	p, err := reference.NewPrivateModulesSettings(s.graph.Pool()).Get(ctx, &c, org)
	return api.OrgGraphSettings{PrivateModules: p}, err
}

// SetOrgGraphSettings replaces org's settings.
func (s *Service) SetOrgGraphSettings(ctx context.Context, o server.GraphOrg, in api.OrgGraphSettings) (api.OrgGraphSettings, error) {
	org, err := uuid.Parse(o.ID)
	if err != nil {
		return api.OrgGraphSettings{}, err
	}
	c := settingsCaller(o.Caller, uuid.Nil, org)
	c.Grants.AdminOrgs = []uuid.UUID{org}
	p, err := reference.NewPrivateModulesSettings(s.graph.Pool()).Set(ctx, &c, org, in.PrivateModules)
	return api.OrgGraphSettings{PrivateModules: p}, mapErr(err)
}
