package graphsvc

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/purge"
)

var _ purge.Graph = (*Service)(nil)

// purger administers one repo or org alone, to remove it.
func purger(repo, org uuid.UUID) access.Caller {
	id := repo
	if id == uuid.Nil {
		id = org
	}
	c := access.Caller{ID: id, Kind: "service", DisplayName: "purge"}
	if repo != uuid.Nil {
		c.Grants.AdminRepos = []uuid.UUID{repo}
	}
	if org != uuid.Nil {
		c.Grants.AdminOrgs = []uuid.UUID{org}
	}
	return c
}

// PurgeGraphRepo removes everything the graph database holds for repo id:
// Hagane has purged it.
func (s *Service) PurgeGraphRepo(ctx context.Context, id uuid.UUID) error {
	_, err := s.graph.PurgeRepo(ctx, purger(id, uuid.Nil), id)
	return err
}

// PurgeGraphOrg removes org id's own graph settings: Hagane has purged it.
func (s *Service) PurgeGraphOrg(ctx context.Context, id uuid.UUID) error {
	return s.graph.PurgeOrg(ctx, purger(uuid.Nil, id), id)
}

// GraphRepoIDs lists the repos the graph database holds outside the
// reference tier, by id after after.
func (s *Service) GraphRepoIDs(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	rs, err := s.graph.TenantRepos(ctx, after, limit)
	if err != nil {
		return nil, err
	}
	out := make([]uuid.UUID, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out, nil
}
