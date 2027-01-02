package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/spiffe"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Bots and agents (00019). Each belongs to an org and is a member of it,
// but for the enterprise's own bots (00027), which belong to none. The
// org's owners manage its bots, the enterprise's owners the enterprise's. A member creates agents that act for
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

// home is where a bot or agent belongs: an org, or (org "") the
// enterprise itself.
type home struct {
	org string
	oid uuid.UUID
	eid uuid.UUID
}

func orgHome(ctx context.Context, org string) (home, error) {
	oid, err := orgID(ctx, org)
	return home{org: org, oid: oid}, err
}

func enterpriseHome(ctx context.Context, enterprise string) (home, error) {
	eid, err := enterpriseID(ctx, enterprise)
	return home{eid: eid}, err
}

func (h home) enterprise() bool { return h.org == "" }

func (h home) where() string {
	if h.enterprise() {
		return "The enterprise"
	}
	return "The org"
}

func workloads(ctx context.Context, h home, kind, login, after string, lim int32) ([]db.ListWorkloadsRow, error) {
	if !h.enterprise() {
		rows, err := q(ctx).ListWorkloads(ctx, db.ListWorkloadsParams{OrgID: h.oid, Kind: kind, Login: login, After: after, Lim: lim})
		if err != nil {
			return nil, internalError(err)
		}
		return rows, nil
	}
	rows, err := q(ctx).ListEnterpriseBots(ctx, db.ListEnterpriseBotsParams{EnterpriseID: h.eid, Login: login, After: after, Lim: lim})
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]db.ListWorkloadsRow, len(rows))
	for i, r := range rows {
		out[i] = db.ListWorkloadsRow{ID: r.ID, Login: r.Login, DisplayName: r.DisplayName, Description: r.Description,
			SpiffeID: r.SpiffeID, SpiffePermissions: r.SpiffePermissions, CreatedAt: r.CreatedAt}
	}
	return out, nil
}

func workload(ctx context.Context, h home, kind, login string) (db.ListWorkloadsRow, error) {
	rows, err := workloads(ctx, h, kind, login, "", 1)
	if err != nil {
		return db.ListWorkloadsRow{}, err
	}
	if len(rows) == 0 {
		return db.ListWorkloadsRow{}, problem(http.StatusNotFound, "not_found", h.where()+" has no "+kind+" with that login.")
	}
	return rows[0], nil
}

func listWorkloads(ctx context.Context, h home, kind string, cursor api.CursorParam, lim api.LimitParam) ([]db.ListWorkloadsRow, api.CursorParam, error) {
	after, err := cursorOr(cursor)
	if err != nil {
		return nil, "", err
	}
	limit := limitOr(lim)
	rows, err := workloads(ctx, h, kind, "", after, int32(limit+1)) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, "", err
	}
	var next api.CursorParam
	if len(rows) > limit {
		next, rows = encodeCursor(rows[limit-1].Login), rows[:limit]
	}
	return rows, next, nil
}

func cannotManage(h home, kind string) *Problem {
	switch {
	case kind == "bot" && h.enterprise():
		return problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners manage its bots.")
	case kind == "bot":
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

// spiffeUnbindable: a trust domain says no bot may be bound to the ID.
func spiffeUnbindable(err error) bool {
	return store.IsConstraint(err, "principals_spiffe_unbindable")
}

func unbindableProblem() *Problem {
	return problem(http.StatusConflict, "spiffe_id_unbindable",
		"The trust domain says no bot may be bound to that SPIFFE ID, such as an agent sandbox's.")
}

func badSPIFFE(err error) bool {
	return store.IsCode(err, "23514")
}

func spiffeProblem() *Problem {
	return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: "That isn't a SPIFFE ID.",
		Errors: []FieldError{{Field: "spiffe_id", Message: "must be spiffe://trust-domain/path"}}}
}

func (s *Server) createWorkload(ctx context.Context, h home, kind, login, display, descr string, spiffe *string) (uuid.UUID, error) {
	if kind == "agent" && principalFrom(ctx).Kind != "user" {
		return nilID, problem(http.StatusForbidden, "forbidden", "Only users create agents.")
	}
	var id uuid.UUID
	var err error
	if h.enterprise() {
		id, err = q(ctx).CreateEnterpriseBot(ctx, db.CreateEnterpriseBotParams{EnterpriseID: h.eid, Login: login,
			DisplayName: display, Description: descr, SpiffeID: spiffe, At: s.now()})
	} else {
		id, err = q(ctx).CreateWorkload(ctx, db.CreateWorkloadParams{OrgID: h.oid, Kind: kind, Login: login,
			DisplayName: display, Description: descr, SpiffeID: spiffe, At: s.now()})
	}
	switch {
	case loginTaken(err):
		return nilID, problem(http.StatusConflict, "name_taken", "A user, bot, agent or org already has that login.")
	case spiffeTaken(err):
		return nilID, problem(http.StatusConflict, "spiffe_id_taken", "Another bot is bound to that SPIFFE ID.")
	case spiffeUnbindable(err):
		return nilID, unbindableProblem()
	case badSPIFFE(err):
		return nilID, spiffeProblem()
	case err != nil:
		return nilID, internalError(err)
	case id == nilID:
		return nilID, cannotManage(h, kind)
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + id.String()
	st.detail = map[string]any{"login": login, "kind": kind}
	if h.enterprise() {
		st.detail["enterprise_bot"] = true
	}
	return id, nil
}

// --- bots ---

func (s *Server) botAPI(ctx context.Context, h home, r db.ListWorkloadsRow) (api.Bot, error) {
	b := api.Bot{Login: r.Login, DisplayName: r.DisplayName, Description: r.Description, Org: h.org, CreatedAt: r.CreatedAt}
	if r.SpiffeID != nil {
		b.SpiffeId = *r.SpiffeID
	}
	b.SpiffePermissions = r.SpiffePermissions
	if !h.enterprise() {
		bound, err := s.wagBindings(ctx, h, []uuid.UUID{r.ID})
		if err != nil {
			return api.Bot{}, err
		}
		b.Wag = bound[r.ID]
	}
	if h.enterprise() {
		orgs, err := q(ctx).BotOrgs(ctx, r.ID)
		if err != nil {
			return api.Bot{}, internalError(err)
		}
		b.MemberOf = orgs
	}
	return b, nil
}

func (s *Server) listBots(ctx context.Context, h home, cursor api.CursorParam, lim api.LimitParam) (api.BotPage, error) {
	rows, next, err := listWorkloads(ctx, h, "bot", cursor, lim)
	if err != nil {
		return api.BotPage{}, err
	}
	page := api.BotPage{Items: []api.Bot{}, NextCursor: next}
	for _, r := range rows {
		b, err := s.botAPI(ctx, h, r)
		if err != nil {
			return api.BotPage{}, err
		}
		page.Items = append(page.Items, b)
	}
	return page, nil
}

func (s *Server) getBot(ctx context.Context, h home, login string) (api.Bot, error) {
	b, err := workload(ctx, h, "bot", login)
	if err != nil {
		return api.Bot{}, err
	}
	return s.botAPI(ctx, h, b)
}

// checkHomeSPIFFE checks the bot's enterprise trusts the SPIFFE ID's trust domain.
func checkHomeSPIFFE(ctx context.Context, h home, id string) error {
	if !h.enterprise() {
		return checkSPIFFE(ctx, h.oid, id)
	}
	td, err := spiffe.TrustDomain(id)
	if err != nil {
		return spiffeProblem()
	}
	ok, err := q(ctx).EnterpriseTrustsDomain(ctx, db.EnterpriseTrustsDomainParams{EnterpriseID: h.eid, TrustDomain: td})
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return untrustedDomain(td)
	}
	return nil
}

func (s *Server) createBot(ctx context.Context, h home, body api.CreateBot) (api.Bot, error) {
	var sp *string
	if body.SpiffeId != "" {
		sp = &body.SpiffeId
		if err := checkHomeSPIFFE(ctx, h, *sp); err != nil {
			return api.Bot{}, err
		}
	}
	id, err := s.createWorkload(ctx, h, "bot", body.Login, body.DisplayName, body.Description, sp)
	if err != nil {
		return api.Bot{}, err
	}
	perms, err := s.setSpiffeScopes(ctx, h, id, body.SpiffeScopes)
	if err != nil {
		return api.Bot{}, err
	}
	if perms != nil {
		stateFrom(ctx).detail["spiffe_permissions"] = perms
	}
	return s.getBot(ctx, h, body.Login)
}

// setSpiffeScopes narrows bot id's SVIDs to scopes (none: all its roles
// give), within the caller's own credential, as a token it minted would
// be. It returns the permissions they hold.
func (s *Server) setSpiffeScopes(ctx context.Context, h home, id uuid.UUID, scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		scopes = nil
	}
	perms, _, err := narrowToken(ctx, h, scopes, nil)
	if err != nil {
		return nil, err
	}
	ok, err := q(ctx).SetSpiffePermissions(ctx, db.SetSpiffePermissionsParams{ID: id, Permissions: perms})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, cannotManage(h, "bot")
	}
	return perms, nil
}

func (s *Server) updateBot(ctx context.Context, h home, login string, body api.UpdateBot) (api.Bot, error) {
	b, err := workload(ctx, h, "bot", login)
	if err != nil {
		return api.Bot{}, err
	}
	arg := db.UpdateWorkloadParams{ID: b.ID, DisplayName: body.DisplayName, Description: body.Description}
	if body.SpiffeId != nil {
		arg.SetSpiffe = true
		if *body.SpiffeId != "" {
			if err := checkHomeSPIFFE(ctx, h, *body.SpiffeId); err != nil {
				return api.Bot{}, err
			}
			arg.SpiffeID = body.SpiffeId
		}
	}
	ok, err := q(ctx).UpdateWorkload(ctx, arg)
	switch {
	case spiffeTaken(err):
		return api.Bot{}, problem(http.StatusConflict, "spiffe_id_taken", "Another bot is bound to that SPIFFE ID.")
	case spiffeUnbindable(err):
		return api.Bot{}, unbindableProblem()
	case badSPIFFE(err):
		return api.Bot{}, spiffeProblem()
	case err != nil:
		return api.Bot{}, internalError(err)
	case !ok:
		return api.Bot{}, cannotManage(h, "bot")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + b.ID.String()
	st.detail = map[string]any{"login": b.Login}
	if arg.SetSpiffe {
		st.detail["spiffe_id"] = body.SpiffeId
	}
	if body.SpiffeScopes != nil {
		perms, err := s.setSpiffeScopes(ctx, h, b.ID, *body.SpiffeScopes)
		if err != nil {
			return api.Bot{}, err
		}
		st.detail["spiffe_permissions"] = perms
	}
	return s.getBot(ctx, h, login)
}

func (s *Server) ListBots(ctx context.Context, req api.ListBotsRequestObject) (api.ListBotsResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	page, err := s.listBots(ctx, h, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListBots200JSONResponse(page), nil
}

func (s *Server) GetBot(ctx context.Context, req api.GetBotRequestObject) (api.GetBotResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b, err := s.getBot(ctx, h, req.Login)
	if err != nil {
		return nil, err
	}
	return api.GetBot200JSONResponse(b), nil
}

func (s *Server) CreateBot(ctx context.Context, req api.CreateBotRequestObject) (api.CreateBotResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b, err := s.createBot(ctx, h, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateBot201JSONResponse(b), nil
}

func (s *Server) UpdateBot(ctx context.Context, req api.UpdateBotRequestObject) (api.UpdateBotResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	b, err := s.updateBot(ctx, h, req.Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateBot200JSONResponse(b), nil
}

func (s *Server) deleteWorkload(ctx context.Context, h home, kind, login string) error {
	w, err := workload(ctx, h, kind, login)
	if err != nil {
		return err
	}
	ok, err := q(ctx).DeleteWorkload(ctx, db.DeleteWorkloadParams{ID: w.ID, At: s.now()})
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return cannotManage(h, kind)
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login}
	return nil
}

func (s *Server) DeleteBot(ctx context.Context, req api.DeleteBotRequestObject) (api.DeleteBotResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteWorkload(ctx, h, "bot", req.Login); err != nil {
		return nil, err
	}
	return api.DeleteBot204Response{}, nil
}

// --- the enterprise's own bots ---

func (s *Server) ListEnterpriseBots(ctx context.Context, req api.ListEnterpriseBotsRequestObject) (api.ListEnterpriseBotsResponseObject, error) {
	h, err := enterpriseHome(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	page, err := s.listBots(ctx, h, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseBots200JSONResponse(page), nil
}

func (s *Server) GetEnterpriseBot(ctx context.Context, req api.GetEnterpriseBotRequestObject) (api.GetEnterpriseBotResponseObject, error) {
	h, err := enterpriseHome(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b, err := s.getBot(ctx, h, req.Login)
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseBot200JSONResponse(b), nil
}

func (s *Server) CreateEnterpriseBot(ctx context.Context, req api.CreateEnterpriseBotRequestObject) (api.CreateEnterpriseBotResponseObject, error) {
	h, err := enterpriseHome(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b, err := s.createBot(ctx, h, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateEnterpriseBot201JSONResponse(b), nil
}

func (s *Server) UpdateEnterpriseBot(ctx context.Context, req api.UpdateEnterpriseBotRequestObject) (api.UpdateEnterpriseBotResponseObject, error) {
	h, err := enterpriseHome(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b, err := s.updateBot(ctx, h, req.Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateEnterpriseBot200JSONResponse(b), nil
}

func (s *Server) DeleteEnterpriseBot(ctx context.Context, req api.DeleteEnterpriseBotRequestObject) (api.DeleteEnterpriseBotResponseObject, error) {
	h, err := enterpriseHome(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if err := s.deleteWorkload(ctx, h, "bot", req.Login); err != nil {
		return nil, err
	}
	return api.DeleteEnterpriseBot204Response{}, nil
}

func (s *Server) ListEnterpriseBotTokens(ctx context.Context, req api.ListEnterpriseBotTokensRequestObject) (api.ListEnterpriseBotTokensResponseObject, error) {
	h, err := enterpriseHome(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	page, err := s.listTokens(ctx, h, "bot", req.Login)
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseBotTokens200JSONResponse(page), nil
}

func (s *Server) CreateEnterpriseBotToken(ctx context.Context, req api.CreateEnterpriseBotTokenRequestObject) (api.CreateEnterpriseBotTokenResponseObject, error) {
	h, err := enterpriseHome(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	t, err := s.mintToken(ctx, h, "bot", req.Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateEnterpriseBotToken201JSONResponse(t), nil
}

func (s *Server) RevokeEnterpriseBotToken(ctx context.Context, req api.RevokeEnterpriseBotTokenRequestObject) (api.RevokeEnterpriseBotTokenResponseObject, error) {
	h, err := enterpriseHome(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if err := s.revokeToken(ctx, h, "bot", req.Login, req.TokenId); err != nil {
		return nil, err
	}
	return api.RevokeEnterpriseBotToken204Response{}, nil
}

// --- tokens ---

// managed is the bot or agent, if the caller may manage it.
func managed(ctx context.Context, h home, kind, login string) (db.ListWorkloadsRow, error) {
	w, err := workload(ctx, h, kind, login)
	if err != nil {
		return db.ListWorkloadsRow{}, err
	}
	ok, err := q(ctx).CanManage(ctx, w.ID)
	if err != nil {
		return db.ListWorkloadsRow{}, internalError(err)
	}
	if !ok {
		return db.ListWorkloadsRow{}, cannotManage(h, kind)
	}
	return w, nil
}

// repoNames names a token's repos: by name in an org, org/name for the
// enterprise's own bots.
func repoNames(ctx context.Context, h home, ids []uuid.UUID) ([]string, error) {
	if ids == nil {
		return nil, nil
	}
	names := []string{}
	if h.enterprise() {
		rows, err := q(ctx).RepoFullNames(ctx, ids)
		if err != nil {
			return nil, internalError(err)
		}
		for _, r := range rows {
			names = append(names, r.Name)
		}
	} else {
		rows, err := q(ctx).RepoNames(ctx, ids)
		if err != nil {
			return nil, internalError(err)
		}
		for _, r := range rows {
			names = append(names, r.Name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// tokenRepo resolves a repository a token is narrowed to.
func tokenRepo(ctx context.Context, h home, name string) (uuid.UUID, error) {
	if !h.enterprise() {
		r, err := q(ctx).OrgRepoID(ctx, db.OrgRepoIDParams{OrgID: h.oid, Name: name})
		if store.NotFound(err) {
			return nilID, tokenField("repositories", "The org has no repository called "+name+".")
		}
		if err != nil {
			return nilID, internalError(err)
		}
		return r.ID, nil
	}
	org, repo, ok := strings.Cut(name, "/")
	if !ok {
		return nilID, tokenField("repositories", "Name repositories as owner/name: "+name+".")
	}
	r, err := q(ctx).EnterpriseRepoID(ctx, db.EnterpriseRepoIDParams{EnterpriseID: h.eid, Org: org, Name: repo})
	if store.NotFound(err) {
		return nilID, tokenField("repositories", "The enterprise has no repository "+name+" you can see.")
	}
	if err != nil {
		return nilID, internalError(err)
	}
	return r.ID, nil
}

func (s *Server) listTokens(ctx context.Context, h home, kind, login string) (api.WorkloadTokenPage, error) {
	w, err := managed(ctx, h, kind, login)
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
			ExpiresAt: r.ExpiresAt, Revoked: r.Revoked, Run: r.Run}
		if !r.LastUsedAt.Equal(time.Unix(0, 0)) {
			t.LastUsedAt = r.LastUsedAt
		}
		if t.Repositories, err = repoNames(ctx, h, r.RepoIds); err != nil {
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

// narrowToken is what a new token is narrowed to: scopes' permissions and
// the named repositories (nil: not narrowed), within the caller's own
// credential.
func narrowToken(ctx context.Context, h home, scopes, repositories []string) ([]string, []uuid.UUID, error) {
	var perms []string
	if scopes != nil {
		perms = []string{}
		for _, sc := range scopes {
			ps, ok := specmeta.Scopes[sc]
			if !ok {
				return nil, nil, tokenField("scopes", "No scope is called "+sc+".")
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
	if repositories != nil {
		repos = []uuid.UUID{}
		for _, name := range repositories {
			id, err := tokenRepo(ctx, h, name)
			if err != nil {
				return nil, nil, err
			}
			repos = append(repos, id)
		}
	}
	if cred := credentialFrom(ctx); cred != nil {
		if cred.Perms != nil {
			if perms == nil {
				perms = slices.Clone(cred.Perms)
			} else {
				perms = slices.DeleteFunc(perms, func(p string) bool { return !slices.Contains(cred.Perms, p) })
				if len(perms) == 0 {
					return nil, nil, tokenField("scopes", "Your token holds none of those scopes' permissions.")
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
						return nil, nil, tokenField("repositories", "Your token doesn't cover "+repositories[i]+".")
					}
				}
			}
		}
	}
	return perms, repos, nil
}

// newTokenSecret is a new token of kind's secret.
func newTokenSecret(kind string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", internalError(err)
	}
	return "hg" + kind + "_" + base64.RawURLEncoding.EncodeToString(b), nil
}

// mintToken makes a token for a bot or agent. Scopes and
// repositories narrow it. When the caller's own credential is narrowed,
// what it mints is narrowed within it, so a narrowed token can't mint a
// broader one: it holds at most the caller's permissions, and naming a
// repository outside the caller's is a 400.
func (s *Server) mintToken(ctx context.Context, h home, kind, login string, body api.CreateWorkloadToken) (api.NewWorkloadToken, error) {
	w, err := managed(ctx, h, kind, login)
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

	perms, repos, err := narrowToken(ctx, h, body.Scopes, body.Repositories)
	if err != nil {
		return api.NewWorkloadToken{}, err
	}
	if err := meetsTokenPolicy(ctx, h, kind, life, perms); err != nil {
		return api.NewWorkloadToken{}, err
	}
	secret, err := newTokenSecret(kind)
	if err != nil {
		return api.NewWorkloadToken{}, err
	}
	now := s.now()
	expires := now.Add(life)
	id, err := q(ctx).MintWorkloadToken(ctx, db.MintWorkloadTokenParams{ID: w.ID, SecretHash: hashSecret(secret),
		Name: body.Name, Permissions: perms, RepoIds: repos, ExpiresAt: expires, At: now, Run: body.Run})
	if store.IsUniqueViolation(err, "credentials_run") {
		return api.NewWorkloadToken{}, problem(http.StatusConflict, "run_taken", "It already has a token for that run.")
	}
	if err != nil {
		return api.NewWorkloadToken{}, internalError(err)
	}
	if id == nilID {
		return api.NewWorkloadToken{}, cannotManage(h, kind)
	}
	names, err := repoNames(ctx, h, repos)
	if err != nil {
		return api.NewWorkloadToken{}, err
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login, "token_id": id.String(), "expires_at": expires, "permissions": perms,
		"repositories": names}
	if body.Run != "" {
		st.detail["run"] = body.Run
	}
	return api.NewWorkloadToken{Id: id, Name: body.Name, Token: secret, Permissions: perms, Repositories: names,
		ExpiresAt: expires, Run: body.Run}, nil
}

func (s *Server) revokeToken(ctx context.Context, h home, kind, login string, tid uuid.UUID) error {
	w, err := managed(ctx, h, kind, login)
	if err != nil {
		return err
	}
	var ok bool
	if inWindow(ctx) {
		// Through the maintenance window: managed has checked the caller
		// may; the token must be the workload's and live.
		rows, err := q(ctx).WorkloadTokens(ctx, w.ID)
		if err != nil {
			return internalError(err)
		}
		for _, r := range rows {
			if r.ID == tid && !r.Revoked && !s.denied(ctx, tid) {
				if err := s.windowRevoke(ctx, tid); err != nil {
					return err
				}
				ok = true
			}
		}
	} else {
		var err error
		if ok, err = q(ctx).RevokeWorkloadToken(ctx, db.RevokeWorkloadTokenParams{ID: w.ID, TokenID: tid, At: s.now()}); err != nil {
			return internalError(err)
		}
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
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	page, err := s.listTokens(ctx, h, "bot", req.Login)
	if err != nil {
		return nil, err
	}
	return api.ListBotTokens200JSONResponse(page), nil
}

func (s *Server) CreateBotToken(ctx context.Context, req api.CreateBotTokenRequestObject) (api.CreateBotTokenResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	t, err := s.mintToken(ctx, h, "bot", req.Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateBotToken201JSONResponse(t), nil
}

func (s *Server) RevokeBotToken(ctx context.Context, req api.RevokeBotTokenRequestObject) (api.RevokeBotTokenResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.revokeToken(ctx, h, "bot", req.Login, req.TokenId); err != nil {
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
	limits, err := q(ctx).AgentTaskLimits(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	narrowed, err := q(ctx).AgentModelNarrowings(ctx, ids)
	if err != nil {
		return nil, internalError(err)
	}
	bound, err := s.wagBindings(ctx, home{org: org}, ids)
	if err != nil {
		return nil, err
	}
	out := make([]api.Agent, len(rows))
	for i, r := range rows {
		out[i] = api.Agent{Login: r.Login, DisplayName: r.DisplayName, Description: r.Description, Org: org,
			OnBehalfOf: r.OnBehalfLogin, CreatedAt: r.CreatedAt, Repositories: []api.AgentRepository{}, Wag: bound[r.ID]}
		for _, l := range limits {
			if l.AgentID == r.ID {
				out[i].TaskBudget = api.AgentTaskBudget{MonthlyCost: l.MonthlyCost, MaxRunning: int(l.MaxRunning), MaxCost: l.MaxCost}
			}
		}
		out[i].Models = []string{}
		for _, n := range narrowed {
			if n.AgentID == r.ID {
				out[i].Models = n.Models
			}
		}
		for _, g := range grants {
			if g.AgentID == r.ID {
				out[i].Repositories = append(out[i].Repositories, api.AgentRepository{Repository: g.Repository, Role: g.Role})
			}
		}
	}
	return out, nil
}

func (s *Server) agent(ctx context.Context, org string, oid uuid.UUID, login string) (api.Agent, error) {
	a, err := workload(ctx, home{org: org, oid: oid}, "agent", login)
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
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	rows, next, err := listWorkloads(ctx, h, "agent", req.Params.Cursor, req.Params.Limit)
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
		return "", cannotManage(home{}, "agent")
	}
	return r.Name, nil
}

func (s *Server) CreateAgent(ctx context.Context, req api.CreateAgentRequestObject) (api.CreateAgentResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	oid := h.oid
	id, err := s.createWorkload(ctx, h, "agent", req.Body.Login, req.Body.DisplayName, req.Body.Description, nil)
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
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	oid := h.oid
	w, err := managed(ctx, h, "agent", req.Login)
	if err != nil {
		return nil, err
	}
	ok, err := q(ctx).UpdateWorkload(ctx, db.UpdateWorkloadParams{ID: w.ID, DisplayName: req.Body.DisplayName,
		Description: req.Body.Description})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, cannotManage(h, "agent")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login}
	if b := req.Body.TaskBudget; b != nil {
		// What its agent tasks may spend (00162).
		arg := db.SetAgentTaskLimitsParams{Agent: w.ID, MonthlyCost: b.MonthlyCost, MaxCost: b.MaxCost, At: s.now()}
		if b.MaxRunning != nil {
			n := int32(*b.MaxRunning) // #nosec G115 -- the spec bounds max_running to 1-1000
			arg.MaxRunning = &n
		}
		p, err := q(ctx).SetAgentTaskLimits(ctx, arg)
		if err != nil {
			return nil, internalError(err)
		}
		if p != "" {
			return nil, cannotManage(h, "agent")
		}
		st.detail["task_budget"] = b
	}
	if m := req.Body.Models; m != nil {
		// Its own narrowing of the org's model allowlist (00450).
		list, err := s.setAgentModelNarrowing(ctx, h, w.ID, *m)
		if err != nil {
			return nil, err
		}
		st.detail["models"] = list
	}
	a, err := s.agent(ctx, req.Org, oid, req.Login)
	if err != nil {
		return nil, err
	}
	return api.UpdateAgent200JSONResponse(a), nil
}

func (s *Server) DeleteAgent(ctx context.Context, req api.DeleteAgentRequestObject) (api.DeleteAgentResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteWorkload(ctx, h, "agent", req.Login); err != nil {
		return nil, err
	}
	return api.DeleteAgent204Response{}, nil
}

func (s *Server) ListAgentTokens(ctx context.Context, req api.ListAgentTokensRequestObject) (api.ListAgentTokensResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	page, err := s.listTokens(ctx, h, "agent", req.Login)
	if err != nil {
		return nil, err
	}
	return api.ListAgentTokens200JSONResponse(page), nil
}

func (s *Server) CreateAgentToken(ctx context.Context, req api.CreateAgentTokenRequestObject) (api.CreateAgentTokenResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	t, err := s.mintToken(ctx, h, "agent", req.Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateAgentToken201JSONResponse(t), nil
}

func (s *Server) RevokeAgentToken(ctx context.Context, req api.RevokeAgentTokenRequestObject) (api.RevokeAgentTokenResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.revokeToken(ctx, h, "agent", req.Login, req.TokenId); err != nil {
		return nil, err
	}
	return api.RevokeAgentToken204Response{}, nil
}

func (s *Server) SetAgentRepository(ctx context.Context, req api.SetAgentRepositoryRequestObject) (api.SetAgentRepositoryResponseObject, error) {
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	oid := h.oid
	w, err := managed(ctx, h, "agent", req.Login)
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
	h, err := orgHome(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	oid := h.oid
	w, err := managed(ctx, h, "agent", req.Login)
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
