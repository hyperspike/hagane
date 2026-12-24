package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Token policy (00145) is enforced in Postgres, beside the IP allowlist,
// each time a token touches an org. These show and replace an org's
// policy, or its enterprise's (org ""), and refuse at creation a token
// that could never meet the policy it's made under.

func layerFrom(days int32, restrict bool, scopes []string, workloads, approval bool) api.TokenPolicyLayer {
	if scopes == nil {
		scopes = []string{}
	}
	return api.TokenPolicyLayer{MaxLifetimeDays: int(days), RestrictScopes: restrict, AllowedScopes: scopes, BotsAndAgents: workloads,
		RequireApproval: approval}
}

func (s *Server) tokenPolicy(ctx context.Context, org string) (api.TokenPolicy, error) {
	row, err := q(ctx).TokenPolicy(ctx, org)
	if err != nil {
		return api.TokenPolicy{}, internalError(err)
	}
	if !row.Found {
		return api.TokenPolicy{}, notFound()
	}
	l := layerFrom(row.MaxLifetimeDays, row.RestrictScopes, row.AllowedScopes, row.Workloads, row.RequireApproval)
	out := api.TokenPolicy{MaxLifetimeDays: l.MaxLifetimeDays, RestrictScopes: l.RestrictScopes, AllowedScopes: l.AllowedScopes,
		BotsAndAgents: l.BotsAndAgents, RequireApproval: l.RequireApproval}
	if org != "" {
		out.Enterprise = layerFrom(row.EntMaxLifetimeDays, row.EntRestrictScopes, row.EntAllowedScopes, row.EntWorkloads, row.EntRequireApproval)
	}
	return out, nil
}

func (s *Server) setTokenPolicy(ctx context.Context, org string, body *api.SetTokenPolicy) (api.TokenPolicy, error) {
	if body.MaxLifetimeDays < 0 || body.MaxLifetimeDays > 366 {
		return api.TokenPolicy{}, invalid("max_lifetime_days", "0 (no limit) to 366 days")
	}
	arg := db.SetTokenPolicyParams{OrgLogin: org, Workloads: body.BotsAndAgents, RequireApproval: body.RequireApproval}
	if body.MaxLifetimeDays > 0 {
		d := int32(body.MaxLifetimeDays)
		arg.MaxLifetimeDays = &d
	}
	if body.RestrictScopes {
		arg.AllowedScopes = []string{}
		for _, sc := range body.AllowedScopes {
			if _, ok := specmeta.Scopes[sc]; !ok {
				return api.TokenPolicy{}, invalid("allowed_scopes", "No scope is called "+sc+".")
			}
			if !slices.Contains(arg.AllowedScopes, sc) {
				arg.AllowedScopes = append(arg.AllowedScopes, sc)
			}
		}
		slices.Sort(arg.AllowedScopes)
	} else if len(body.AllowedScopes) > 0 {
		return api.TokenPolicy{}, invalid("allowed_scopes", "Set restrict_scopes to limit tokens to these.")
	}
	was, err := s.tokenPolicy(ctx, org)
	if err != nil {
		return api.TokenPolicy{}, err
	}
	switch res, err := q(ctx).SetTokenPolicy(ctx, arg); {
	case err != nil:
		return api.TokenPolicy{}, internalError(err)
	case res == "forbidden":
		return api.TokenPolicy{}, notFound()
	case res != "":
		return api.TokenPolicy{}, internalError(errors.New(res))
	}
	out, err := s.tokenPolicy(ctx, org)
	if err != nil {
		return api.TokenPolicy{}, err
	}
	layer := func(p api.TokenPolicy) map[string]any {
		return map[string]any{"max_lifetime_days": p.MaxLifetimeDays, "restrict_scopes": p.RestrictScopes,
			"allowed_scopes": p.AllowedScopes, "bots_and_agents": p.BotsAndAgents, "require_approval": p.RequireApproval}
	}
	stateFrom(ctx).detail = map[string]any{"policy": layer(out), "was": layer(was)}
	return out, nil
}

func (s *Server) GetOrgTokenPolicy(ctx context.Context, req api.GetOrgTokenPolicyRequestObject) (api.GetOrgTokenPolicyResponseObject, error) {
	p, err := s.tokenPolicy(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	return api.GetOrgTokenPolicy200JSONResponse(p), nil
}

func (s *Server) SetOrgTokenPolicy(ctx context.Context, req api.SetOrgTokenPolicyRequestObject) (api.SetOrgTokenPolicyResponseObject, error) {
	p, err := s.setTokenPolicy(ctx, req.Org, req.Body)
	if err != nil {
		return nil, err
	}
	return api.SetOrgTokenPolicy200JSONResponse(p), nil
}

func (s *Server) GetEnterpriseTokenPolicy(ctx context.Context, _ api.GetEnterpriseTokenPolicyRequestObject) (api.GetEnterpriseTokenPolicyResponseObject, error) {
	p, err := s.tokenPolicy(ctx, "")
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseTokenPolicy200JSONResponse(p), nil
}

func (s *Server) SetEnterpriseTokenPolicy(ctx context.Context, req api.SetEnterpriseTokenPolicyRequestObject) (api.SetEnterpriseTokenPolicyResponseObject, error) {
	p, err := s.setTokenPolicy(ctx, "", req.Body)
	if err != nil {
		return nil, err
	}
	return api.SetEnterpriseTokenPolicy200JSONResponse(p), nil
}

// meetsTokenPolicy refuses a token that could never work where it's made:
// one living longer, or carrying more, than h's policies allow (its org's
// and enterprise's, or for a person's token, their enterprise's). kind is
// user, bot or agent; perms nil is full access.
func meetsTokenPolicy(ctx context.Context, h home, kind string, life time.Duration, perms []string) error {
	arg := db.TokenPolicyForParams{EnterpriseID: h.eid}
	if h.oid != uuid.Nil {
		arg.OrgID = &h.oid
	}
	rows, err := q(ctx).TokenPolicyFor(ctx, arg)
	if err != nil {
		return internalError(err)
	}
	for _, r := range rows {
		if kind != "user" && !r.Workloads {
			continue
		}
		whose := "The enterprise's"
		if r.Layer != "enterprise" {
			whose = r.Layer + "'s"
		}
		if r.MaxLifetimeDays > 0 && life > time.Duration(r.MaxLifetimeDays)*24*time.Hour {
			return tokenPolicyField("expires_in", whose+" token policy allows tokens of at most "+
				strconv.Itoa(int(r.MaxLifetimeDays))+" days.")
		}
		if !r.RestrictScopes {
			continue
		}
		allowed := map[string]bool{}
		for _, sc := range r.AllowedScopes {
			for _, p := range specmeta.Scopes[sc] {
				allowed[p] = true
			}
		}
		if perms == nil {
			return tokenPolicyField("scopes", whose+" token policy allows only tokens with scopes, of "+
				listOr(r.AllowedScopes)+": name them.")
		}
		for _, p := range perms {
			if !allowed[p] {
				return tokenPolicyField("scopes", whose+" token policy allows only the scopes "+listOr(r.AllowedScopes)+
					", and "+p+" isn't in them.")
			}
		}
	}
	return nil
}

func tokenPolicyField(field, detail string) *Problem {
	p := tokenField(field, detail)
	p.Code = "token_policy"
	return p
}

func listOr(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}

// tokenPolicyRefused is the 403 for a token a policy refuses, why being
// lifetime or scopes.
func tokenPolicyRefused(why string) *Problem {
	detail := "This organization's token policy refuses your token"
	switch why {
	case "lifetime":
		detail += ": it was made to live longer than the policy allows (or never to expire). Make a shorter-lived one."
	case "scopes":
		detail += ": it carries scopes the policy doesn't allow (or full access). Make one with only the allowed scopes."
	case "approval":
		detail += " until one of its owners approves it."
	default:
		detail += "."
	}
	p := problem(http.StatusForbidden, "token_policy", detail+" Its owners can tell you what it allows.")
	return p
}

// unmet is the 403 for a caller who holds the access but hasn't met the
// org's conditions (sso, from hagane_sso_unmet). A token that only lacks
// an owner's approval asks for it here (org oid, or repo rid's), so the
// owners see the request; it's written apart from this request, which
// is refused and rolled back.
func (s *Server) unmet(ctx context.Context, sso string, oid, rid *uuid.UUID) error {
	if sso != "!token:approval" {
		return ssoRequired(sso)
	}
	p := tokenPolicyRefused("approval")
	cred := credentialFrom(ctx)
	if cred == nil {
		return p
	}
	cid, err := uuid.Parse(cred.ID)
	if err != nil {
		return p
	}
	rows, err := s.store.Queries().RequestTokenApproval(context.WithoutCancel(ctx), db.RequestTokenApprovalParams{
		Credential: cid, OrgID: oid, RepoID: rid, At: s.now()})
	if err != nil || len(rows) == 0 {
		return p
	}
	switch rows[0].State {
	case "pending":
		p.Detail = "This organization's token policy lets your token in only once one of its owners approves it. " +
			"It's asked for (request " + rows[0].ID.String() + "), and waiting."
	case "denied":
		p.Detail = "This organization's owners denied your token here (request " + rows[0].ID.String() + "). Ask one of them."
	case "revoked":
		p.Detail = "This organization's owners revoked your token's approval here (request " + rows[0].ID.String() + "). Ask one of them."
	}
	return p
}
