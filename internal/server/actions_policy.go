package server

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// An org's Actions policy repo (S4 A8, 00069): its policy file is where
// Actions' defaults loosen, so loosening goes through a reviewed pull
// request. See policyStatus for when it counts.

// orgPolicy is org oid's policy repo, and its file's status as the
// trigger worker sees it.
func (s *Server) orgPolicy(ctx context.Context, oid uuid.UUID) (api.ActionsPolicy, error) {
	out := api.ActionsPolicy{Path: rules.PolicyFile}
	rid, err := q(ctx).OrgPolicyRepo(ctx, oid)
	if err != nil {
		return out, internalError(err)
	}
	if rid == uuid.Nil {
		out.Problem = "the org has no policy repo"
		return out, nil
	}
	row, err := q(ctx).GetRepo(ctx, rid)
	if store.NotFound(err) {
		out.Problem = "the policy repo isn't one you can see"
		return out, nil
	}
	if err != nil {
		return out, internalError(err)
	}
	r := fromGetRepo(row)
	out.Repository = r.Name
	st, err := s.policyStatus(AsService(ctx), rid, r.key(), r.Name, r.DefaultBranch)
	if err != nil {
		return out, gitError(err)
	}
	out.Active, out.Problem, out.Policies = st.problem == "", st.problem, len(st.sets)
	for _, rs := range st.sets {
		for _, g := range rs.Policy.AgentInputs {
			o := api.AgentInputGrant{Kind: api.AgentInputGrantKind(g.Kind), Name: g.Name, Repositories: rs.RepoInclude,
				Refs: rs.RefInclude, Agents: nonNil(g.Agents), Workflows: []string{}, Environments: nonNil(g.Environments)}
			for _, ws := range g.Workflows {
				o.Workflows = append(o.Workflows, ws...)
			}
			out.AgentInputs = append(out.AgentInputs, o)
		}
	}
	return out, nil
}

func (s *Server) GetOrgActionsPolicy(ctx context.Context, req api.GetOrgActionsPolicyRequestObject) (api.GetOrgActionsPolicyResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.orgPolicy(ctx, *l.oid)
	if err != nil {
		return nil, err
	}
	return api.GetOrgActionsPolicy200JSONResponse(out), nil
}

func (s *Server) SetOrgActionsPolicy(ctx context.Context, req api.SetOrgActionsPolicyRequestObject) (api.SetOrgActionsPolicyResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	was, err := s.orgPolicy(ctx, *l.oid)
	if err != nil {
		return nil, err
	}
	var rid *uuid.UUID
	if name := req.Body.Repository; name != "" {
		a, err := q(ctx).AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: req.Org, Name: name})
		if store.NotFound(err) || err == nil && a.Deleted {
			return nil, invalid("repository", "no repo "+name+" in the org")
		}
		if err != nil {
			return nil, internalError(err)
		}
		rid = &a.RepoID
	}
	res, err := q(ctx).OrgPolicyRepoSet(ctx, db.OrgPolicyRepoSetParams{Org: *l.oid, Repo: rid})
	if err != nil {
		return nil, internalError(err)
	}
	switch res {
	case "":
		return nil, notFound()
	case "false":
		return nil, invalid("repository", "the repo isn't the org's")
	}
	out, err := s.orgPolicy(ctx, *l.oid)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "org:" + l.oid.String()
	st.detail = map[string]any{"repository": req.Body.Repository, "was": was.Repository, "active": out.Active}
	return api.SetOrgActionsPolicy200JSONResponse(out), nil
}
