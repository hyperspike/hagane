package server

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Legal holds and retention (00023). Holds are confidential: only those
// with enterprise.holds.read see them, and nothing a held repo's admins
// see changes, except that it isn't purged.

func legalHoldAPI(r db.ListLegalHoldsRow) api.LegalHold {
	out := api.LegalHold{Id: r.ID, Scope: api.LegalHoldScope(r.Scope), Org: r.OrgLogin, Repo: r.RepoName, User: r.UserLogin, Reason: r.Reason,
		CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, ReleasedBy: r.ReleasedBy}
	if r.ReleasedAt != nil {
		out.ReleasedAt = *r.ReleasedAt
	}
	return out
}

func legalHold(ctx context.Context, eid, id uuid.UUID) (api.LegalHold, error) {
	rows, err := q(ctx).ListLegalHolds(ctx, db.ListLegalHoldsParams{EnterpriseID: eid, ID: &id, State: "all"})
	if err != nil {
		return api.LegalHold{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.LegalHold{}, problem(http.StatusNotFound, "not_found", "No such legal hold.")
	}
	return legalHoldAPI(rows[0]), nil
}

func (s *Server) ListLegalHolds(ctx context.Context, req api.ListLegalHoldsRequestObject) (api.ListLegalHoldsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	state := string(req.Params.State)
	if state == "" {
		state = "all"
	}
	rows, err := q(ctx).ListLegalHolds(ctx, db.ListLegalHoldsParams{EnterpriseID: eid, State: state})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.LegalHoldPage{Items: []api.LegalHold{}}
	for _, r := range rows {
		page.Items = append(page.Items, legalHoldAPI(r))
	}
	return api.ListLegalHolds200JSONResponse(page), nil
}

func (s *Server) GetLegalHold(ctx context.Context, req api.GetLegalHoldRequestObject) (api.GetLegalHoldResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := legalHold(ctx, eid, req.HoldId)
	if err != nil {
		return nil, err
	}
	return api.GetLegalHold200JSONResponse(out), nil
}

func holdFieldProblem(field, msg string) *Problem {
	return &Problem{Status: 400, Code: "invalid_request", Title: "Bad Request", Detail: msg,
		Errors: []FieldError{{Field: field, Message: msg}}}
}

func (s *Server) CreateLegalHold(ctx context.Context, req api.CreateLegalHoldRequestObject) (api.CreateLegalHoldResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	switch b.Scope {
	case api.LegalHoldScopeEnterprise:
		if b.Org != "" || b.Repo != "" || b.User != "" {
			return nil, holdFieldProblem("org", "An enterprise hold names no org, repo or user.")
		}
	case api.LegalHoldScopeOrg:
		if b.Org == "" || b.Repo != "" || b.User != "" {
			return nil, holdFieldProblem("org", "An org hold names its org, and no repo or user.")
		}
	case api.LegalHoldScopeRepo:
		if b.Org == "" || b.Repo == "" || b.User != "" {
			return nil, holdFieldProblem("repo", "A repo hold names its org and repo, and no user.")
		}
	case api.LegalHoldScopeUser:
		if b.User == "" || b.Org != "" || b.Repo != "" {
			return nil, holdFieldProblem("user", "A user hold names its user, and no org or repo.")
		}
	}
	r, err := q(ctx).PlaceLegalHold(ctx, db.PlaceLegalHoldParams{EnterpriseID: eid, Scope: string(b.Scope), Org: b.Org,
		Repo: b.Repo, UserLogin: b.User, Reason: b.Reason, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch r.Problem {
	case "":
	case "org_not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no such org.")
	case "user_not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no such user.")
	case "repo_not_found":
		return nil, problem(http.StatusNotFound, "not_found", "The org has never had a repository by that name.")
	default:
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners place legal holds.")
	}
	st := stateFrom(ctx)
	st.resource = "legal_hold:" + r.HoldID.String()
	st.detail = map[string]any{"scope": b.Scope, "org": b.Org, "repo": b.Repo, "user": b.User}
	out, err := legalHold(ctx, eid, r.HoldID)
	if err != nil {
		return nil, err
	}
	return api.CreateLegalHold201JSONResponse(out), nil
}

func (s *Server) ReleaseLegalHold(ctx context.Context, req api.ReleaseLegalHoldRequestObject) (api.ReleaseLegalHoldResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	cur, err := legalHold(ctx, eid, req.HoldId)
	if err != nil {
		return nil, err
	}
	ok, err := q(ctx).ReleaseLegalHold(ctx, db.ReleaseLegalHoldParams{EnterpriseID: eid, ID: req.HoldId, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		if !cur.ReleasedAt.IsZero() {
			return nil, problem(http.StatusConflict, "released", "The legal hold is already released.")
		}
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners release legal holds.")
	}
	st := stateFrom(ctx)
	st.resource = "legal_hold:" + req.HoldId.String()
	st.detail = map[string]any{"scope": cur.Scope, "org": cur.Org, "repo": cur.Repo, "user": cur.User}
	out, err := legalHold(ctx, eid, req.HoldId)
	if err != nil {
		return nil, err
	}
	return api.ReleaseLegalHold200JSONResponse(out), nil
}

func (s *Server) GetRetention(ctx context.Context, req api.GetRetentionRequestObject) (api.GetRetentionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	days, err := q(ctx).GetDeletedRetention(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetRetention200JSONResponse(api.Retention{DeletedRetentionDays: int(days)}), nil
}

func (s *Server) UpdateRetention(ctx context.Context, req api.UpdateRetentionRequestObject) (api.UpdateRetentionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	days := req.Body.DeletedRetentionDays
	ok, err := q(ctx).SetDeletedRetention(ctx, db.SetDeletedRetentionParams{EnterpriseID: eid, Days: int32(days)}) // #nosec G115 -- the spec bounds deleted_retention_days to 7-3650
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners set its retention.")
	}
	st := stateFrom(ctx)
	st.resource = "enterprise:" + eid.String()
	st.detail = map[string]any{"deleted_retention_days": days}
	return api.UpdateRetention200JSONResponse(api.Retention{DeletedRetentionDays: days}), nil
}
