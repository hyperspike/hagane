package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Workspace bindings (docs/design/wag.md §2.2, slice 4): an org binds a
// platform workspace, and each of its agents waits for an owner's
// approval before it becomes a principal of the org.

// wagGrant is a workspace binding's repo role for each new agent, as
// stored: the ids it grants, and the names it was given by.
type wagGrant struct {
	RepoID     uuid.UUID `json:"repo_id"`
	RoleID     uuid.UUID `json:"role_id"`
	Repository string    `json:"repository"`
	Role       string    `json:"role"`
}

func (s *Server) ListWagWorkspaces(ctx context.Context, req api.ListWagWorkspacesRequestObject) (api.ListWagWorkspacesResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).WagWorkspaces(ctx, h.oid)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.WagWorkspacePage{Items: []api.WagWorkspace{}}
	for _, r := range rows {
		w, err := wagWorkspaceAPI(ctx, h, r)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, w)
	}
	return api.ListWagWorkspaces200JSONResponse(out), nil
}

func wagWorkspaceAPI(ctx context.Context, h home, r db.WagWorkspacesRow) (api.WagWorkspace, error) {
	w := api.WagWorkspace{Id: r.ID, Issuer: r.Issuer, Workspace: r.Workspace, As: api.WagWorkspaceKind(r.Kind), Sponsor: r.Sponsor,
		Scopes: r.Scopes, Grants: []api.AgentRepository{}, Pending: int(r.Pending), CreatedAt: r.CreatedAt}
	var gs []wagGrant
	_ = json.Unmarshal(r.Grants, &gs)
	for _, g := range gs {
		w.Grants = append(w.Grants, api.AgentRepository{Repository: g.Repository, Role: g.Role})
	}
	if r.RepoIds != nil {
		var err error
		if w.Repositories, err = repoNames(ctx, h, r.RepoIds); err != nil {
			return api.WagWorkspace{}, err
		}
	}
	return w, nil
}

func (s *Server) CreateWagWorkspace(ctx context.Context, req api.CreateWagWorkspaceRequestObject) (api.CreateWagWorkspaceResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b := req.Body
	kind := string(b.As)
	if kind == "" {
		kind = "agent"
	}
	if kind != "agent" && kind != "bot" {
		return nil, issuerField("as", "agent or bot")
	}
	var scopes []string
	if len(b.Scopes) > 0 {
		for _, sc := range b.Scopes {
			if _, ok := specmeta.Scopes[sc]; !ok {
				return nil, issuerField("scopes", "No scope is called "+sc+".")
			}
		}
		scopes = slices.Compact(slices.Sorted(slices.Values(b.Scopes)))
	}
	var repos []uuid.UUID
	for _, name := range b.Repositories {
		id, err := tokenRepo(ctx, h, name)
		if err != nil {
			return nil, err
		}
		repos = append(repos, id)
	}
	if kind == "bot" && len(b.Grants) > 0 {
		return nil, issuerField("grants", "Bots get no repo roles here: give them as to any bot, once approved.")
	}
	grants := []wagGrant{}
	for _, g := range b.Grants {
		r, err := q(ctx).OrgRepoID(ctx, db.OrgRepoIDParams{OrgID: h.oid, Name: g.Repository})
		if store.NotFound(err) {
			return nil, problem(http.StatusNotFound, "not_found", "The org has no repository called "+g.Repository+".")
		}
		if err != nil {
			return nil, internalError(err)
		}
		rl, err := q(ctx).FindRepoRole(ctx, db.FindRepoRoleParams{OrgID: h.oid, Name: g.Role})
		if store.NotFound(err) {
			return nil, badRole("No repo role has that name.")
		}
		if err != nil {
			return nil, internalError(err)
		}
		grants = append(grants, wagGrant{RepoID: r.ID, RoleID: rl.ID, Repository: r.Name, Role: g.Role})
	}
	raw, _ := json.Marshal(grants)
	res, err := q(ctx).SetWagWorkspace(ctx, db.SetWagWorkspaceParams{OrgID: h.oid, Issuer: b.Issuer, Workspace: b.Workspace, Kind: kind,
		Scopes: scopes, RepoIds: repos, Grants: raw, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch res.Problem {
	case "":
	case "forbidden":
		if kind == "bot" {
			return nil, cannotManage(h, "bot")
		}
		return nil, problem(http.StatusForbidden, "forbidden", "Only the org's people bind workspaces as agents.")
	case "issuer":
		return nil, issuerField("issuer", "The enterprise doesn't trust that issuer.")
	case "repo":
		return nil, issuerField("repositories", "Name repositories of the org.")
	case "taken":
		return nil, problem(http.StatusConflict, "already_bound", "That workspace is bound already.")
	default:
		return nil, problem(http.StatusBadRequest, res.Problem, "It can't be bound.")
	}
	st := stateFrom(ctx)
	st.resource = "wag_workspace:" + res.ID.String()
	st.detail = map[string]any{"issuer": b.Issuer, "workspace": b.Workspace, "as": kind, "scopes": scopes,
		"repositories": b.Repositories, "grants": b.Grants}
	rows, err := q(ctx).WagWorkspaces(ctx, h.oid)
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		if r.ID == res.ID {
			w, err := wagWorkspaceAPI(ctx, h, r)
			if err != nil {
				return nil, err
			}
			return api.CreateWagWorkspace201JSONResponse(w), nil
		}
	}
	return nil, internalError(nil)
}

func (s *Server) DeleteWagWorkspace(ctx context.Context, req api.DeleteWagWorkspaceRequestObject) (api.DeleteWagWorkspaceResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	res, err := q(ctx).UnsetWagWorkspace(ctx, db.UnsetWagWorkspaceParams{OrgID: h.oid, ID: req.WorkspaceId})
	if err != nil {
		return nil, internalError(err)
	}
	if res.Problem == "forbidden" {
		return nil, problem(http.StatusForbidden, "forbidden", "Only its sponsor and the org's owners unbind it.")
	}
	if res.Workspace == "" {
		return nil, problem(http.StatusNotFound, "not_found", "The org has no such workspace binding.")
	}
	st := stateFrom(ctx)
	st.resource = "wag_workspace:" + req.WorkspaceId.String()
	st.detail = map[string]any{"workspace": res.Workspace}
	return api.DeleteWagWorkspace204Response{}, nil
}

func (s *Server) ListWagRequests(ctx context.Context, req api.ListWagRequestsRequestObject) (api.ListWagRequestsResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	all := false
	switch req.Params.State {
	case "", "pending":
	case "all":
		all = true
	default:
		return nil, invalid("state", "pending or all")
	}
	rows, err := q(ctx).WagPending(ctx, db.WagPendingParams{OrgID: h.oid, All: all})
	if err != nil {
		return nil, internalError(err)
	}
	out := api.WagRequestPage{Items: []api.WagRequest{}}
	for _, r := range rows {
		var decided *time.Time
		if r.DecidedAt.Unix() > 0 {
			at := r.DecidedAt
			decided = &at
		}
		out.Items = append(out.Items, api.WagRequest{Id: r.ID, WorkspaceId: r.WorkspaceID, Issuer: r.Issuer, Workspace: r.Workspace,
			As: api.WagWorkspaceKind(r.Kind), AgentId: r.AgentID, Sub: r.Sub, Nickname: r.Nickname, State: api.WagRequestState(r.State),
			FirstAt: r.FirstAt, LastAt: r.LastAt, DecidedBy: r.DecidedBy, DecidedAt: decided})
	}
	return api.ListWagRequests200JSONResponse(out), nil
}

func (s *Server) ApproveWagRequest(ctx context.Context, req api.ApproveWagRequestRequestObject) (api.ApproveWagRequestResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	display := req.Body.DisplayName
	kind := ""
	rows, err := q(ctx).WagPending(ctx, db.WagPendingParams{OrgID: h.oid, All: true})
	if err != nil {
		return nil, internalError(err)
	}
	var agentID, workspace string
	for _, r := range rows {
		if r.ID == req.RequestId {
			kind, agentID, workspace = r.Kind, r.AgentID, r.Workspace
		}
	}
	res, err := q(ctx).ApproveWag(ctx, db.ApproveWagParams{OrgID: h.oid, ID: req.RequestId, Login: req.Body.Login, DisplayName: display,
		At: s.now()})
	switch {
	case loginTaken(err):
		return nil, problem(http.StatusConflict, "name_taken", "A user, bot, agent or org already has that login.")
	case err != nil:
		return nil, internalError(err)
	}
	switch res.Problem {
	case "":
	case "not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The org has no such request.")
	case "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the org's owners approve outside agents.")
	case "decided":
		return nil, problem(http.StatusConflict, "decided", "It was rejected already.")
	case "sponsor":
		return nil, problem(http.StatusConflict, "sponsor_inactive", "The workspace binding's sponsor can't act now: bind it again.")
	default:
		return nil, problem(http.StatusBadRequest, res.Problem, "It can't be approved.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + res.PrincipalID.String()
	st.detail = map[string]any{"login": req.Body.Login, "kind": kind, "agent_id": agentID, "workspace": workspace,
		"request": req.RequestId}
	return api.ApproveWagRequest201JSONResponse{Login: req.Body.Login, As: api.WagWorkspaceKind(kind)}, nil
}

func (s *Server) RejectWagRequest(ctx context.Context, req api.RejectWagRequestRequestObject) (api.RejectWagRequestResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	pr, err := q(ctx).RejectWag(ctx, db.RejectWagParams{OrgID: h.oid, ID: req.RequestId, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch pr {
	case "":
	case "not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The org has no such request.")
	case "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the org's owners reject outside agents.")
	default:
		return nil, problem(http.StatusConflict, "decided", "It was rejected already.")
	}
	st := stateFrom(ctx)
	st.resource = "wag_request:" + req.RequestId.String()
	st.detail = map[string]any{"request": req.RequestId}
	return api.RejectWagRequest204Response{}, nil
}
