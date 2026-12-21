package server

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The event outbox (00035): a handler queues events with emit, and the
// audit middleware writes them after the audit record, in the request's
// transaction, so they commit (or roll back) with the change.

type outEvent struct {
	typ, perm string
	payload   map[string]any
}

// emit queues an event about the request's repo, readable with perm.
func emit(ctx context.Context, typ, perm string, payload map[string]any) {
	st := stateFrom(ctx)
	st.events = append(st.events, outEvent{typ: typ, perm: perm, payload: payload})
}

// writeEvents writes the request's queued events.
func (s *Server) writeEvents(ctx context.Context, events []outEvent) error {
	if len(events) == 0 {
		return nil
	}
	p := principalFrom(ctx)
	repo := s.repoFrom(ctx)
	if p == nil || repo == nil {
		return nil // only repo events, from signed-in callers, so far
	}
	rid, oid := uuid.MustParse(repo.ID), uuid.MustParse(repo.OrgID)
	for _, e := range events {
		b, err := json.Marshal(e.payload)
		if err != nil {
			return err
		}
		if err := q(ctx).InsertEvent(ctx, db.InsertEventParams{EnterpriseID: uuid.MustParse(repo.Enterprise), Type: e.typ,
			OrgID: &oid, RepoID: &rid, Perm: e.perm, ActorID: uuidPtr(p.ID), ActorLogin: p.Login, ActorKind: p.Kind,
			OnBehalfOf: uuidPtr(p.OnBehalfOf), OnBehalfLogin: p.OnBehalfLogin, Payload: b, At: s.now()}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) ListRepoEvents(ctx context.Context, req api.ListRepoEventsRequestObject) (api.ListRepoEventsResponseObject, error) {
	repo := s.repoFrom(ctx)
	rows, err := q(ctx).ListRepoEvents(ctx, db.ListRepoEventsParams{RepoID: uuid.MustParse(repo.ID),
		EnterpriseID: uuid.MustParse(repo.Enterprise), After: req.Params.After, Lim: int32(limitOr(req.Params.Limit))})
	if err != nil {
		return nil, internalError(err)
	}
	out := api.EventPage{Items: make([]api.Event, 0, len(rows)), NextAfter: req.Params.After}
	for _, r := range rows {
		e := api.Event{Id: r.ID, Seq: r.Seq, Type: r.Type, At: r.At,
			Actor: api.PrincipalRef{Login: r.ActorLogin, Kind: api.PrincipalRefKind(r.ActorKind), OnBehalfOf: r.OnBehalfLogin}}
		e.Repository.Id, e.Repository.FullName = uuid.MustParse(repo.ID), repo.Owner+"/"+repo.Name
		if err := json.Unmarshal(r.Payload, &e.Payload); err != nil {
			return nil, internalError(err)
		}
		out.Items = append(out.Items, e)
		out.NextAfter = r.Seq
	}
	return api.ListRepoEvents200JSONResponse(out), nil
}
