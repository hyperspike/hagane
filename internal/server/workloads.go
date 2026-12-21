package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Bots and agents (00019). Each belongs to an org and is a member of it.
// The org's owners manage its bots. A member creates agents that act for
// them, and they and the org's owners manage those. The functions behind
// every write check who may manage the principal (hagane_can_manage), so
// these handlers only turn their refusals into problems.

// Token lifetimes: every bot or agent token expires.
const (
	botTokenDefault   = 24 * time.Hour
	botTokenMax       = 30 * 24 * time.Hour
	agentTokenDefault = 8 * time.Hour
	agentTokenMax     = 7 * 24 * time.Hour
)

var nilID uuid.UUID

func workload(ctx context.Context, oid uuid.UUID, kind, login string) (db.ListWorkloadsRow, error) {
	rows, err := q(ctx).ListWorkloads(ctx, db.ListWorkloadsParams{OrgID: oid, Kind: kind, Login: login, Lim: 1})
	if err != nil {
		return db.ListWorkloadsRow{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.ListWorkloadsRow{}, problem(http.StatusNotFound, "not_found", "The org has no "+kind+" with that login.")
	}
	return rows[0], nil
}

func listWorkloads(ctx context.Context, org, kind string, cursor api.CursorParam, lim api.LimitParam) ([]db.ListWorkloadsRow, api.CursorParam, error) {
	after, err := cursorOr(cursor)
	if err != nil {
		return nil, "", err
	}
	oid, err := orgID(ctx, org)
	if err != nil {
		return nil, "", err
	}
	limit := limitOr(lim)
	rows, err := q(ctx).ListWorkloads(ctx, db.ListWorkloadsParams{OrgID: oid, Kind: kind, After: after, Lim: int32(limit + 1)})
	if err != nil {
		return nil, "", internalError(err)
	}
	var next api.CursorParam
	if len(rows) > limit {
		next, rows = encodeCursor(rows[limit-1].Login), rows[:limit]
	}
	return rows, next, nil
}

func cannotManage(kind string) *Problem {
	if kind == "bot" {
		return problem(http.StatusForbidden, "forbidden", "Only the org's owners manage its bots.")
	}
	return problem(http.StatusForbidden, "forbidden", "Only the agent's human and the org's owners manage it.")
}

func loginTaken(err error) bool {
	return store.IsUniqueViolation(err, "namespaces_pkey") || store.IsUniqueViolation(err, "principals_login")
}

func spiffeTaken(err error) bool {
	return store.IsUniqueViolation(err, "principals_spiffe")
}

func badSPIFFE(err error) bool {
	return store.IsCode(err, "23514")
}

func spiffeProblem() *Problem {
	return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "That isn't a SPIFFE ID.",
		Errors: []FieldError{{Field: "spiffe_id", Message: "must be spiffe://trust-domain/path"}}}
}

func (s *Server) createWorkload(ctx context.Context, org, kind, login, display, descr string, spiffe *string) (uuid.UUID, uuid.UUID, error) {
	oid, err := orgID(ctx, org)
	if err != nil {
		return nilID, nilID, err
	}
	if kind == "agent" && principalFrom(ctx).Kind != "user" {
		return nilID, nilID, problem(http.StatusForbidden, "forbidden", "Only users create agents.")
	}
	id, err := q(ctx).CreateWorkload(ctx, db.CreateWorkloadParams{OrgID: oid, Kind: kind, Login: login,
		DisplayName: display, Description: descr, SpiffeID: spiffe, At: s.now()})
	switch {
	case loginTaken(err):
		return nilID, nilID, problem(http.StatusConflict, "name_taken", "A user, bot, agent or org already has that login.")
	case spiffeTaken(err):
		return nilID, nilID, problem(http.StatusConflict, "spiffe_id_taken", "Another bot is bound to that SPIFFE ID.")
	case badSPIFFE(err):
		return nilID, nilID, spiffeProblem()
	case err != nil:
		return nilID, nilID, internalError(err)
	case id == nilID:
		return nilID, nilID, cannotManage(kind)
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + id.String()
	st.detail = map[string]any{"login": login, "kind": kind}
	return oid, id, nil
}

// --- bots ---

func botAPI(org string, r db.ListWorkloadsRow) api.Bot {
	b := api.Bot{Login: r.Login, DisplayName: r.DisplayName, Description: r.Description, Org: org, CreatedAt: r.CreatedAt}
	if r.SpiffeID != nil {
		b.SpiffeId = *r.SpiffeID
	}
	return b
}

func (s *Server) ListBots(ctx context.Context, req api.ListBotsRequestObject) (api.ListBotsResponseObject, error) {
	rows, next, err := listWorkloads(ctx, req.Org, "bot", req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	page := api.BotPage{Items: []api.Bot{}, NextCursor: next}
	for _, r := range rows {
		page.Items = append(page.Items, botAPI(req.Org, r))
	}
	return api.ListBots200JSONResponse(page), nil
}

func (s *Server) GetBot(ctx context.Context, req api.GetBotRequestObject) (api.GetBotResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b, err := workload(ctx, oid, "bot", req.Login)
	if err != nil {
		return nil, err
	}
	return api.GetBot200JSONResponse(botAPI(req.Org, b)), nil
}

func (s *Server) CreateBot(ctx context.Context, req api.CreateBotRequestObject) (api.CreateBotResponseObject, error) {
	var spiffe *string
	if req.Body.SpiffeId != "" {
		spiffe = &req.Body.SpiffeId
		oid, err := orgID(ctx, req.Org)
		if err != nil {
			return nil, err
		}
		if err := checkSPIFFE(ctx, oid, *spiffe); err != nil {
			return nil, err
		}
	}
	oid, _, err := s.createWorkload(ctx, req.Org, "bot", req.Body.Login, req.Body.DisplayName, req.Body.Description, spiffe)
	if err != nil {
		return nil, err
	}
	b, err := workload(ctx, oid, "bot", req.Body.Login)
	if err != nil {
		return nil, err
	}
	return api.CreateBot201JSONResponse(botAPI(req.Org, b)), nil
}

func (s *Server) UpdateBot(ctx context.Context, req api.UpdateBotRequestObject) (api.UpdateBotResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b, err := workload(ctx, oid, "bot", req.Login)
	if err != nil {
		return nil, err
	}
	arg := db.UpdateWorkloadParams{ID: b.ID, DisplayName: req.Body.DisplayName, Description: req.Body.Description}
	if req.Body.SpiffeId != nil {
		arg.SetSpiffe = true
		if *req.Body.SpiffeId != "" {
			if err := checkSPIFFE(ctx, oid, *req.Body.SpiffeId); err != nil {
				return nil, err
			}
			arg.SpiffeID = req.Body.SpiffeId
		}
	}
	ok, err := q(ctx).UpdateWorkload(ctx, arg)
	switch {
	case spiffeTaken(err):
		return nil, problem(http.StatusConflict, "spiffe_id_taken", "Another bot is bound to that SPIFFE ID.")
	case badSPIFFE(err):
		return nil, spiffeProblem()
	case err != nil:
		return nil, internalError(err)
	case !ok:
		return nil, cannotManage("bot")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + b.ID.String()
	st.detail = map[string]any{"login": b.Login}
	if arg.SetSpiffe {
		st.detail["spiffe_id"] = req.Body.SpiffeId
	}
	b, err = workload(ctx, oid, "bot", req.Login)
	if err != nil {
		return nil, err
	}
	return api.UpdateBot200JSONResponse(botAPI(req.Org, b)), nil
}

func (s *Server) deleteWorkload(ctx context.Context, org, kind, login string) error {
	oid, err := orgID(ctx, org)
	if err != nil {
		return err
	}
	w, err := workload(ctx, oid, kind, login)
	if err != nil {
		return err
	}
	ok, err := q(ctx).DeleteWorkload(ctx, db.DeleteWorkloadParams{ID: w.ID, At: s.now()})
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return cannotManage(kind)
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login}
	return nil
}

func (s *Server) DeleteBot(ctx context.Context, req api.DeleteBotRequestObject) (api.DeleteBotResponseObject, error) {
	if err := s.deleteWorkload(ctx, req.Org, "bot", req.Login); err != nil {
		return nil, err
	}
	return api.DeleteBot204Response{}, nil
}

// --- tokens ---

// managed is the org's bot or agent, if the caller may manage it.
func managed(ctx context.Context, org, kind, login string) (uuid.UUID, db.ListWorkloadsRow, error) {
	oid, err := orgID(ctx, org)
	if err != nil {
		return nilID, db.ListWorkloadsRow{}, err
	}
	w, err := workload(ctx, oid, kind, login)
	if err != nil {
		return nilID, db.ListWorkloadsRow{}, err
	}
	ok, err := q(ctx).CanManage(ctx, w.ID)
	if err != nil {
		return nilID, db.ListWorkloadsRow{}, internalError(err)
	}
	if !ok {
		return nilID, db.ListWorkloadsRow{}, cannotManage(kind)
	}
	return oid, w, nil
}

func repoNames(ctx context.Context, ids []uuid.UUID) ([]string, error) {
	if ids == nil {
		return nil, nil
	}
	rows, err := q(ctx).RepoNames(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	names := []string{}
	for _, r := range rows {
		names = append(names, r.Name)
	}
	slices.Sort(names)
	return names, nil
}

func (s *Server) listTokens(ctx context.Context, org, kind, login string) (api.WorkloadTokenPage, error) {
	_, w, err := managed(ctx, org, kind, login)
	if err != nil {
		return api.WorkloadTokenPage{}, err
	}
	rows, err := q(ctx).WorkloadTokens(ctx, w.ID)
	if err != nil {
		return api.WorkloadTokenPage{}, internalError(err)
	}
	page := api.WorkloadTokenPage{Items: []api.WorkloadToken{}}
	for _, r := range rows {
		t := api.WorkloadToken{Id: r.ID, Name: r.Name, Permissions: r.Permissions, CreatedAt: r.CreatedAt,
			ExpiresAt: r.ExpiresAt, Revoked: r.Revoked}
		if !r.LastUsedAt.Equal(time.Unix(0, 0)) {
			t.LastUsedAt = r.LastUsedAt
		}
		if t.Repositories, err = repoNames(ctx, r.RepoIds); err != nil {
			return api.WorkloadTokenPage{}, err
		}
		page.Items = append(page.Items, t)
	}
	return page, nil
}

func tokenField(field, detail string) *Problem {
	return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: detail,
		Errors: []FieldError{{Field: field, Message: detail}}}
}

// mintToken makes a token for the org's bot or agent. Scopes and
// repositories narrow it. When the caller's own credential is narrowed,
// what it mints is narrowed within it, so a narrowed token can't mint a
// broader one: it holds at most the caller's permissions, and naming a
// repository outside the caller's is a 400.
func (s *Server) mintToken(ctx context.Context, org, kind, login string, body api.CreateWorkloadToken) (api.NewWorkloadToken, error) {
	oid, w, err := managed(ctx, org, kind, login)
	if err != nil {
		return api.NewWorkloadToken{}, err
	}
	def, max := botTokenDefault, botTokenMax
	if kind == "agent" {
		def, max = agentTokenDefault, agentTokenMax
	}
	life := def
	if body.ExpiresIn != 0 {
		life = time.Duration(body.ExpiresIn) * time.Second
	}
	if life > max {
		return api.NewWorkloadToken{}, tokenField("expires_in", "A "+kind+"'s token lives at most "+max.String()+".")
	}

	var perms []string
	if body.Scopes != nil {
		perms = []string{}
		for _, sc := range body.Scopes {
			ps, ok := specmeta.Scopes[sc]
			if !ok {
				return api.NewWorkloadToken{}, tokenField("scopes", "No scope is called "+sc+".")
			}
			for _, p := range ps {
				if !slices.Contains(perms, p) {
					perms = append(perms, p)
				}
			}
		}
		slices.Sort(perms)
	}
	var repos []uuid.UUID
	if body.Repositories != nil {
		repos = []uuid.UUID{}
		for _, name := range body.Repositories {
			r, err := q(ctx).OrgRepoID(ctx, db.OrgRepoIDParams{OrgID: oid, Name: name})
			if store.NotFound(err) {
				return api.NewWorkloadToken{}, tokenField("repositories", "The org has no repository called "+name+".")
			}
			if err != nil {
				return api.NewWorkloadToken{}, internalError(err)
			}
			repos = append(repos, r.ID)
		}
	}
	if cred := credentialFrom(ctx); cred != nil {
		if cred.Perms != nil {
			if perms == nil {
				perms = slices.Clone(cred.Perms)
			} else {
				perms = slices.DeleteFunc(perms, func(p string) bool { return !slices.Contains(cred.Perms, p) })
				if len(perms) == 0 {
					return api.NewWorkloadToken{}, tokenField("scopes", "Your token holds none of those scopes' permissions.")
				}
			}
		}
		if cred.Repos != nil {
			if repos == nil {
				for _, r := range cred.Repos {
					repos = append(repos, uuid.MustParse(r))
				}
			} else {
				for i, r := range repos {
					if !slices.Contains(cred.Repos, r.String()) {
						return api.NewWorkloadToken{}, tokenField("repositories", "Your token doesn't cover "+body.Repositories[i]+".")
					}
				}
			}
		}
	}

	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return api.NewWorkloadToken{}, internalError(err)
	}
	secret := "hg" + kind + "_" + base64.RawURLEncoding.EncodeToString(b)
	now := s.now()
	expires := now.Add(life)
	id, err := q(ctx).MintWorkloadToken(ctx, db.MintWorkloadTokenParams{ID: w.ID, SecretHash: hashSecret(secret),
		Name: body.Name, Permissions: perms, RepoIds: repos, ExpiresAt: expires, At: now})
	if err != nil {
		return api.NewWorkloadToken{}, internalError(err)
	}
	if id == nilID {
		return api.NewWorkloadToken{}, cannotManage(kind)
	}
	names, err := repoNames(ctx, repos)
	if err != nil {
		return api.NewWorkloadToken{}, err
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login, "token_id": id.String(), "expires_at": expires, "permissions": perms,
		"repositories": names}
	return api.NewWorkloadToken{Id: id, Name: body.Name, Token: secret, Permissions: perms, Repositories: names,
		ExpiresAt: expires}, nil
}

func (s *Server) revokeToken(ctx context.Context, org, kind, login string, tid uuid.UUID) error {
	_, w, err := managed(ctx, org, kind, login)
	if err != nil {
		return err
	}
	ok, err := q(ctx).RevokeWorkloadToken(ctx, db.RevokeWorkloadTokenParams{ID: w.ID, TokenID: tid, At: s.now()})
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return problem(http.StatusNotFound, "not_found", "It has no live token with that id.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login, "token_id": tid.String()}
	return nil
}

func (s *Server) ListBotTokens(ctx context.Context, req api.ListBotTokensRequestObject) (api.ListBotTokensResponseObject, error) {
	page, err := s.listTokens(ctx, req.Org, "bot", req.Login)
	if err != nil {
		return nil, err
	}
	return api.ListBotTokens200JSONResponse(page), nil
}

func (s *Server) CreateBotToken(ctx context.Context, req api.CreateBotTokenRequestObject) (api.CreateBotTokenResponseObject, error) {
	t, err := s.mintToken(ctx, req.Org, "bot", req.Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateBotToken201JSONResponse(t), nil
}

func (s *Server) RevokeBotToken(ctx context.Context, req api.RevokeBotTokenRequestObject) (api.RevokeBotTokenResponseObject, error) {
	if err := s.revokeToken(ctx, req.Org, "bot", req.Login, req.TokenId); err != nil {
		return nil, err
	}
	return api.RevokeBotToken204Response{}, nil
}

// --- agents ---

func (s *Server) agentsAPI(ctx context.Context, org string, rows []db.ListWorkloadsRow) ([]api.Agent, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	grants, err := q(ctx).AgentRepos(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]api.Agent, len(rows))
	for i, r := range rows {
		out[i] = api.Agent{Login: r.Login, DisplayName: r.DisplayName, Description: r.Description, Org: org,
			OnBehalfOf: r.OnBehalfLogin, CreatedAt: r.CreatedAt, Repositories: []api.AgentRepository{}}
		for _, g := range grants {
			if g.AgentID == r.ID {
				out[i].Repositories = append(out[i].Repositories, api.AgentRepository{Repository: g.Repository, Role: g.Role})
			}
		}
	}
	return out, nil
}

func (s *Server) agent(ctx context.Context, org string, oid uuid.UUID, login string) (api.Agent, error) {
	a, err := workload(ctx, oid, "agent", login)
	if err != nil {
		return api.Agent{}, err
	}
	out, err := s.agentsAPI(ctx, org, []db.ListWorkloadsRow{a})
	if err != nil {
		return api.Agent{}, err
	}
	return out[0], nil
}

func (s *Server) ListAgents(ctx context.Context, req api.ListAgentsRequestObject) (api.ListAgentsResponseObject, error) {
	rows, next, err := listWorkloads(ctx, req.Org, "agent", req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	items, err := s.agentsAPI(ctx, req.Org, rows)
	if err != nil {
		return nil, err
	}
	return api.ListAgents200JSONResponse(api.AgentPage{Items: items, NextCursor: next}), nil
}

func (s *Server) GetAgent(ctx context.Context, req api.GetAgentRequestObject) (api.GetAgentResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	a, err := s.agent(ctx, req.Org, oid, req.Login)
	if err != nil {
		return nil, err
	}
	return api.GetAgent200JSONResponse(a), nil
}

// setAgentRepo gives agent id role on the org's repo, or takes it away
// (role ""). The repo must be one the caller can see.
func setAgentRepo(ctx context.Context, oid, id uuid.UUID, repo, role string) (string, error) {
	r, err := q(ctx).OrgRepoID(ctx, db.OrgRepoIDParams{OrgID: oid, Name: repo})
	if store.NotFound(err) {
		return "", problem(http.StatusNotFound, "not_found", "The org has no repository called "+repo+".")
	}
	if err != nil {
		return "", internalError(err)
	}
	var rid *uuid.UUID
	if role != "" {
		rl, err := q(ctx).FindRepoRole(ctx, db.FindRepoRoleParams{OrgID: oid, Name: role})
		if store.NotFound(err) {
			return "", badRole("No repo role has that name.")
		}
		if err != nil {
			return "", internalError(err)
		}
		rid = &rl.ID
	}
	ok, err := q(ctx).SetAgentRepo(ctx, db.SetAgentRepoParams{ID: id, RepoID: r.ID, RoleID: rid})
	if err != nil {
		return "", internalError(err)
	}
	if !ok {
		return "", cannotManage("agent")
	}
	return r.Name, nil
}

func (s *Server) CreateAgent(ctx context.Context, req api.CreateAgentRequestObject) (api.CreateAgentResponseObject, error) {
	oid, id, err := s.createWorkload(ctx, req.Org, "agent", req.Body.Login, req.Body.DisplayName, req.Body.Description, nil)
	if err != nil {
		return nil, err
	}
	for _, g := range req.Body.Repositories {
		if _, err := setAgentRepo(ctx, oid, id, g.Repository, g.Role); err != nil {
			return nil, err
		}
	}
	a, err := s.agent(ctx, req.Org, oid, req.Body.Login)
	if err != nil {
		return nil, err
	}
	stateFrom(ctx).detail["repositories"] = a.Repositories
	return api.CreateAgent201JSONResponse(a), nil
}

func (s *Server) UpdateAgent(ctx context.Context, req api.UpdateAgentRequestObject) (api.UpdateAgentResponseObject, error) {
	oid, w, err := managed(ctx, req.Org, "agent", req.Login)
	if err != nil {
		return nil, err
	}
	ok, err := q(ctx).UpdateWorkload(ctx, db.UpdateWorkloadParams{ID: w.ID, DisplayName: req.Body.DisplayName,
		Description: req.Body.Description})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, cannotManage("agent")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login}
	a, err := s.agent(ctx, req.Org, oid, req.Login)
	if err != nil {
		return nil, err
	}
	return api.UpdateAgent200JSONResponse(a), nil
}

func (s *Server) DeleteAgent(ctx context.Context, req api.DeleteAgentRequestObject) (api.DeleteAgentResponseObject, error) {
	if err := s.deleteWorkload(ctx, req.Org, "agent", req.Login); err != nil {
		return nil, err
	}
	return api.DeleteAgent204Response{}, nil
}

func (s *Server) ListAgentTokens(ctx context.Context, req api.ListAgentTokensRequestObject) (api.ListAgentTokensResponseObject, error) {
	page, err := s.listTokens(ctx, req.Org, "agent", req.Login)
	if err != nil {
		return nil, err
	}
	return api.ListAgentTokens200JSONResponse(page), nil
}

func (s *Server) CreateAgentToken(ctx context.Context, req api.CreateAgentTokenRequestObject) (api.CreateAgentTokenResponseObject, error) {
	t, err := s.mintToken(ctx, req.Org, "agent", req.Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateAgentToken201JSONResponse(t), nil
}

func (s *Server) RevokeAgentToken(ctx context.Context, req api.RevokeAgentTokenRequestObject) (api.RevokeAgentTokenResponseObject, error) {
	if err := s.revokeToken(ctx, req.Org, "agent", req.Login, req.TokenId); err != nil {
		return nil, err
	}
	return api.RevokeAgentToken204Response{}, nil
}

func (s *Server) SetAgentRepository(ctx context.Context, req api.SetAgentRepositoryRequestObject) (api.SetAgentRepositoryResponseObject, error) {
	oid, w, err := managed(ctx, req.Org, "agent", req.Login)
	if err != nil {
		return nil, err
	}
	name, err := setAgentRepo(ctx, oid, w.ID, req.Repo, req.Body.Role)
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login, "repository": name, "role": req.Body.Role}
	return api.SetAgentRepository200JSONResponse{Repository: name, Role: req.Body.Role}, nil
}

func (s *Server) RemoveAgentRepository(ctx context.Context, req api.RemoveAgentRepositoryRequestObject) (api.RemoveAgentRepositoryResponseObject, error) {
	oid, w, err := managed(ctx, req.Org, "agent", req.Login)
	if err != nil {
		return nil, err
	}
	name, err := setAgentRepo(ctx, oid, w.ID, req.Repo, "")
	if err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login, "repository": name}
	return api.RemoveAgentRepository204Response{}, nil
}
