package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"sort"
	"time"

	"github.com/google/uuid"

	"hyperspike.io/sdlc/spikes/spectoolchain/internal/api"
	"hyperspike.io/sdlc/spikes/spectoolchain/internal/specmeta"
)

// approvalTTL is how long a human has to decide, and then how long the agent
// has to use the approval.
const approvalTTL = time.Hour

type approvalRow struct {
	api.Approval
	ID, Digest string
}

// approvalPending is returned by agentPolicy; responseError writes it as the
// operation's 202 ApprovalRequiredResponse.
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
		switch meta.Agent {
		case "deny":
			return nil, problem(http.StatusForbidden, "agent_denied", "Agents may not call "+meta.ID+".")
		case "approve":
			digest, body := requestDigest(meta.ID, r, req)
			if id := r.Header.Get("Approval-Id"); id != "" {
				a, err := s.useApproval(id, p, digest)
				if err != nil {
					return nil, err
				}
				ctx = context.WithValue(ctx, approvalKey, a)
				return f(ctx, w, r, req)
			}
			return nil, &approvalPending{s.requestApproval(meta, p, r, digest, body)}
		}
		return f(ctx, w, r, req)
	}
}

func (s *Server) requestApproval(meta specmeta.Operation, p *Principal, r *http.Request, digest string, body map[string]any) api.Approval {
	now := s.now()
	path := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	a := &approvalRow{ID: uuid.NewString(), Digest: digest}
	a.Approval = api.Approval{
		Id: uuid.MustParse(a.ID), State: api.ApprovalStatePending,
		Operation: meta.ID, Method: r.Method, Path: path, Body: body, RequestDigest: digest,
		Agent: p.ID, OnBehalfOf: p.OnBehalfOf, RequestedAt: now, ExpiresAt: now.Add(approvalTTL),
	}
	s.mu.Lock()
	s.approvals[a.ID] = a
	s.mu.Unlock()
	s.record(AuditRecord{Event: "approval.requested", Operation: meta.ID, Actor: p.ID, ActorKind: p.Kind,
		OnBehalfOf: p.OnBehalfOf, Resource: "approval:" + a.ID})
	return a.Approval
}

// useApproval checks and spends an approval. Every way it can fail is a 403
// with its own code, so the agent knows whether to ask again.
func (s *Server) useApproval(id string, p *Principal, digest string) (*approvalRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.approvals[id]
	if a != nil {
		s.expire(a)
	}
	switch {
	case a == nil || a.Agent != p.ID:
		return nil, problem(http.StatusForbidden, "approval_invalid", "No such approval for this agent.")
	case a.Digest != digest:
		return nil, problem(http.StatusForbidden, "approval_mismatch", "The approval was for a different request.")
	case a.State == api.ApprovalStateExpired:
		return nil, problem(http.StatusForbidden, "approval_expired", "The approval has expired; request a new one.")
	case a.State != api.ApprovalStateApproved:
		return nil, problem(http.StatusForbidden, "approval_"+string(a.State), "The approval is "+string(a.State)+".")
	}
	a.State = api.ApprovalStateUsed
	return a, nil
}

// expire moves a stale approval to expired. Callers hold s.mu.
func (s *Server) expire(a *approvalRow) {
	if (a.State == api.ApprovalStatePending || a.State == api.ApprovalStateApproved) && !s.now().Before(a.ExpiresAt) {
		a.State = api.ApprovalStateExpired
	}
}

// visibleApproval: the agent that asked and the human who decides can see
// it; anyone else gets 404.
func (s *Server) visibleApproval(ctx context.Context, id string) *approvalRow {
	p := principalFrom(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.approvals[id]
	if a == nil || p == nil || (a.Agent != p.ID && a.OnBehalfOf != p.ID) {
		return nil
	}
	s.expire(a)
	return a
}

func (s *Server) ListMyApprovals(ctx context.Context, req api.ListMyApprovalsRequestObject) (api.ListMyApprovalsResponseObject, error) {
	p := principalFrom(ctx)
	state := api.ApprovalState(req.Params.State)
	s.mu.Lock()
	var rows []api.Approval
	for _, a := range s.approvals {
		s.expire(a)
		if (a.Agent == p.ID || a.OnBehalfOf == p.ID) && a.State == state {
			rows = append(rows, a.Approval)
		}
	}
	s.mu.Unlock()
	// Newest first. The cursor is the sort key of the last item, inverted
	// time then id, so it sorts ascending like every other cursor.
	key := func(a api.Approval) string {
		return fmt.Sprintf("%019d/%s", math.MaxInt64-a.RequestedAt.UnixNano(), a.Id)
	}
	sort.Slice(rows, func(i, j int) bool { return key(rows[i]) < key(rows[j]) })
	page := api.ApprovalPage{Items: []api.Approval{}}
	after := ""
	if req.Params.Cursor != "" {
		var err error
		if after, err = decodeCursor(req.Params.Cursor); err != nil {
			return nil, err
		}
	}
	for _, a := range rows {
		if after != "" && key(a) <= after {
			continue
		}
		if len(page.Items) == limitOr(req.Params.Limit) {
			page.NextCursor = encodeCursor(key(page.Items[len(page.Items)-1]))
			break
		}
		page.Items = append(page.Items, a)
	}
	return api.ListMyApprovals200JSONResponse(page), nil
}

func (s *Server) GetApproval(ctx context.Context, req api.GetApprovalRequestObject) (api.GetApprovalResponseObject, error) {
	a := s.visibleApproval(ctx, req.ApprovalId.String())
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
	a := s.visibleApproval(ctx, id)
	if a == nil || a.OnBehalfOf != p.ID {
		return api.Approval{}, notFound()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.State != api.ApprovalStatePending {
		return api.Approval{}, problem(http.StatusConflict, "approval_decided", "The approval is already "+string(a.State)+".")
	}
	a.State, a.DecidedBy, a.DecidedAt = to, p.ID, s.now()
	if to == api.ApprovalStateApproved {
		a.ExpiresAt = s.now().Add(approvalTTL) // the agent's window to use it
	}
	if body != nil {
		a.Reason = body.Reason
	}
	stateFrom(ctx).resource = "approval:" + a.ID
	return a.Approval, nil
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
