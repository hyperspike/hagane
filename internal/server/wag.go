package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/ratelimit"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/taint"
	"github.com/hyperspike/hagane/internal/wag"
)

// Workload authorization grants (docs/design/wag.md; 00187, 00188). An
// enterprise trusts agent platforms' issuers; its orgs bind agents and
// bots to the platforms' agents; a bound outside agent trades a grant at
// POST /oauth/token for a 15-minute wag token of the principal's.

// WagTokenLife is how long a wag token lives.
const WagTokenLife = 15 * time.Minute

// --- issuers ---

func agentIssuerAPI(r db.ListAgentIssuersRow) api.AgentIssuer {
	out := api.AgentIssuer{Id: r.ID, Issuer: r.Issuer, Platform: api.AgentIssuerPlatform(r.Platform), Tenant: r.Tenant,
		Pasted: r.Pasted, RefreshError: r.RefreshError, CreatedAt: r.CreatedAt, Keys: []api.TrustDomainKey{}}
	if r.RefreshedAt != nil {
		out.RefreshedAt = *r.RefreshedAt
	}
	var set jose.JSONWebKeySet
	_ = json.Unmarshal(r.Jwks, &set)
	for _, k := range set.Keys {
		out.Keys = append(out.Keys, api.TrustDomainKey{Kid: k.KeyID, Kty: ktyOf(k), Alg: k.Algorithm})
	}
	return out
}

func agentIssuer(ctx context.Context, eid, id uuid.UUID) (api.AgentIssuer, error) {
	rows, err := q(ctx).ListAgentIssuers(ctx, db.ListAgentIssuersParams{EnterpriseID: eid, ID: &id})
	if err != nil {
		return api.AgentIssuer{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.AgentIssuer{}, problem(http.StatusNotFound, "not_found", "The enterprise doesn't trust that issuer.")
	}
	return agentIssuerAPI(rows[0]), nil
}

func (s *Server) ListAgentIssuers(ctx context.Context, req api.ListAgentIssuersRequestObject) (api.ListAgentIssuersResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListAgentIssuers(ctx, db.ListAgentIssuersParams{EnterpriseID: eid})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.AgentIssuerPage{Items: []api.AgentIssuer{}}
	for _, r := range rows {
		page.Items = append(page.Items, agentIssuerAPI(r))
	}
	return api.ListAgentIssuers200JSONResponse(page), nil
}

func (s *Server) GetAgentIssuer(ctx context.Context, req api.GetAgentIssuerRequestObject) (api.GetAgentIssuerResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := agentIssuer(ctx, eid, req.IssuerId)
	if err != nil {
		return nil, err
	}
	return api.GetAgentIssuer200JSONResponse(out), nil
}

func issuerField(field, detail string) *Problem {
	return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: detail,
		Errors: []FieldError{{Field: field, Message: detail}}}
}

func (s *Server) CreateAgentIssuer(ctx context.Context, req api.CreateAgentIssuerRequestObject) (api.CreateAgentIssuerResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	body := req.Body
	tenant := body.Tenant
	if body.Platform == api.Anthropic {
		last, ok := strings.CutPrefix(body.Issuer, wag.AnthropicPrefix)
		if !ok || last == "" || strings.Contains(last, "/") {
			return nil, issuerField("issuer", "An Anthropic issuer is "+wag.AnthropicPrefix+"<id>.")
		}
		if tenant != "" && tenant != last {
			return nil, issuerField("tenant", "An Anthropic issuer's tenant is the last segment of its URL.")
		}
		tenant = last
	}
	var keys jose.JSONWebKeySet
	pasted := body.Jwks.Keys != nil
	if pasted {
		raw, _ := json.Marshal(body.Jwks)
		if keys, err = wag.ParseKeys(raw); err != nil {
			return nil, issuerField("jwks", err.Error())
		}
	} else {
		if s.wag == nil {
			return nil, problem(http.StatusServiceUnavailable, "not_configured", "Hagane doesn't accept workload authorization grants here.")
		}
		fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if keys, err = wag.Fetch(fctx, s.wag.HTTP(), body.Issuer); err != nil {
			return nil, issuerField("issuer", err.Error())
		}
	}
	jwks, _ := json.Marshal(keys)
	arg := db.CreateAgentIssuerParams{EnterpriseID: eid, Issuer: body.Issuer, Platform: string(body.Platform), Tenant: tenant,
		Jwks: jwks, Pasted: pasted, At: s.now()}
	if !pasted {
		arg.RefreshedAt = &arg.At
	}
	id, err := q(ctx).CreateAgentIssuer(ctx, arg)
	if store.IsUniqueViolation(err, "agent_issuers_issuer") {
		return nil, problem(http.StatusConflict, "already_trusted", "The enterprise already trusts that issuer.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	kids := []string{}
	for _, k := range keys.Keys {
		kids = append(kids, k.KeyID)
	}
	st := stateFrom(ctx)
	st.resource = "agent_issuer:" + id.String()
	st.detail = map[string]any{"issuer": body.Issuer, "platform": body.Platform, "tenant": tenant, "pasted": pasted, "keys": kids}
	out, err := agentIssuer(ctx, eid, id)
	if err != nil {
		return nil, err
	}
	return api.CreateAgentIssuer201JSONResponse(out), nil
}

func (s *Server) DeleteAgentIssuer(ctx context.Context, req api.DeleteAgentIssuerRequestObject) (api.DeleteAgentIssuerResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	iss, err := q(ctx).DeleteAgentIssuer(ctx, db.DeleteAgentIssuerParams{EnterpriseID: eid, ID: req.IssuerId})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise doesn't trust that issuer.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "agent_issuer:" + req.IssuerId.String()
	st.detail = map[string]any{"issuer": iss}
	return api.DeleteAgentIssuer204Response{}, nil
}

// --- bindings ---

// wagBindings are ps' bindings the caller may see, by principal.
func (s *Server) wagBindings(ctx context.Context, h home, ps []uuid.UUID) (map[uuid.UUID]api.WagBinding, error) {
	rows, err := q(ctx).WagBindings(ctx, ps)
	if err != nil {
		return nil, internalError(err)
	}
	out := map[uuid.UUID]api.WagBinding{}
	if len(rows) == 0 {
		return out, nil
	}
	taints, err := q(ctx).WagTaint(ctx, db.WagTaintParams{Principals: ps, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	tainted := map[uuid.UUID]*api.WagTaint{}
	for _, t := range taints {
		tainted[t.PrincipalID] = &api.WagTaint{Untrusted: t.Untrusted, Owners: int(t.Owners), Until: t.UpdatedAt.Add(taint.TTL)}
	}
	for _, r := range rows {
		b := api.WagBinding{Issuer: r.Issuer, AgentId: r.AgentID, Scopes: r.Scopes, Sub: r.Sub, Nickname: r.Nickname,
			Taint: tainted[r.PrincipalID]}
		if r.RepoIds != nil {
			if b.Repositories, err = repoNames(ctx, h, r.RepoIds); err != nil {
				return nil, err
			}
		}
		out[r.PrincipalID] = b
	}
	return out, nil
}

func (s *Server) setWag(ctx context.Context, org, kind, login string, body api.SetWagBinding) (api.WagBinding, error) {
	h, err := orgHome(ctx, org)
	if err != nil {
		return api.WagBinding{}, err
	}
	w, err := managed(ctx, h, kind, login)
	if err != nil {
		return api.WagBinding{}, err
	}
	var scopes []string
	if len(body.Scopes) > 0 {
		for _, sc := range body.Scopes {
			if _, ok := specmeta.Scopes[sc]; !ok {
				return api.WagBinding{}, issuerField("scopes", "No scope is called "+sc+".")
			}
		}
		scopes = slices.Compact(slices.Sorted(slices.Values(body.Scopes)))
	}
	var repos []uuid.UUID
	for _, name := range body.Repositories {
		id, err := tokenRepo(ctx, h, name)
		if err != nil {
			return api.WagBinding{}, err
		}
		repos = append(repos, id)
	}
	pr, err := q(ctx).SetWagBinding(ctx, db.SetWagBindingParams{PrincipalID: w.ID, Issuer: body.Issuer, AgentID: body.AgentId,
		Scopes: scopes, RepoIds: repos, At: s.now()})
	if err != nil {
		return api.WagBinding{}, internalError(err)
	}
	switch pr {
	case "":
	case "forbidden":
		return api.WagBinding{}, cannotManage(h, kind)
	case "issuer":
		return api.WagBinding{}, issuerField("issuer", "The enterprise doesn't trust that issuer.")
	case "repo":
		return api.WagBinding{}, issuerField("repositories", "Name repositories of the org.")
	case "taken":
		return api.WagBinding{}, problem(http.StatusConflict, "already_bound", "That outside agent is bound to another principal.")
	default:
		return api.WagBinding{}, problem(http.StatusBadRequest, pr, "It can't be bound.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login, "kind": kind, "issuer": body.Issuer, "agent_id": body.AgentId,
		"scopes": scopes, "repositories": body.Repositories}
	bs, err := s.wagBindings(ctx, h, []uuid.UUID{w.ID})
	if err != nil {
		return api.WagBinding{}, err
	}
	return bs[w.ID], nil
}

func (s *Server) unsetWag(ctx context.Context, org, kind, login string) error {
	h, err := orgHome(ctx, org)
	if err != nil {
		return err
	}
	w, err := managed(ctx, h, kind, login)
	if err != nil {
		return err
	}
	bs, err := s.wagBindings(ctx, h, []uuid.UUID{w.ID})
	if err != nil {
		return err
	}
	pr, err := q(ctx).UnsetWagBinding(ctx, db.UnsetWagBindingParams{PrincipalID: w.ID, At: s.now()})
	if err != nil {
		return internalError(err)
	}
	if pr != "" {
		return cannotManage(h, kind)
	}
	b, ok := bs[w.ID]
	if !ok {
		return problem(http.StatusNotFound, "not_found", "It isn't bound to an outside agent.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login, "kind": kind, "issuer": b.Issuer, "agent_id": b.AgentId}
	return nil
}

func (s *Server) SetAgentWag(ctx context.Context, req api.SetAgentWagRequestObject) (api.SetAgentWagResponseObject, error) {
	b, err := s.setWag(ctx, req.Org, "agent", req.Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.SetAgentWag200JSONResponse(b), nil
}

func (s *Server) DeleteAgentWag(ctx context.Context, req api.DeleteAgentWagRequestObject) (api.DeleteAgentWagResponseObject, error) {
	if err := s.unsetWag(ctx, req.Org, "agent", req.Login); err != nil {
		return nil, err
	}
	return api.DeleteAgentWag204Response{}, nil
}

func (s *Server) SetBotWag(ctx context.Context, req api.SetBotWagRequestObject) (api.SetBotWagResponseObject, error) {
	b, err := s.setWag(ctx, req.Org, "bot", req.Login, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.SetBotWag200JSONResponse(b), nil
}

func (s *Server) DeleteBotWag(ctx context.Context, req api.DeleteBotWagRequestObject) (api.DeleteBotWagResponseObject, error) {
	if err := s.unsetWag(ctx, req.Org, "bot", req.Login); err != nil {
		return nil, err
	}
	return api.DeleteBotWag204Response{}, nil
}

// clearWagTaint forgets bound outside agent login's run state (§4).
func (s *Server) clearWagTaint(ctx context.Context, org, kind, login string) error {
	h, err := orgHome(ctx, org)
	if err != nil {
		return err
	}
	w, err := managed(ctx, h, kind, login)
	if err != nil {
		return err
	}
	pr, err := q(ctx).WagClearTaint(ctx, w.ID)
	if err != nil {
		return internalError(err)
	}
	switch pr {
	case "", "clean":
	case "unbound":
		return problem(http.StatusNotFound, "not_found", "It isn't bound to an outside agent.")
	default:
		return cannotManage(h, kind)
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + w.ID.String()
	st.detail = map[string]any{"login": w.Login, "kind": kind, "was_tainted": pr == ""}
	return nil
}

// ClearAgentWagTaint is DELETE /orgs/{org}/agents/{login}/wag/taint.
func (s *Server) ClearAgentWagTaint(ctx context.Context, req api.ClearAgentWagTaintRequestObject) (api.ClearAgentWagTaintResponseObject, error) {
	if err := s.clearWagTaint(ctx, req.Org, "agent", req.Login); err != nil {
		return nil, err
	}
	return api.ClearAgentWagTaint204Response{}, nil
}

// ClearBotWagTaint is DELETE /orgs/{org}/bots/{login}/wag/taint.
func (s *Server) ClearBotWagTaint(ctx context.Context, req api.ClearBotWagTaintRequestObject) (api.ClearBotWagTaintResponseObject, error) {
	if err := s.clearWagTaint(ctx, req.Org, "bot", req.Login); err != nil {
		return nil, err
	}
	return api.ClearBotWagTaint204Response{}, nil
}

// --- the token endpoint ---

// OAuthTokenPath is the token endpoint's path.
const OAuthTokenPath = "/oauth/token" // #nosec G101 -- a URL path, not a credential

const jwtBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer" // #nosec G101 -- RFC 7523's grant type name, not a credential

// oauthError is an RFC 6749 §5.2 error.
func oauthError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": desc})
}

// WagResources are the resources a grant may ask a token for: the MCP
// gateway and the API.
func (s *Server) WagResources() []string {
	return []string{s.baseURL + "/mcp", s.baseURL + "/api/v1"}
}

// OAuthToken is POST /oauth/token: a workload authorization grant
// (RFC 7523 jwt-bearer, no client authentication) for a wag token, or
// hags' device code and refresh token (devices.go). No CORS, no cookies.
func (s *Server) OAuthToken() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.oauthForm(w, r) {
			return
		}
		form := r.PostForm
		switch form.Get("grant_type") {
		case deviceCodeGrant:
			if s.takeGrantBudget(w, r, "") {
				s.deviceToken(w, r)
			}
			return
		case "refresh_token":
			if !s.takeGrantBudget(w, r, "") {
				return
			}
			// hags' own, or an OAuth app's (oauth.go).
			if _, _, basic := r.BasicAuth(); !basic && form.Get("client_id") == deviceClient {
				s.refreshToken(w, r)
			} else {
				s.oauthAppToken(w, r, "refresh_token")
			}
			return
		case authCodeGrant:
			if s.takeGrantBudget(w, r, "") {
				s.oauthAppToken(w, r, authCodeGrant)
			}
			return
		case jwtBearer:
		default:
			oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "The grants served are "+jwtBearer+" (a workload authorization grant), "+
				deviceCodeGrant+" and refresh_token (hags signing in), and authorization_code and refresh_token (OAuth apps).")
			return
		}
		if s.wag == nil {
			oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "Hagane doesn't accept workload authorization grants here.")
			return
		}
		assertion := form.Get("assertion")
		if assertion == "" {
			oauthError(w, http.StatusBadRequest, "invalid_request", "assertion is required.")
			return
		}
		if form.Get("client_id") != "" || form.Get("client_secret") != "" || r.Header.Get("Authorization") != "" {
			oauthError(w, http.StatusBadRequest, "invalid_request", "A grant needs no client authentication.")
			return
		}
		if !s.takeGrantBudget(w, r, wag.UnverifiedIssuer(assertion)) {
			return
		}
		tok, scope, rec, oerr := s.grant(r, assertion, form.Get("resource"), form.Get("scope"))
		s.grantSignal(r, rec, scope, oerr)
		if oerr != nil {
			slog.Debug("wag: refused a grant", "check", oerr.Check, "detail", oerr.Detail)
			oauthError(w, http.StatusBadRequest, oerr.Code, oerr.Detail)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		out := map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": int(WagTokenLife / time.Second)}
		if scope != "" {
			out["scope"] = scope
		}
		_ = json.NewEncoder(w).Encode(out)
	})
}

// takeGrantBudget spends the anonymous class's budget, by address and
// then by the issuer the grant claims; false when it's spent, with the
// 429 written.
func (s *Server) takeGrantBudget(w http.ResponseWriter, r *http.Request, iss string) bool {
	if s.limiter == nil {
		return true
	}
	ids := []string{"ip:" + clientIP(r)}
	if iss != "" {
		ids = append(ids, "wag:"+iss)
	}
	for _, id := range ids {
		if res := s.limiter.Take(r.Context(), ratelimit.Anonymous, id, 1); !res.Allowed {
			w.Header().Set("Retry-After", retryAfter(res.RetryAfter))
			oauthError(w, http.StatusTooManyRequests, "slow_down", "Too many token requests; try again later.")
			return false
		}
	}
	return true
}

func retryAfter(d time.Duration) string {
	return strings.TrimSuffix((max(d, time.Second) + time.Second - 1).Truncate(time.Second).String(), "s")
}

// grant checks a grant (wag.Verify's checks, then resource, binding,
// scope and jti) and mints its token; it returns the token and the
// scopes it carries.
// grantRecord is what a token request was, for its auth.grant signal.
type grantRecord struct {
	g          wag.Grant
	principal  *uuid.UUID
	kind       string
	org        *uuid.UUID
	credential *uuid.UUID
}

func (s *Server) grant(r *http.Request, assertion, resource, scope string) (string, string, grantRecord, *wag.Error) {
	g, err := s.wag.Verify(r.Context(), assertion)
	rec := grantRecord{g: g}
	var werr *wag.Error
	if errors.As(err, &werr) {
		return "", "", rec, werr
	}
	if err != nil {
		slog.Error("wag: verifying a grant", "err", err)
		return "", "", rec, &wag.Error{Code: "server_error", Check: "store", Detail: "Try again."}
	}
	// 6. The resource.
	if !slices.Contains(s.WagResources(), strings.TrimRight(resource, "/")) {
		return "", "", rec, &wag.Error{Code: "invalid_target", Check: "resource", Detail: "resource must be " + strings.Join(s.WagResources(), " or ")}
	}
	if scope == "" {
		scope = g.Scope
	}
	var token, granted string
	var out *wag.Error
	err = s.callerTx(r, nil, nil, func(ctx context.Context, qs *db.Queries) error {
		// 8. The binding, and who it's for.
		b, err := qs.WagBindingFor(ctx, db.WagBindingForParams{IssuerID: g.Issuer.ID, AgentID: g.AgentID})
		if err != nil {
			return err
		}
		if b.Problem != "unbound" {
			p, o := b.PrincipalID, b.OrgID
			rec.principal, rec.kind, rec.org = &p, b.Kind, &o
		}
		switch b.Problem {
		case "":
		case "unbound":
			// A bound workspace's new agent waits for an owner (slice 4).
			pd, err := qs.WagPend(ctx, db.WagPendParams{IssuerID: g.Issuer.ID, AgentID: g.AgentID, Workspace: g.Workspace,
				Sub: g.Subject, Nickname: g.Nickname, At: s.now()})
			if err != nil {
				return err
			}
			switch pd.State {
			case "pending":
				o := pd.OrgID
				rec.org = &o
				out = &wag.Error{Code: "invalid_grant", Check: "pending", Detail: "The org's owners haven't approved that agent yet."}
			case "rejected":
				o := pd.OrgID
				rec.org = &o
				out = &wag.Error{Code: "invalid_grant", Check: "rejected", Detail: "The org's owners rejected that agent."}
			default:
				out = &wag.Error{Code: "invalid_grant", Check: "unbound", Detail: "That agent isn't bound to a principal of Hagane's."}
			}
			return nil
		default:
			out = &wag.Error{Code: "invalid_grant", Check: "binding", Detail: "The principal it's bound to can't act now."}
			return nil
		}
		// 9. The scope: within the binding's, and the token policy's.
		scopes := strings.Fields(scope)
		if len(scopes) == 0 {
			scopes = b.Scopes
		}
		var perms []string
		if scopes != nil {
			perms = []string{}
			for _, sc := range scopes {
				ps, ok := specmeta.Scopes[sc]
				if !ok || b.Scopes != nil && !slices.Contains(b.Scopes, sc) {
					out = &wag.Error{Code: "invalid_scope", Check: "scope", Detail: "The agent may not have scope " + sc + "."}
					return nil
				}
				for _, p := range ps {
					if !slices.Contains(perms, p) {
						perms = append(perms, p)
					}
				}
			}
			slices.Sort(perms)
			granted = strings.Join(scopes, " ")
		}
		h := home{org: "", oid: b.OrgID, eid: b.EnterpriseID}
		if err := meetsTokenPolicy(ctx, h, b.Kind, WagTokenLife, perms); err != nil {
			var p *Problem
			if errors.As(err, &p) {
				out = &wag.Error{Code: "invalid_scope", Check: "policy", Detail: p.Detail}
				return nil
			}
			return err
		}
		// 10. The jti, recorded as the token is minted.
		secret, err := newTokenSecret("wag")
		if err != nil {
			return err
		}
		now := s.now()
		m, err := qs.MintWag(ctx, db.MintWagParams{PrincipalID: b.PrincipalID, IssuerID: g.Issuer.ID, AgentID: g.AgentID,
			Jti: g.JTI, JtiExpires: g.Expires.Add(wag.Skew), Sub: g.Subject, Nickname: g.Nickname, SecretHash: hashSecret(secret),
			Permissions: perms, RepoIds: b.RepoIds, ExpiresAt: now.Add(WagTokenLife), At: now})
		if err != nil {
			return err
		}
		switch m.Problem {
		case "":
			token = secret
			c := m.Credential
			rec.credential = &c
		case "replay":
			out = &wag.Error{Code: "invalid_grant", Check: "replay", Detail: "That grant was used already."}
		default:
			out = &wag.Error{Code: "invalid_grant", Check: "binding", Detail: "That agent isn't bound to a principal of Hagane's."}
		}
		return nil
	})
	if err != nil {
		slog.Error("wag: minting a token", "err", err)
		return "", "", rec, &wag.Error{Code: "server_error", Check: "store", Detail: "Try again."}
	}
	if out != nil {
		return "", "", rec, out
	}
	return token, granted, rec, nil
}

// grantSignal records a token request as auth.grant (wag.md §4), when
// its issuer is one an enterprise trusts: the enterprise it's for. Its
// detail says which check refused it, if one did (reason): issuer,
// aud_tenant, signature, typ, aud, time, unbound, pending, rejected,
// binding, jti, replay,
// resource, scope, policy or store. verified says the agent_id and
// workspace are the issuer's, not only claimed.
func (s *Server) grantSignal(r *http.Request, rec grantRecord, scope string, oerr *wag.Error) {
	g := rec.g
	if g.Issuer.EnterpriseID == uuid.Nil {
		return
	}
	sig := signals.Signal{At: s.now(), EnterpriseID: g.Issuer.EnterpriseID, OrgID: rec.org, Class: signals.AuthGrant,
		PrincipalID: rec.principal, PrincipalKind: rec.kind, CredentialID: rec.credential, SourceIP: sourceIP(r),
		UserAgent: r.UserAgent(), Outcome: signals.Allowed,
		Detail: map[string]any{"issuer": g.Issuer.URL, "platform": g.Issuer.Platform, "agent_id": g.AgentID,
			"workspace": g.Workspace, "verified": oerr == nil || oerr.Check != "signature"}}
	if g.AgentID != "" {
		sig.Run = "wag:" + g.AgentID
	}
	if scope != "" {
		sig.Detail["scope"] = scope
	}
	if oerr != nil {
		sig.Outcome = signals.Refused
		if oerr.Code == "server_error" {
			sig.Outcome = signals.Error
		}
		sig.Detail["reason"], sig.Detail["code"] = oerr.Check, oerr.Code
	}
	s.recordSignal(r.Context(), sig)
}

// --- metadata ---

// OAuthMetadata is /.well-known/oauth-authorization-server (RFC 8414).
func (s *Server) OAuthMetadata() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		writeMetadata(w, map[string]any{
			"issuer":                                 s.baseURL,
			"token_endpoint":                         s.baseURL + OAuthTokenPath,
			"authorization_endpoint":                 s.baseURL + OAuthAuthorizePath,
			"response_types_supported":               []string{"code"},
			"code_challenge_methods_supported":       []string{"S256"},
			"grant_types_supported":                  []string{jwtBearer, deviceCodeGrant, authCodeGrant, "refresh_token"},
			"device_authorization_endpoint":          s.baseURL + DeviceCodePath,
			"token_endpoint_auth_methods_supported":  []string{"none", "client_secret_basic", "client_secret_post"},
			"authorization_grant_profiles_supported": []string{"urn:ietf:params:oauth:grant-profile:wag"},
			"scopes_supported":                       scopeNames(),
		})
	})
}

func scopeNames() []string {
	out := make([]string, 0, len(specmeta.Scopes))
	for k := range specmeta.Scopes {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func writeMetadata(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "max-age=300")
	_ = json.NewEncoder(w).Encode(v)
}

// MCPResourceMetadataPath is the MCP gateway's protected resource metadata
// (RFC 9728), at the well-known path for the resource /mcp.
const MCPResourceMetadataPath = "/.well-known/oauth-protected-resource/mcp"

// MCPResourceMetadata is the gateway's RFC 9728 metadata.
func (s *Server) MCPResourceMetadata() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		writeMetadata(w, map[string]any{
			"resource":                 s.baseURL + "/mcp",
			"authorization_servers":    []string{s.baseURL},
			"bearer_methods_supported": []string{"header"},
			"scopes_supported":         scopeNames(),
		})
	})
}

// MCPAuth guards the MCP gateway: a request without a bearer token Hagane
// accepts is a 401 that points at the metadata, so a platform signs a new
// grant. Once a request is in, a tool's failure is a tool error (the
// gateway's), never a 401 or 403, so no call runs twice.
func (s *Server) MCPAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if ok && tok != "" {
			p, c, err := s.lookup(r.Context(), tok)
			if err != nil {
				http.Error(w, "Try again.", http.StatusInternalServerError)
				return
			}
			if p != nil && bearerKind(c.Kind) && p.Frozen == "" {
				next.ServeHTTP(w, r)
				return
			}
		}
		challenge := `Bearer resource_metadata="` + s.baseURL + MCPResourceMetadataPath + `"`
		if ok {
			challenge += `, error="invalid_token"`
		}
		w.Header().Set("WWW-Authenticate", challenge)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_token", "error_description": "A bearer token is required."})
	})
}
