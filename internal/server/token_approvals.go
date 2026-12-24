package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Token approvals (00146): an org whose policy requires it lets a person's
// token in only once an owner has approved it. These list an org's
// requests and decide them; unmet makes a request when a token is refused.

func toTokenApproval(r db.TokenApprovalsRow) api.TokenApproval {
	t := api.TokenApproval{Id: r.ID, TokenId: r.TokenID, TokenName: r.TokenName, Owner: r.OwnerLogin, Permissions: r.Permissions,
		State: api.TokenApprovalState(r.State), Reason: r.Reason, RequestedAt: r.RequestedAt, DecidedBy: r.DecidedBy}
	if r.ExpiresAt.Unix() != 0 {
		t.ExpiresAt = r.ExpiresAt
	}
	if r.DecidedAt.Unix() != 0 {
		t.DecidedAt = r.DecidedAt
	}
	return t
}

func (s *Server) ListOrgTokenApprovals(ctx context.Context, req api.ListOrgTokenApprovalsRequestObject) (api.ListOrgTokenApprovalsResponseObject, error) {
	rows, err := q(ctx).TokenApprovals(ctx, db.TokenApprovalsParams{OrgLogin: req.Org, State: string(req.Params.State)})
	if err != nil {
		return nil, internalError(err)
	}
	out := api.TokenApprovalList{Items: []api.TokenApproval{}}
	for _, r := range rows {
		if !r.Found {
			return nil, notFound()
		}
		out.Items = append(out.Items, toTokenApproval(r))
	}
	return api.ListOrgTokenApprovals200JSONResponse(out), nil
}

// decideTokenApproval approves, denies or revokes request id in org.
func (s *Server) decideTokenApproval(ctx context.Context, org string, id uuid.UUID, decision string, body *api.ApprovalDecision) (api.TokenApproval, error) {
	var reason string
	if body != nil {
		reason = strings.TrimSpace(body.Reason)
	}
	d, err := q(ctx).DecideTokenApproval(ctx, db.DecideTokenApprovalParams{OrgLogin: org, ID: id, Decision: decision, Reason: reason, At: s.now()})
	if err != nil {
		return api.TokenApproval{}, internalError(err)
	}
	switch d.Result {
	case "":
	case "state":
		return api.TokenApproval{}, problem(http.StatusConflict, "conflict", "The request is in a state that decision doesn't apply to.")
	default:
		return api.TokenApproval{}, notFound()
	}
	rows, err := q(ctx).TokenApprovals(ctx, db.TokenApprovalsParams{OrgLogin: org})
	if err != nil {
		return api.TokenApproval{}, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "token_approval:" + id.String()
	st.detail = map[string]any{"token_id": d.TokenID.String(), "owner": d.OwnerLogin, "reason": reason}
	for _, r := range rows {
		if r.ID == id {
			return toTokenApproval(r), nil
		}
	}
	return api.TokenApproval{}, notFound()
}

func (s *Server) ApproveOrgTokenApproval(ctx context.Context, req api.ApproveOrgTokenApprovalRequestObject) (api.ApproveOrgTokenApprovalResponseObject, error) {
	t, err := s.decideTokenApproval(ctx, req.Org, req.ApprovalId, "approve", req.Body)
	if err != nil {
		return nil, err
	}
	return api.ApproveOrgTokenApproval200JSONResponse(t), nil
}

func (s *Server) DenyOrgTokenApproval(ctx context.Context, req api.DenyOrgTokenApprovalRequestObject) (api.DenyOrgTokenApprovalResponseObject, error) {
	t, err := s.decideTokenApproval(ctx, req.Org, req.ApprovalId, "deny", req.Body)
	if err != nil {
		return nil, err
	}
	return api.DenyOrgTokenApproval200JSONResponse(t), nil
}

func (s *Server) RevokeOrgTokenApproval(ctx context.Context, req api.RevokeOrgTokenApprovalRequestObject) (api.RevokeOrgTokenApprovalResponseObject, error) {
	t, err := s.decideTokenApproval(ctx, req.Org, req.ApprovalId, "revoke", req.Body)
	if err != nil {
		return nil, err
	}
	return api.RevokeOrgTokenApproval200JSONResponse(t), nil
}
