package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/ssf"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Hagane as a Shared Signals transmitter (internal/ssf's transmit.go,
// docs/design/step-up-ssf-dbsc.md §2, Transmitting): who receives the enterprise's
// CAEP and RISC events, and their streams. The receivers manage their
// streams through the stream management API, with their tokens; owners
// can make push streams for them here, pause, disable and remove them.

func (s *Server) ssfStream(r db.ListSSFTxStreamsRow) api.SSFTransmitterStream {
	out := api.SSFTransmitterStream{Id: r.ID, ReceiverId: r.ReceiverID, Description: r.Description,
		DeliveryMethod: ssf.Method(r.Delivery), EndpointUrl: ssf.Endpoint(s.baseURL, r.Delivery, r.EndpointUrl, r.ID),
		Aud: ssf.Audience(s.baseURL, r.Audience, r.Delivery, r.EndpointUrl, r.ID), EventsRequested: r.EventsRequested,
		EventsDelivered: ssf.Delivered(r.EventsRequested), Status: api.SSFTransmitterStreamStatus(r.Status),
		StatusReason: r.StatusReason, StatusBy: api.SSFTransmitterStreamStatusBy(r.StatusBy), StatusByLogin: r.StatusByLogin,
		IncludeEmail: r.IncludeEmail, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(), LastError: r.LastError,
		Queued: r.Queued, LastAttemptAt: when(r.LastAttemptAt), LastSuccessAt: when(r.LastSuccessAt)}
	if out.EventsRequested == nil {
		out.EventsRequested = []string{}
	}
	return out
}

func (s *Server) ssfStreams(ctx context.Context, eid uuid.UUID, receiver, id *uuid.UUID) ([]api.SSFTransmitterStream, error) {
	rows, err := q(ctx).ListSSFTxStreams(ctx, db.ListSSFTxStreamsParams{EnterpriseID: eid, ReceiverID: receiver, ID: id})
	if err != nil {
		return nil, internalError(err)
	}
	out := []api.SSFTransmitterStream{}
	for _, r := range rows {
		out = append(out, s.ssfStream(r))
	}
	return out, nil
}

func (s *Server) ssfOneStream(ctx context.Context, eid, id uuid.UUID) (api.SSFTransmitterStream, error) {
	l, err := s.ssfStreams(ctx, eid, nil, &id)
	if err != nil {
		return api.SSFTransmitterStream{}, err
	}
	if len(l) == 0 {
		return api.SSFTransmitterStream{}, problem(http.StatusNotFound, "not_found", "No such stream.")
	}
	return l[0], nil
}

func ssfReceiverAPI(r db.ListSSFTxReceiversRow, streams []api.SSFTransmitterStream) api.SSFTransmitterReceiver {
	out := api.SSFTransmitterReceiver{Id: r.ID, Name: r.Name, Audience: r.Audience, SigningAlg: api.SSFSigningAlg(r.SigningAlg),
		CreatedAt: r.CreatedAt.UTC(), Streams: []api.SSFTransmitterStream{}}
	if r.LastUsedAt.After(time.Unix(0, 0)) {
		out.LastUsedAt = r.LastUsedAt.UTC()
	}
	if r.TokenRevokedAt.After(time.Unix(0, 0)) {
		out.TokenRevokedAt = r.TokenRevokedAt.UTC()
		out.TokenRevokedReason = r.TokenRevokedReason
	}
	for _, st := range streams {
		if st.ReceiverId == r.ID {
			out.Streams = append(out.Streams, st)
		}
	}
	return out
}

func (s *Server) ListSsfTransmitterReceivers(ctx context.Context, req api.ListSsfTransmitterReceiversRequestObject) (api.ListSsfTransmitterReceiversResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListSSFTxReceivers(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	streams, err := s.ssfStreams(ctx, eid, nil, nil)
	if err != nil {
		return nil, err
	}
	out := api.SSFTransmitterReceiverList{Items: []api.SSFTransmitterReceiver{}, Issuer: s.baseURL,
		ConfigurationUrl: ssf.ConfigurationURL(s.baseURL), JwksUri: ssf.JWKSURL(s.baseURL), EventsSupported: ssf.Supported}
	for _, r := range rows {
		out.Items = append(out.Items, ssfReceiverAPI(r, streams))
	}
	return api.ListSsfTransmitterReceivers200JSONResponse(out), nil
}

func (s *Server) CreateSsfTransmitterReceiver(ctx context.Context, req api.CreateSsfTransmitterReceiverRequestObject) (api.CreateSsfTransmitterReceiverResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	alg, err := s.ssfAlgReady(ctx, b.SigningAlg)
	if err != nil {
		return nil, err
	}
	tok, hash, err := ssf.NewToken()
	if err != nil {
		return nil, internalError(err)
	}
	id := uuid.New()
	err = q(ctx).CreateSSFTxReceiver(ctx, db.CreateSSFTxReceiverParams{ID: id, EnterpriseID: eid, Name: b.Name, TokenHash: hash,
		Audience: b.Audience, SigningAlg: alg, At: s.now()})
	switch {
	case store.IsUniqueViolation(err, "ssf_tx_receivers_name"):
		return nil, problem(http.StatusConflict, "name_taken", "Another receiver has that name.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "You need enterprise.ssf.write.")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "ssf_receiver:" + id.String()
	st.detail = map[string]any{"name": b.Name, "audience": b.Audience, "signing_alg": alg}
	rows, err := q(ctx).ListSSFTxReceivers(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		if r.ID == id {
			return api.CreateSsfTransmitterReceiver201JSONResponse(api.SSFTransmitterReceiverCreated{Receiver: ssfReceiverAPI(r, nil), Token: tok}), nil
		}
	}
	return nil, internalError(errors.New("ssf: the new receiver isn't listed"))
}

// SetSSFES384 is what makes the transmitter's ES384 key ready.
func (s *Server) SetSSFES384(f func(context.Context) error) { s.ssfES384 = f }

// ssfAlgReady is ssfAlg, with an ES384 choice's key made ready first:
// creating it in OpenBao can fail where the policy doesn't cover it.
func (s *Server) ssfAlgReady(ctx context.Context, a api.SSFSigningAlg) (string, error) {
	alg, err := ssfAlg(a)
	if err != nil || alg != ssf.AlgES384 {
		return alg, err
	}
	if s.ssfES384 == nil { // tests without a transmitter
		return alg, nil
	}
	if err := s.ssfES384(ctx); err != nil {
		slog.Error("ssf: the ES384 signing key can't be made ready", "err", err)
		return "", problem(http.StatusServiceUnavailable, "signing_key_unavailable",
			"The ES384 signing key can't be made: if it's kept in OpenBao, its policy must allow creating, reading and signing with HAGANE_BAO_SSF_ES384_KEY (hagane-ssf-es384).")
	}
	return alg, nil
}

// ssfAlg is a receiver's signing algorithm, ES256 when none is given.
func ssfAlg(a api.SSFSigningAlg) (string, error) {
	switch string(a) {
	case "":
		return ssf.AlgES256, nil
	case ssf.AlgES256, ssf.AlgES384:
		return string(a), nil
	}
	return "", problem(http.StatusBadRequest, "invalid_signing_alg", "signing_alg is ES256 or ES384.")
}

// UpdateSsfTransmitterReceiver changes what a receiver's SETs are signed
// with, from the next one queued.
func (s *Server) UpdateSsfTransmitterReceiver(ctx context.Context, req api.UpdateSsfTransmitterReceiverRequestObject) (api.UpdateSsfTransmitterReceiverResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if req.Body.SigningAlg == "" {
		return nil, problem(http.StatusBadRequest, "invalid_signing_alg", "signing_alg is ES256 or ES384.")
	}
	alg, err := s.ssfAlgReady(ctx, req.Body.SigningAlg)
	if err != nil {
		return nil, err
	}
	name, err := q(ctx).SetSSFTxReceiverAlg(ctx, db.SetSSFTxReceiverAlgParams{ID: req.ReceiverId, EnterpriseID: eid, SigningAlg: alg})
	switch {
	case store.NotFound(err):
		return nil, problem(http.StatusNotFound, "not_found", "No such receiver.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "You need enterprise.ssf.write.")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "ssf_receiver:" + req.ReceiverId.String()
	st.detail = map[string]any{"name": name, "signing_alg": alg}
	rows, err := q(ctx).ListSSFTxReceivers(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	streams, err := s.ssfStreams(ctx, eid, &req.ReceiverId, nil)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.ID == req.ReceiverId {
			return api.UpdateSsfTransmitterReceiver200JSONResponse(ssfReceiverAPI(r, streams)), nil
		}
	}
	return nil, problem(http.StatusNotFound, "not_found", "No such receiver.")
}

func (s *Server) DeleteSsfTransmitterReceiver(ctx context.Context, req api.DeleteSsfTransmitterReceiverRequestObject) (api.DeleteSsfTransmitterReceiverResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	name, err := q(ctx).DeleteSSFTxReceiver(ctx, db.DeleteSSFTxReceiverParams{ID: req.ReceiverId, EnterpriseID: eid})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "No such receiver.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "ssf_receiver:" + req.ReceiverId.String()
	st.detail = map[string]any{"name": name}
	return api.DeleteSsfTransmitterReceiver204Response{}, nil
}

func (s *Server) RotateSsfTransmitterReceiverToken(ctx context.Context, req api.RotateSsfTransmitterReceiverTokenRequestObject) (api.RotateSsfTransmitterReceiverTokenResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	tok, hash, err := ssf.NewToken()
	if err != nil {
		return nil, internalError(err)
	}
	name, err := q(ctx).RotateSSFTxReceiverToken(ctx, db.RotateSSFTxReceiverTokenParams{ID: req.ReceiverId, EnterpriseID: eid, TokenHash: hash})
	if store.NotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "No such receiver.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "ssf_receiver:" + req.ReceiverId.String()
	st.detail = map[string]any{"name": name}
	rows, err := q(ctx).ListSSFTxReceivers(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	streams, err := s.ssfStreams(ctx, eid, &req.ReceiverId, nil)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.ID == req.ReceiverId {
			return api.RotateSsfTransmitterReceiverToken200JSONResponse(api.SSFTransmitterReceiverCreated{Receiver: ssfReceiverAPI(r, streams), Token: tok}), nil
		}
	}
	return nil, internalError(errors.New("ssf: the receiver isn't listed"))
}

func (s *Server) CreateSsfTransmitterStream(ctx context.Context, req api.CreateSsfTransmitterStreamRequestObject) (api.CreateSsfTransmitterStreamResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	events := b.EventsRequested
	if len(events) == 0 {
		events = ssf.Supported
	}
	f := ssf.StreamFields{Delivery: "push", Endpoint: b.EndpointUrl, Description: b.Description, Authorization: b.AuthorizationHeader, Events: events}
	if msg := ssf.CheckStream(f); msg != "" {
		return nil, problem(http.StatusBadRequest, "invalid_stream", msg)
	}
	rows, err := q(ctx).ListSSFTxReceivers(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	found := false
	for _, r := range rows {
		found = found || r.ID == req.ReceiverId
	}
	if !found {
		return nil, problem(http.StatusNotFound, "not_found", "No such receiver.")
	}
	n, err := q(ctx).CountSSFTxStreams(ctx, req.ReceiverId)
	if err != nil {
		return nil, internalError(err)
	}
	if n >= ssf.MaxStreams {
		return nil, problem(http.StatusConflict, "too_many_streams", "A receiver has at most 5 streams.")
	}
	sid := uuid.New()
	sealed := ""
	if f.Authorization != "" {
		if sealed, err = s.sealSecret(secrets.ForEnterprise(ctx, eid), "ssf_tx_streams", "authorization_header", sid, f.Authorization); err != nil {
			return nil, err
		}
	}
	err = q(ctx).CreateSSFTxStream(ctx, db.CreateSSFTxStreamParams{ID: sid, ReceiverID: req.ReceiverId, EnterpriseID: eid,
		Description: f.Description, Delivery: "push", EndpointUrl: f.Endpoint, AuthorizationHeader: sealed, EventsRequested: events,
		IncludeEmail: b.IncludeEmail, At: s.now()})
	if store.IsCode(err, "42501") {
		return nil, problem(http.StatusForbidden, "forbidden", "You need enterprise.ssf.write.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "ssf_stream:" + sid.String()
	st.detail = map[string]any{"receiver_id": req.ReceiverId.String(), "endpoint_url": f.Endpoint, "events_requested": events,
		"include_email": b.IncludeEmail}
	out, err := s.ssfOneStream(ctx, eid, sid)
	if err != nil {
		return nil, err
	}
	return api.CreateSsfTransmitterStream201JSONResponse(out), nil
}

func (s *Server) UpdateSsfTransmitterStream(ctx context.Context, req api.UpdateSsfTransmitterStreamRequestObject) (api.UpdateSsfTransmitterStreamResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b.Status == nil && b.IncludeEmail == nil {
		return nil, problem(http.StatusBadRequest, "invalid_stream", "Give status or include_email.")
	}
	if b.Reason != nil && b.Status == nil {
		return nil, problem(http.StatusBadRequest, "invalid_stream", "reason goes with status.")
	}
	detail := map[string]any{}
	now := s.now()
	if b.Status != nil {
		switch *b.Status {
		case api.SSFTransmitterStreamStatusEnabled, api.SSFTransmitterStreamStatusPaused, api.SSFTransmitterStreamStatusDisabled:
		default:
			return nil, problem(http.StatusBadRequest, "invalid_status", "status is enabled, paused or disabled.")
		}
		reason := ""
		if b.Reason != nil {
			reason = *b.Reason
		}
		var by *uuid.UUID
		if p := principalFrom(ctx); p != nil {
			if id, err := uuid.Parse(p.ID); err == nil {
				by = &id
			}
		}
		ok, err := ssf.SetStatus(ctx, q(ctx), eid, req.StreamId, nil, by, string(*b.Status), reason, now)
		if err != nil {
			return nil, internalError(err)
		}
		if !ok {
			return nil, problem(http.StatusNotFound, "not_found", "No such stream.")
		}
		detail["status"], detail["reason"] = *b.Status, reason
	}
	if b.IncludeEmail != nil {
		n, err := q(ctx).SetSSFTxStreamIncludeEmail(ctx, db.SetSSFTxStreamIncludeEmailParams{ID: req.StreamId, EnterpriseID: eid,
			IncludeEmail: *b.IncludeEmail, At: now})
		if err != nil {
			return nil, internalError(err)
		}
		if n == 0 {
			return nil, problem(http.StatusNotFound, "not_found", "No such stream.")
		}
		detail["include_email"] = *b.IncludeEmail
	}
	st := stateFrom(ctx)
	st.resource = "ssf_stream:" + req.StreamId.String()
	st.detail = detail
	out, err := s.ssfOneStream(ctx, eid, req.StreamId)
	if err != nil {
		return nil, err
	}
	return api.UpdateSsfTransmitterStream200JSONResponse(out), nil
}

func (s *Server) DeleteSsfTransmitterStream(ctx context.Context, req api.DeleteSsfTransmitterStreamRequestObject) (api.DeleteSsfTransmitterStreamResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteSSFTxStream(ctx, db.DeleteSSFTxStreamParams{ID: req.StreamId, EnterpriseID: eid})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "No such stream.")
	}
	stateFrom(ctx).resource = "ssf_stream:" + req.StreamId.String()
	return api.DeleteSsfTransmitterStream204Response{}, nil
}
