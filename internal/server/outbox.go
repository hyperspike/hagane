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
	// org is set on a change event (emitChange): the org it is about, and
	// repo the repo in it, nil for the org's own.
	org  uuid.UUID
	repo *uuid.UUID
	// in is the repo emitIn's event is about; nil for the request's.
	in *repoRow
	// project is the project a project's event is about (emitProject,
	// emitItem).
	project *projectEvent
}

// projectEvent is the project an event is about, and for one about an
// issue's item, the issue's repo. gone is a deleted project's: the org's
// event, read with perm on the org.
type projectEvent struct {
	id, org, enterprise uuid.UUID
	repo                *uuid.UUID
	gone                bool
}

// emit queues an event about the request's repo, readable with perm.
func emit(ctx context.Context, typ, perm string, payload map[string]any) {
	st := stateFrom(ctx)
	st.events = append(st.events, outEvent{typ: typ, perm: perm, payload: payload})
}

// emitIn is emit about repo r, of the request's enterprise, whose change the
// caller could make.
func emitIn(ctx context.Context, r *repoRow, typ, perm string, payload map[string]any) {
	st := stateFrom(ctx)
	st.events = append(st.events, outEvent{typ: typ, perm: perm, payload: payload, in: r})
}

// emitChange queues a repo.*, member.* or team_member.* event, about a repo
// in org or, with repo nil, the org itself. What reads it follows from the
// type (hagane_change_event). Unlike emit's, its repo needn't be the request's: it may
// have just been made, or moved.
func emitChange(ctx context.Context, typ string, org uuid.UUID, repo *uuid.UUID, payload map[string]any) {
	st := stateFrom(ctx)
	st.events = append(st.events, outEvent{typ: typ, payload: payload, org: org, repo: repo})
}

// emitRepo queues a repo.* event about r as it is now, with what else the
// type carries.
func emitRepo(ctx context.Context, typ string, r *repoRow, more map[string]any) {
	id := uuid.MustParse(r.ID)
	payload := map[string]any{"repo": map[string]any{"id": r.ID, "name": r.Name, "visibility": r.Visibility}}
	for k, v := range more {
		payload[k] = v
	}
	emitChange(ctx, typ, uuid.MustParse(r.OrgID), &id, payload)
}

// emitRole queues member.added or, when they had another role before,
// member.role_changed; nothing when the role is the one they had.
func emitRole(ctx context.Context, org uuid.UUID, repo *uuid.UUID, member uuid.UUID, before, role string) error {
	if before == role {
		return nil
	}
	more := map[string]any{"role": role}
	typ := "member.added"
	if before != "" {
		typ, more["from"] = "member.role_changed", before
	}
	return emitMember(ctx, typ, org, repo, member, more)
}

// emitMember queues a member.* or team_member.* event about member.
func emitMember(ctx context.Context, typ string, org uuid.UUID, repo *uuid.UUID, member uuid.UUID, more map[string]any) error {
	m, err := refs(ctx, []uuid.UUID{member})
	if err != nil {
		return internalError(err)
	}
	ref := refOf(m, &member)
	payload := map[string]any{"member": map[string]any{"id": member, "login": ref.Login, "kind": ref.Kind}}
	for k, v := range more {
		payload[k] = v
	}
	emitChange(ctx, typ, org, repo, payload)
	return nil
}

// writeEvents writes the request's queued events.
func (s *Server) writeEvents(ctx context.Context, events []outEvent) error {
	if len(events) == 0 {
		return nil
	}
	p := principalFrom(ctx)
	repo := s.repoFrom(ctx)
	if p == nil {
		return nil // only signed-in callers' changes
	}
	for _, e := range events {
		b, err := json.Marshal(eventPayload(e.payload))
		if err != nil {
			return err
		}
		if pe := e.project; pe != nil {
			if pe.enterprise.String() != p.Enterprise {
				continue // a change from another enterprise is none of this one's hooks' news
			}
			if pe.gone {
				if err := q(ctx).InsertEvent(ctx, db.InsertEventParams{EnterpriseID: pe.enterprise, Type: e.typ, OrgID: &pe.org, Perm: e.perm,
					ActorID: uuidPtr(p.ID), ActorLogin: p.Login, ActorKind: p.Kind, OnBehalfOf: uuidPtr(p.OnBehalfOf),
					OnBehalfLogin: p.OnBehalfLogin, Payload: b, At: s.now()}); err != nil {
					return err
				}
				continue
			}
			if err := q(ctx).InsertProjectEvent(ctx, db.InsertProjectEventParams{EnterpriseID: pe.enterprise, Type: e.typ, OrgID: &pe.org,
				RepoID: pe.repo, ProjectID: &pe.id, Perm: e.perm, ActorID: uuidPtr(p.ID), ActorLogin: p.Login, ActorKind: p.Kind,
				OnBehalfOf: uuidPtr(p.OnBehalfOf), OnBehalfLogin: p.OnBehalfLogin, Payload: b, At: s.now()}); err != nil {
				return err
			}
			continue
		}
		if e.org != uuid.Nil {
			if err := q(ctx).ChangeEvent(ctx, db.ChangeEventParams{Type: e.typ, OrgID: e.org, RepoID: e.repo,
				Payload: b, At: s.now()}); err != nil {
				return err
			}
			continue
		}
		in := repo
		if e.in != nil {
			in = e.in
		}
		if in == nil {
			continue // emit's are about the request's repo
		}
		rid, oid := uuid.MustParse(in.ID), uuid.MustParse(in.OrgID)
		if err := q(ctx).InsertEvent(ctx, db.InsertEventParams{EnterpriseID: uuid.MustParse(in.Enterprise), Type: e.typ,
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
		EnterpriseID: uuid.MustParse(repo.Enterprise), After: req.Params.After, Lim: int32(limitOr(req.Params.Limit))}) // #nosec G115 -- the limit is at most 100, the limit parameter's maximum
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

// readerOnly are an issue's fields that depend on who reads it: its
// parent, its counts of sub-issues and links, and what closes it. An
// event is stored once for all its readers, so it never carries them.
var readerOnly = []string{"parent", "sub_issues_summary", "issue_dependencies_summary", "parent_ready_to_close", "closing_pulls"}

// eventPayload is p with every issue in it, at the top, without the
// fields of readerOnly.
func eventPayload(p map[string]any) map[string]any {
	var out map[string]any
	for k, v := range p {
		var is *api.Issue
		switch x := v.(type) {
		case api.Issue:
			is = &x
		case *api.Issue:
			is = x
		default:
			continue
		}
		b, err := json.Marshal(is)
		if err != nil {
			continue // Marshal fails on the whole payload too
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			continue
		}
		for _, f := range readerOnly {
			delete(m, f)
		}
		if out == nil {
			out = make(map[string]any, len(p))
			for k2, v2 := range p {
				out[k2] = v2
			}
		}
		out[k] = m
	}
	if out == nil {
		return p
	}
	return out
}
