package server

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/agentmodels"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Allowlists of models and providers (00450, docs/design/agent-models.md).
// Entries and reported names are normalised here (internal/agentmodels);
// the store holds the lists and matches them.

// agentModels is org's allowlist; none is a 404, for one who may not
// read it.
func (s *Server) agentModels(ctx context.Context, org uuid.UUID) (api.AgentModels, error) {
	rows, err := q(ctx).AgentModels(ctx, org)
	if err != nil {
		return api.AgentModels{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.AgentModels{}, problem(http.StatusNotFound, "not_found", "No such org, or you may not see its agents' models.")
	}
	out := api.AgentModels{Models: rows[0].Models}
	if out.Models == nil {
		out.Models = []string{}
	}
	if rows[0].UpdatedAt.Unix() != 0 {
		out.UpdatedAt = rows[0].UpdatedAt
	}
	return out, nil
}

func (s *Server) GetAgentModels(ctx context.Context, req api.GetAgentModelsRequestObject) (api.GetAgentModelsResponseObject, error) {
	org, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.agentModels(ctx, org)
	if err != nil {
		return nil, err
	}
	return api.GetAgentModels200JSONResponse(out), nil
}

func (s *Server) SetAgentModels(ctx context.Context, req api.SetAgentModelsRequestObject) (api.SetAgentModelsResponseObject, error) {
	org, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	list, err := agentmodels.Entries(req.Body.Models)
	if err != nil {
		return nil, problem(http.StatusBadRequest, "invalid_request", err.Error())
	}
	before, err := q(ctx).AgentModels(ctx, org)
	if err != nil {
		return nil, internalError(err)
	}
	p, err := q(ctx).SetAgentModels(ctx, db.SetAgentModelsParams{Org: org, Models: list, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if p != "" {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the org's owners set the models its agent tasks may use.")
	}
	out, err := s.agentModels(ctx, org)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "org:" + org.String()
	st.detail = map[string]any{"models": out.Models}
	if len(before) > 0 {
		prev := before[0].Models
		if prev == nil {
			prev = []string{}
		}
		st.detail["previous"] = prev
	}
	return api.SetAgentModels200JSONResponse(out), nil
}

// setAgentModelNarrowing sets agent's own list, from updateAgent.
func (s *Server) setAgentModelNarrowing(ctx context.Context, h home, agent uuid.UUID, in []string) ([]string, error) {
	list, err := agentmodels.Entries(in)
	if err != nil {
		return nil, problem(http.StatusBadRequest, "invalid_request", "models: "+err.Error())
	}
	p, err := q(ctx).SetAgentModelNarrowing(ctx, db.SetAgentModelNarrowingParams{Agent: agent, Models: list, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch {
	case p == "":
		return list, nil
	case p == "forbidden":
		return nil, cannotManage(h, "agent")
	case len(p) > 6 && p[:6] == "wider:":
		return nil, problem(http.StatusBadRequest, "invalid_request",
			"models: "+p[6:]+" isn't within the org's allowlist: an agent's list only narrows it (getAgentModels).")
	}
	return nil, internalError(nil)
}
