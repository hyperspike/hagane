package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"reflect"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// approvalTTL is how long a human has to decide, and then how long the agent
// has to use the approval.
const approvalTTL = time.Hour

type approvalRow struct {
	api.Approval
	ID, Digest, DecidedByID string
}

// approvalFrom builds an approval from either query's row (they have the
// same columns).
func approvalFrom(r db.GetApprovalRow) *approvalRow {
	a := &approvalRow{ID: r.ID.String(), Digest: r.RequestDigest}
	if r.DecidedBy != nil {
		a.DecidedByID = r.DecidedBy.String()
	}
	a.Approval = api.Approval{
		Id: r.ID, State: api.ApprovalState(r.State), Operation: r.Operation, Method: r.Method, Path: r.Path,
		RequestDigest: r.RequestDigest, Agent: r.AgentLogin, OnBehalfOf: r.OnBehalfLogin,
		RequestedAt: r.RequestedAt, ExpiresAt: r.ExpiresAt, DecidedBy: r.DecidedByLogin, Reason: r.Reason,
	}
	if r.DecidedAt != nil {
		a.DecidedAt = *r.DecidedAt
	}
	if len(r.Body) > 0 {
		_ = json.Unmarshal(r.Body, &a.Body)
	}
	return a
}

// approvalPending is returned by agentPolicy; responseError writes it as the
// operation's 202 ApprovalRequiredResponse, and txMiddleware commits it.
type approvalPending struct{ a api.Approval }

func (e *approvalPending) Error() string { return "approval required: " + e.a.Id.String() }

func writeApprovalPending(w http.ResponseWriter, e *approvalPending) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Location", "/approvals/"+e.a.Id.String())
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(e.a)
}

// requestDigest binds an approval to one exact request: the operation, its
// path and query, and its body. Headers (If-Match, Idempotency-Key,
// Approval-Id itself) are not part of it, so the agent can retry a stale
// If-Match without asking again.
func requestDigest(operation string, r *http.Request, req any) (string, map[string]any) {
	var body map[string]any
	if v := reflect.ValueOf(req); v.Kind() == reflect.Struct {
		if f := v.FieldByName("Body"); f.IsValid() && !f.IsNil() {
			raw, _ := json.Marshal(f.Interface())
			_ = json.Unmarshal(raw, &body)
		}
	}
	canon, _ := json.Marshal(body) // map keys marshal sorted
	h := sha256.New()
	for _, part := range []string{operation, r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(canon)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), body
}

// agentPolicy applies x-agent to agent principals. deny is final. approve
// either consumes a matching approved Approval (Approval-Id header) or
// creates a pending one for the human the agent acts for and answers 202.
// Every call it lets through is inside the trust boundary (boundary).
//
// It runs after authorize, so an agent can't use approvals to probe repos it
// can't see, and an approval never stands in for a permission.
func (s *Server) agentPolicy(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	meta := specmeta.ByHandler[operationID]
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		p := principalFrom(ctx)
		if p == nil || p.Kind != "agent" {
			return f(ctx, w, r, req)
		}
		if meta.Agent == "deny" {
			return nil, problem(http.StatusForbidden, "agent_denied", "Agents may not call "+meta.ID+".")
		}
		return s.boundary(ctx, r, req, meta, p, func(ctx context.Context) (any, error) {
			if meta.Agent != "approve" {
				return f(ctx, w, r, req)
			}
			digest, body := requestDigest(meta.ID, r, req)
			if id := r.Header.Get("Approval-Id"); id != "" {
				a, err := s.useApproval(ctx, id, p, digest)
				if err != nil {
					return nil, err
				}
				ctx = context.WithValue(ctx, approvalKey, a)
				return f(ctx, w, r, req)
			}
			a, err := s.requestApproval(ctx, meta, p, r, digest, body)
			if err != nil {
				return nil, err
			}
			return nil, &approvalPending{a}
		})
	}
}

func (s *Server) requestApproval(ctx context.Context, meta specmeta.Operation, p *Principal, r *http.Request, digest string, body map[string]any) (api.Approval, error) {
	now := s.now()
	path := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	id := uuid.New()
	if err := q(ctx).InsertApproval(ctx, db.InsertApprovalParams{
		ID: id, EnterpriseID: uuid.MustParse(p.Enterprise), AgentID: uuid.MustParse(p.ID), OnBehalfOf: uuid.MustParse(p.OnBehalfOf),
		Operation: meta.ID, Method: r.Method, Path: path, Body: raw, RequestDigest: digest,
		RequestedAt: now, ExpiresAt: now.Add(approvalTTL),
	}); err != nil {
		return api.Approval{}, internalError(err)
	}
	if err := s.record(ctx, AuditRecord{Event: "approval.requested", Operation: meta.ID, Resource: "approval:" + id.String()}, ""); err != nil {
		return api.Approval{}, internalError(err)
	}
	a, err := s.getApproval(ctx, id.String())
	if err != nil {
		return api.Approval{}, internalError(err)
	}
	return a.Approval, nil
}

func (s *Server) getApproval(ctx context.Context, id string) (*approvalRow, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		return nil, nil
	}
	row, err := q(ctx).GetApproval(ctx, db.GetApprovalParams{ID: uid, Now: s.now()})
	if store.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return approvalFrom(row), nil
}

// useApproval checks and spends an approval. Every way it can fail is a 403
// with its own code, so the agent knows whether to ask again.
func (s *Server) useApproval(ctx context.Context, id string, p *Principal, digest string) (*approvalRow, error) {
	a, err := s.getApproval(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	switch {
	case a == nil || a.Agent != p.Login:
		return nil, problem(http.StatusForbidden, "approval_invalid", "No such approval for this agent.")
	case a.Digest != digest:
		return nil, problem(http.StatusForbidden, "approval_mismatch", "The approval was for a different request.")
	case a.State == api.ApprovalStateExpired:
		return nil, problem(http.StatusForbidden, "approval_expired", "The approval has expired; request a new one.")
	case a.State != api.ApprovalStateApproved:
		return nil, problem(http.StatusForbidden, "approval_"+string(a.State), "The approval is "+string(a.State)+".")
	}
	// Spent in the request's transaction: if the operation fails, the
	// approval is still there to retry with.
	if _, err := q(ctx).UseApproval(ctx, db.UseApprovalParams{ID: a.Id, Now: s.now()}); store.NotFound(err) {
		return nil, problem(http.StatusForbidden, "approval_used", "The approval is used.")
	} else if err != nil {
		return nil, internalError(err)
	}
	a.State = api.ApprovalStateUsed
	return a, nil
}

// visibleApproval: the agent that asked and the human who decides can see
// it (RLS); anyone else gets 404.
func (s *Server) visibleApproval(ctx context.Context, id string) (*approvalRow, error) {
	a, err := s.getApproval(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	return a, nil
}

func (s *Server) ListMyApprovals(ctx context.Context, req api.ListMyApprovalsRequestObject) (api.ListMyApprovalsResponseObject, error) {
	p := principalFrom(ctx)
	arg := db.ListApprovalsParams{PrincipalID: uuid.MustParse(p.ID), State: string(req.Params.State), Now: s.now()}
	if req.Params.Cursor != "" {
		c, err := decodeCursor(req.Params.Cursor)
		if err != nil {
			return nil, err
		}
		var k struct {
			At time.Time `json:"at"`
			ID uuid.UUID `json:"id"`
		}
		if json.Unmarshal([]byte(c), &k) != nil {
			return nil, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		arg.BeforeAt, arg.BeforeID = &k.At, &k.ID
	}
	limit := limitOr(req.Params.Limit)
	arg.Lim = int32(limit + 1) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	rows, err := q(ctx).ListApprovals(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.ApprovalPage{Items: []api.Approval{}}
	for i, row := range rows {
		if i == limit {
			last := page.Items[limit-1]
			k, _ := json.Marshal(map[string]any{"at": last.RequestedAt, "id": last.Id})
			page.NextCursor = encodeCursor(string(k))
			break
		}
		page.Items = append(page.Items, approvalFrom(db.GetApprovalRow(row)).Approval)
	}
	return api.ListMyApprovals200JSONResponse(page), nil
}

func (s *Server) GetApproval(ctx context.Context, req api.GetApprovalRequestObject) (api.GetApprovalResponseObject, error) {
	a, err := s.visibleApproval(ctx, req.ApprovalId.String())
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, notFound()
	}
	return api.GetApproval200JSONResponse(a.Approval), nil
}

// decide is approve and reject. Only the human the agent acts for may
// decide (x-agent: deny keeps agents out entirely, including approving
// each other's requests).
func (s *Server) decide(ctx context.Context, id string, body *api.ApprovalDecision, to api.ApprovalState) (api.Approval, error) {
	p := principalFrom(ctx)
	a, err := s.visibleApproval(ctx, id)
	if err != nil {
		return api.Approval{}, err
	}
	if a == nil || a.OnBehalfOf != p.Login {
		return api.Approval{}, notFound()
	}
	if a.State != api.ApprovalStatePending {
		return api.Approval{}, problem(http.StatusConflict, "approval_decided", "The approval is already "+string(a.State)+".")
	}
	now := s.now()
	expires := a.ExpiresAt
	if to == api.ApprovalStateApproved {
		expires = now.Add(approvalTTL) // the agent's window to use it
	}
	reason := ""
	if body != nil {
		reason = body.Reason
	}
	_, err = q(ctx).DecideApproval(ctx, db.DecideApprovalParams{ID: a.Id, State: string(to), DecidedBy: uuid.MustParse(p.ID),
		Now: now, Reason: reason, ExpiresAt: expires})
	if store.NotFound(err) {
		return api.Approval{}, problem(http.StatusConflict, "approval_decided", "The approval was decided meanwhile.")
	}
	if err != nil {
		return api.Approval{}, internalError(err)
	}
	stateFrom(ctx).resource = "approval:" + a.ID
	out, err := s.getApproval(ctx, a.ID)
	if err != nil {
		return api.Approval{}, internalError(err)
	}
	return out.Approval, nil
}

func (s *Server) ApproveApproval(ctx context.Context, req api.ApproveApprovalRequestObject) (api.ApproveApprovalResponseObject, error) {
	a, err := s.decide(ctx, req.ApprovalId.String(), req.Body, api.ApprovalStateApproved)
	if err != nil {
		return nil, err
	}
	return api.ApproveApproval200JSONResponse(a), nil
}

func (s *Server) RejectApproval(ctx context.Context, req api.RejectApprovalRequestObject) (api.RejectApprovalResponseObject, error) {
	a, err := s.decide(ctx, req.ApprovalId.String(), req.Body, api.ApprovalStateRejected)
	if err != nil {
		return nil, err
	}
	return api.RejectApproval200JSONResponse(a), nil
}
