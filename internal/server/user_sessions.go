package server

import (
	"context"
	"net/http"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A person's sessions (00124): where they're signed in, and signing those
// out. Only the UI's mount serves these (x-surface: ui), so a leaked token
// neither sees nor ends a session.

func (s *Server) ListUserSessions(ctx context.Context, _ api.ListUserSessionsRequestObject) (api.ListUserSessionsResponseObject, error) {
	rows, err := q(ctx).Sessions(ctx, s.now())
	if err != nil {
		return nil, internalError(err)
	}
	list := api.UserSessionList{Items: []api.UserSession{}}
	for _, r := range rows {
		v := api.UserSession{Id: r.ID, Current: r.Current, Provider: r.Provider, SourceIp: r.SourceIp,
			UserAgent: r.UserAgent, CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt}
		if !r.EndsAt.Equal(time.Unix(0, 0)) {
			v.EndsAt = r.EndsAt
		}
		list.Items = append(list.Items, v)
	}
	return api.ListUserSessions200JSONResponse(list), nil
}

func (s *Server) RevokeUserSession(ctx context.Context, req api.RevokeUserSessionRequestObject) (api.RevokeUserSessionResponseObject, error) {
	var ok bool
	var err error
	if inWindow(ctx) {
		ok, err = s.windowRevokeSessions(ctx, func(r db.SessionsRow) bool { return r.ID == req.SessionId })
	} else {
		ok, err = q(ctx).RevokeSession(ctx, db.RevokeSessionParams{SessionID: req.SessionId, At: s.now()})
	}
	if p, isP := err.(*Problem); isP {
		return nil, p
	}
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusNotFound, "not_found", "You have no live session with that id.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"session_id": req.SessionId.String()}
	return api.RevokeUserSession204Response{}, nil
}

func (s *Server) RevokeOtherUserSessions(ctx context.Context, _ api.RevokeOtherUserSessionsRequestObject) (api.RevokeOtherUserSessionsResponseObject, error) {
	var n int32
	var err error
	if inWindow(ctx) {
		n, err = s.windowRevokeOthers(ctx)
	} else {
		n, err = q(ctx).RevokeOtherSessions(ctx, s.now())
	}
	if p, isP := err.(*Problem); isP {
		return nil, p
	}
	if err != nil {
		return nil, internalError(err)
	}
	if n < 0 {
		return nil, problem(http.StatusForbidden, "forbidden", "Only a signed-in session ends the others.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"count": n}
	return api.RevokeOtherUserSessions204Response{}, nil
}

// windowRevokeSessions revokes, through the maintenance window, the
// caller's sessions that match: false when none does. Only sessions
// Postgres knows are listed; one signed in during the window ends by
// signing out in its browser.
func (s *Server) windowRevokeSessions(ctx context.Context, match func(db.SessionsRow) bool) (bool, error) {
	rows, err := q(ctx).Sessions(ctx, s.now())
	if err != nil {
		return false, err
	}
	found := false
	for _, r := range rows {
		if match(r) && !s.denied(ctx, r.ID) {
			if err := s.windowRevoke(ctx, r.ID); err != nil {
				return false, err
			}
			found = true
		}
	}
	return found, nil
}

// windowRevokeOthers is RevokeOtherSessions through the window: -1 when
// the caller isn't signed in with a session.
func (s *Server) windowRevokeOthers(ctx context.Context) (int32, error) {
	cred := credentialFrom(ctx)
	if cred == nil || cred.Kind != "session" {
		return -1, nil
	}
	var n int32
	_, err := s.windowRevokeSessions(ctx, func(r db.SessionsRow) bool {
		if r.Current || r.ID.String() == cred.ID {
			return false
		}
		n++
		return true
	})
	return n, err
}
