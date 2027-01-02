package server

import (
	"bytes"
	"context"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The audit log through the API. An enterprise's owners read all of it, an
// org's owners the records about their org (audit_log.org_id, which the
// audit middleware sets from the request's repo or org). Agents read none
// of it. The hash chain is the database's (00018); verify recomputes it.

type auditFilter struct {
	actor, event, resource, org, run string
	since, until                     time.Time
	cursor                           api.CursorParam
	limit                            api.LimitParam
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (s *Server) auditPage(ctx context.Context, eid uuid.UUID, oid *uuid.UUID, f auditFilter) (api.AuditEventPage, error) {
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
		Event: f.event, Resource: f.resource, Run: f.run, Since: timePtr(f.since), Until: timePtr(f.until), BeforeSeq: before,
		Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return api.AuditEventPage{}, internalError(err)
	}
	page := api.AuditEventPage{Items: []api.AuditEvent{}}
	if len(rows) > limit {
		page.NextCursor = encodeCursor(strconv.FormatInt(rows[limit-1].Seq, 10))
		rows = rows[:limit]
	}
	rv, err := s.reveal(ctx, eid, rows)
	if err != nil {
		return api.AuditEventPage{}, err
	}
	for i, r := range rows {
		page.Items = append(page.Items, auditlog.EventOf(r, rv[i]))
	}
	return page, nil
}

func (s *Server) ListEnterpriseAuditLog(ctx context.Context, req api.ListEnterpriseAuditLogRequestObject) (api.ListEnterpriseAuditLogResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	p := req.Params
	page, err := s.auditPage(ctx, eid, nil, auditFilter{actor: p.Actor, event: p.Event, resource: p.Resource, run: p.Run, org: p.Org,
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
	page, err := s.auditPage(ctx, eid, &oid, auditFilter{actor: p.Actor, event: p.Event, resource: p.Resource, run: p.Run,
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
		AnchorsChecked: v.AnchorsChecked, FirstSeq: v.FirstSeq, LastSeq: v.LastSeq, LastHash: hex.EncodeToString(v.LastHash)}, nil
}

// --- export ---

type exportFilter struct {
	format                           string
	actor, event, resource, org, run string
	since, until                     time.Time
	fromSeq                          int64
	limit                            int
}

// export renders up to f.limit records, oldest first, and the from_seq of
// the rest (0 for none).
func (s *Server) export(ctx context.Context, eid uuid.UUID, oid *uuid.UUID, f exportFilter) (*bytes.Buffer, int64, error) {
	limit := f.limit
	if limit == 0 {
		limit = 10000
	}
	rows, err := q(ctx).ExportAuditLog(ctx, db.ExportAuditLogParams{EnterpriseID: eid, OrgID: oid, OrgLogin: f.org,
		Actor: f.actor, Event: f.event, Resource: f.resource, Run: f.run, Since: timePtr(f.since), Until: timePtr(f.until),
		FromSeq: max(f.fromSeq, 1), Lim: int32(limit + 1)})
	if err != nil {
		return nil, 0, internalError(err)
	}
	var next int64
	if len(rows) > limit {
		next, rows = rows[limit].Seq, rows[:limit]
	}
	recs := make([]auditlog.Row, len(rows))
	for i, r := range rows {
		recs[i] = auditlog.Row(r)
	}
	rv, err := s.reveal(ctx, eid, recs)
	if err != nil {
		return nil, 0, err
	}
	var buf bytes.Buffer
	if f.format == "csv" {
		err = auditlog.WriteCSV(&buf, recs, rv)
	} else {
		err = auditlog.WriteJSONLines(&buf, recs, rv)
	}
	if err != nil {
		return nil, 0, internalError(err)
	}
	return &buf, next, nil
}

func (s *Server) ExportEnterpriseAuditLog(ctx context.Context, req api.ExportEnterpriseAuditLogRequestObject) (api.ExportEnterpriseAuditLogResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	p := req.Params
	buf, next, err := s.export(ctx, eid, nil, exportFilter{format: string(p.Format), actor: p.Actor, event: p.Event,
		resource: p.Resource, run: p.Run, org: p.Org, since: p.Since, until: p.Until, fromSeq: p.FromSeq, limit: p.Limit})
	if err != nil {
		return nil, err
	}
	h := api.ExportEnterpriseAuditLog200ResponseHeaders{XHaganeNextSeq: next}
	if p.Format == api.ExportEnterpriseAuditLogParamsFormatCsv {
		return api.ExportEnterpriseAuditLog200TextcsvResponse{Body: buf, Headers: h, ContentLength: int64(buf.Len())}, nil
	}
	return api.ExportEnterpriseAuditLog200ApplicationxNdjsonResponse{Body: buf, Headers: h, ContentLength: int64(buf.Len())}, nil
}

func (s *Server) ExportOrgAuditLog(ctx context.Context, req api.ExportOrgAuditLogRequestObject) (api.ExportOrgAuditLogResponseObject, error) {
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	eid, err := q(ctx).OrgEnterprise(ctx, oid)
	if err != nil {
		return nil, internalError(err)
	}
	p := req.Params
	buf, next, err := s.export(ctx, eid, &oid, exportFilter{format: string(p.Format), actor: p.Actor, event: p.Event,
		resource: p.Resource, run: p.Run, since: p.Since, until: p.Until, fromSeq: p.FromSeq, limit: p.Limit})
	if err != nil {
		return nil, err
	}
	h := api.ExportOrgAuditLog200ResponseHeaders{XHaganeNextSeq: next}
	if p.Format == api.ExportOrgAuditLogParamsFormatCsv {
		return api.ExportOrgAuditLog200TextcsvResponse{Body: buf, Headers: h, ContentLength: int64(buf.Len())}, nil
	}
	return api.ExportOrgAuditLog200ApplicationxNdjsonResponse{Body: buf, Headers: h, ContentLength: int64(buf.Len())}, nil
}

// --- anchors and retention ---

func (s *Server) ListAuditAnchors(ctx context.Context, req api.ListAuditAnchorsRequestObject) (api.ListAuditAnchorsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	after, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	var before int64
	if after != "" {
		if before, err = strconv.ParseInt(after, 10, 64); err != nil {
			return nil, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
	}
	limit := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListAuditAnchors(ctx, db.ListAuditAnchorsParams{EnterpriseID: eid, BeforeSeq: before, Lim: int32(limit + 1)}) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.AuditAnchorPage{Items: []api.AuditAnchor{}}
	for i, r := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(strconv.FormatInt(rows[limit-1].Seq, 10))
			break
		}
		page.Items = append(page.Items, api.AuditAnchor{Seq: r.Seq, Hash: hex.EncodeToString(r.Hash), At: r.At,
			Location: r.Location, RetainUntil: r.RetainUntil})
	}
	return api.ListAuditAnchors200JSONResponse(page), nil
}

func auditSettings(ctx context.Context, eid uuid.UUID) (api.AuditSettings, error) {
	st, err := q(ctx).AuditStatus(ctx, eid)
	if err != nil {
		return api.AuditSettings{}, internalError(err)
	}
	out := api.AuditSettings{HeadSeq: st.HeadSeq, AnchoredSeq: st.AnchoredSeq, PrunedThrough: st.PrunedThrough}
	if st.HasRetention {
		d := int(st.RetentionDays)
		out.RetentionDays = &d
	}
	if st.Anchored {
		out.AnchoredAt = st.AnchoredAt
	}
	return out, nil
}

func (s *Server) GetAuditSettings(ctx context.Context, req api.GetAuditSettingsRequestObject) (api.GetAuditSettingsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := auditSettings(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.GetAuditSettings200JSONResponse(out), nil
}

func (s *Server) UpdateAuditSettings(ctx context.Context, req api.UpdateAuditSettingsRequestObject) (api.UpdateAuditSettingsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	var days *int32
	if d := req.Body.RetentionDays; d != nil {
		v := int32(*d) // #nosec G115 -- retention_days is 30 to 36500, the spec's bounds
		days = &v
	}
	ok, err := q(ctx).SetAuditRetention(ctx, db.SetAuditRetentionParams{EnterpriseID: eid, Days: days})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners set its audit retention.")
	}
	st := stateFrom(ctx)
	st.resource = "enterprise:" + eid.String()
	st.detail = map[string]any{"retention_days": req.Body.RetentionDays}
	out, err := auditSettings(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.UpdateAuditSettings200JSONResponse(out), nil
}

// --- streams ---

func streamAPI(r db.ListAuditStreamsRow) api.AuditStream {
	out := api.AuditStream{Id: r.ID, Name: r.Name, Kind: api.AuditStreamKind(r.Kind), Url: r.Url, Enabled: r.Enabled,
		DeliveredSeq: r.DeliveredSeq, LastError: r.LastError, CreatedAt: r.CreatedAt, Classes: []api.AuditStreamClass{}}
	for _, c := range r.Classes {
		out.Classes = append(out.Classes, api.AuditStreamClass(c))
	}
	if r.SignalsAt != nil && len(r.Classes) > 0 && !(len(r.Classes) == 1 && r.Classes[0] == "audit") {
		out.SignalsDeliveredAt = *r.SignalsAt
	}
	if r.LastAttemptAt != nil {
		out.LastAttemptAt = *r.LastAttemptAt
	}
	if r.LastSuccessAt != nil {
		out.LastSuccessAt = *r.LastSuccessAt
	}
	return out
}

func auditStream(ctx context.Context, eid, id uuid.UUID) (api.AuditStream, error) {
	rows, err := q(ctx).ListAuditStreams(ctx, db.ListAuditStreamsParams{EnterpriseID: eid, ID: &id})
	if err != nil {
		return api.AuditStream{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.AuditStream{}, problem(http.StatusNotFound, "not_found", "The enterprise has no audit stream with that id.")
	}
	return streamAPI(rows[0]), nil
}

// streamClasses is a request's classes as stored, in the spec's order:
// nil when it named none.
func streamClasses(cs []api.AuditStreamClass) []string {
	if cs == nil {
		return nil
	}
	out := []string{}
	for _, c := range []string{"audit", "git.access", "git.refused", "lfs.download", "registry.pull", "archive.download",
		"api.refused", "credential.use", "security.finding", "auth.grant"} {
		if slices.Contains(cs, api.AuditStreamClass(c)) {
			out = append(out, c)
		}
	}
	return out
}

func streamNameTaken() *Problem {
	return problem(http.StatusConflict, "name_taken", "Another of the enterprise's audit streams has that name.")
}

func (s *Server) ListAuditStreams(ctx context.Context, req api.ListAuditStreamsRequestObject) (api.ListAuditStreamsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListAuditStreams(ctx, db.ListAuditStreamsParams{EnterpriseID: eid})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.AuditStreamPage{Items: []api.AuditStream{}}
	for _, r := range rows {
		page.Items = append(page.Items, streamAPI(r))
	}
	return api.ListAuditStreams200JSONResponse(page), nil
}

func (s *Server) GetAuditStream(ctx context.Context, req api.GetAuditStreamRequestObject) (api.GetAuditStreamResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := auditStream(ctx, eid, req.StreamId)
	if err != nil {
		return nil, err
	}
	return api.GetAuditStream200JSONResponse(out), nil
}

func (s *Server) CreateAuditStream(ctx context.Context, req api.CreateAuditStreamRequestObject) (api.CreateAuditStreamResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	enabled := b.Enabled == nil || *b.Enabled
	classes := streamClasses(b.Classes)
	if classes == nil {
		classes = []string{"audit"}
	}
	// The id is chosen here so the secret can be sealed to its row.
	sid := uuid.New()
	sealed, err := s.sealSecret(ctx, "audit_streams", "secret", sid, b.Secret)
	if err != nil {
		return nil, err
	}
	id, err := q(ctx).CreateAuditStream(ctx, db.CreateAuditStreamParams{ID: sid, EnterpriseID: eid, Name: b.Name, Kind: string(b.Kind),
		Url: b.Url, Secret: sealed, Enabled: enabled, Backfill: b.Backfill, Classes: classes, At: s.now()})
	switch {
	case store.IsUniqueViolation(err, "audit_streams_name"):
		return nil, streamNameTaken()
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners stream its audit log.")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "audit_stream:" + id.String()
	st.detail = map[string]any{"name": b.Name, "kind": b.Kind, "url": b.Url, "enabled": enabled, "backfill": b.Backfill,
		"classes": classes}
	out, err := auditStream(ctx, eid, id)
	if err != nil {
		return nil, err
	}
	return api.CreateAuditStream201JSONResponse(out), nil
}

func (s *Server) UpdateAuditStream(ctx context.Context, req api.UpdateAuditStreamRequestObject) (api.UpdateAuditStreamResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	var classes []string
	if b.Classes != nil {
		classes = streamClasses(*b.Classes)
	}
	var sealed *string
	if b.Secret != nil {
		v, err := s.sealSecret(ctx, "audit_streams", "secret", req.StreamId, *b.Secret)
		if err != nil {
			return nil, err
		}
		sealed = &v
	}
	n, err := q(ctx).UpdateAuditStream(ctx, db.UpdateAuditStreamParams{ID: req.StreamId, EnterpriseID: eid, Name: b.Name,
		Url: b.Url, Secret: sealed, Enabled: b.Enabled, Classes: classes, At: s.now()})
	switch {
	case store.IsUniqueViolation(err, "audit_streams_name"):
		return nil, streamNameTaken()
	case err != nil:
		return nil, internalError(err)
	case n == 0:
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no audit stream with that id.")
	}
	st := stateFrom(ctx)
	st.resource = "audit_stream:" + req.StreamId.String()
	st.detail = map[string]any{"secret_changed": b.Secret != nil}
	if b.Name != nil {
		st.detail["name"] = *b.Name
	}
	if b.Url != nil {
		st.detail["url"] = *b.Url
	}
	if b.Enabled != nil {
		st.detail["enabled"] = *b.Enabled
	}
	if classes != nil {
		st.detail["classes"] = classes
	}
	out, err := auditStream(ctx, eid, req.StreamId)
	if err != nil {
		return nil, err
	}
	return api.UpdateAuditStream200JSONResponse(out), nil
}

func (s *Server) DeleteAuditStream(ctx context.Context, req api.DeleteAuditStreamRequestObject) (api.DeleteAuditStreamResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteAuditStream(ctx, db.DeleteAuditStreamParams{ID: req.StreamId, EnterpriseID: eid, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The enterprise has no audit stream with that id.")
	}
	stateFrom(ctx).resource = "audit_stream:" + req.StreamId.String()
	return api.DeleteAuditStream204Response{}, nil
}
