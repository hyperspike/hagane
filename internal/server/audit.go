package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The audit log through the API. An enterprise's owners read all of it, an
// org's owners the records about their org (audit_log.org_id, which the
// audit middleware sets from the request's repo or org). Agents read none
// of it. The hash chain is the database's (00018); verify recomputes it.

type auditFilter struct {
	actor, event, resource, org string
	since, until                time.Time
	cursor                      api.CursorParam
	limit                       api.LimitParam
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func optUUID(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil
	}
	return *id
}

func auditPage(ctx context.Context, eid uuid.UUID, oid *uuid.UUID, f auditFilter) (api.AuditEventPage, error) {
	after, err := cursorOr(f.cursor)
	if err != nil {
		return api.AuditEventPage{}, err
	}
	var before int64
	if after != "" {
		if before, err = strconv.ParseInt(after, 10, 64); err != nil {
			return api.AuditEventPage{}, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
	}
	limit := limitOr(f.limit)
	rows, err := q(ctx).ListAuditLog(ctx, db.ListAuditLogParams{EnterpriseID: eid, OrgID: oid, OrgLogin: f.org, Actor: f.actor,
		Event: f.event, Resource: f.resource, Since: timePtr(f.since), Until: timePtr(f.until), BeforeSeq: before,
		Lim: int32(limit + 1)})
	if err != nil {
		return api.AuditEventPage{}, internalError(err)
	}
	page := api.AuditEventPage{Items: []api.AuditEvent{}}
	for i, r := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(strconv.FormatInt(rows[limit-1].Seq, 10))
			break
		}
		e := api.AuditEvent{Seq: r.Seq, At: r.At, Event: r.Event, Operation: r.Operation, ActorId: optUUID(r.ActorID),
			Actor: r.ActorLogin, ActorKind: r.ActorKind, OnBehalfOf: r.OnBehalfLogin, CredentialId: optUUID(r.CredentialID),
			Resource: r.Resource, Org: r.OrgLogin, ApprovalId: optUUID(r.ApprovalID), ApprovedBy: r.ApprovedByLogin,
			SourceIp: r.SourceIp, UserAgent: r.UserAgent, Detail: map[string]any{}, Hash: hex.EncodeToString(r.Hash),
			PrevHash: hex.EncodeToString(r.PrevHash)}
		_ = json.Unmarshal(r.Detail, &e.Detail)
		page.Items = append(page.Items, e)
	}
	return page, nil
}

func (s *Server) ListEnterpriseAuditLog(ctx context.Context, req api.ListEnterpriseAuditLogRequestObject) (api.ListEnterpriseAuditLogResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	p := req.Params
	page, err := auditPage(ctx, eid, nil, auditFilter{actor: p.Actor, event: p.Event, resource: p.Resource, org: p.Org,
		since: p.Since, until: p.Until, cursor: p.Cursor, limit: p.Limit})
	if err != nil {
		return nil, err
	}
	return api.ListEnterpriseAuditLog200JSONResponse(page), nil
}

func (s *Server) ListOrgAuditLog(ctx context.Context, req api.ListOrgAuditLogRequestObject) (api.ListOrgAuditLogResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	eid, err := q(ctx).OrgEnterprise(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	p := req.Params
	page, err := auditPage(ctx, eid, &oid, auditFilter{actor: p.Actor, event: p.Event, resource: p.Resource,
		since: p.Since, until: p.Until, cursor: p.Cursor, limit: p.Limit})
	if err != nil {
		return nil, err
	}
	return api.ListOrgAuditLog200JSONResponse(page), nil
}

func (s *Server) VerifyEnterpriseAuditLog(ctx context.Context, req api.VerifyEnterpriseAuditLogRequestObject) (api.VerifyEnterpriseAuditLogResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	from := req.Params.FromSeq
	if from == 0 {
		from = 1
	}
	v, err := q(ctx).VerifyAuditLog(ctx, db.VerifyAuditLogParams{EnterpriseID: eid, FromSeq: from})
	if err != nil {
		return nil, internalError(err)
	}
	return api.VerifyEnterpriseAuditLog200JSONResponse{Verified: v.BrokenAt == 0, Checked: v.Checked, BrokenAt: v.BrokenAt,
		LastSeq: v.LastSeq, LastHash: hex.EncodeToString(v.LastHash)}, nil
}
