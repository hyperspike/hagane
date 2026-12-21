package server

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

func (s *Server) GetTopics(ctx context.Context, _ api.GetTopicsRequestObject) (api.GetTopicsResponseObject, error) {
	t := s.repoFrom(ctx).Topics
	if t == nil {
		t = []string{}
	}
	return api.GetTopics200JSONResponse{Topics: t}, nil
}

// ReplaceTopics sets the topics, in the order given, once each. The spec
// has checked each one's form and the count.
func (s *Server) ReplaceTopics(ctx context.Context, req api.ReplaceTopicsRequestObject) (api.ReplaceTopicsResponseObject, error) {
	r := s.repoFrom(ctx)
	seen := map[string]bool{}
	topics := []string{}
	for _, t := range req.Body.Topics {
		if !seen[t] {
			seen[t] = true
			topics = append(topics, t)
		}
	}
	got, err := q(ctx).SetRepoTopics(ctx, db.SetRepoTopicsParams{ID: uuid.MustParse(r.ID), Topics: topics, Now: s.now()})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	return api.ReplaceTopics200JSONResponse{Topics: got}, nil
}
