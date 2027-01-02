package server

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Follows (docs/design/everyday.md, D6, 00268): people follow people of
// their enterprise; the followed's activity is a dashboard feed.

func follower(ctx context.Context) error {
	p := principalFrom(ctx)
	if p == nil {
		return problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	if p.Kind != "user" {
		return problem(http.StatusForbidden, "forbidden", "Only people follow people.")
	}
	return nil
}

func (s *Server) followee(ctx context.Context, login string) (uuid.UUID, error) {
	id, err := q(ctx).PrincipalByLogin(ctx, login)
	if store.NotFound(err) {
		return id, problem(http.StatusNotFound, "not_found", "There's nobody called "+login+" here.")
	}
	if err != nil {
		return id, internalError(err)
	}
	return id, nil
}

func (s *Server) CheckFollowing(ctx context.Context, req api.CheckFollowingRequestObject) (api.CheckFollowingResponseObject, error) {
	if err := follower(ctx); err != nil {
		return nil, err
	}
	id, err := s.followee(ctx, req.Login)
	if err != nil {
		return nil, err
	}
	yes, err := q(ctx).Follows(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	if !yes {
		return nil, problem(http.StatusNotFound, "not_found", "You don't follow "+req.Login+".")
	}
	return api.CheckFollowing204Response{}, nil
}

func (s *Server) FollowUser(ctx context.Context, req api.FollowUserRequestObject) (api.FollowUserResponseObject, error) {
	if err := follower(ctx); err != nil {
		return nil, err
	}
	id, err := s.followee(ctx, req.Login)
	if err != nil {
		return nil, err
	}
	if id.String() == principalFrom(ctx).ID {
		return nil, problem(http.StatusBadRequest, "invalid_request", "You can't follow yourself.")
	}
	err = q(ctx).Follow(ctx, db.FollowParams{FolloweeID: id, At: s.now()})
	if store.IsCode(err, "42501") { // row security: not a person of your enterprise
		return nil, problem(http.StatusNotFound, "not_found", "There's nobody called "+req.Login+" here to follow.")
	}
	if err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).resource = "principal:" + id.String()
	return api.FollowUser204Response{}, nil
}

func (s *Server) UnfollowUser(ctx context.Context, req api.UnfollowUserRequestObject) (api.UnfollowUserResponseObject, error) {
	if err := follower(ctx); err != nil {
		return nil, err
	}
	id, err := s.followee(ctx, req.Login)
	if err != nil {
		return nil, err
	}
	if err := q(ctx).Unfollow(ctx, id); err != nil {
		return nil, internalError(err)
	}
	stateFrom(ctx).resource = "principal:" + id.String()
	return api.UnfollowUser204Response{}, nil
}

type followRow struct {
	id    uuid.UUID
	login string
	kind  string
	at    time.Time
}

func (s *Server) followPage(ctx context.Context, cursor api.CursorParam, limit api.LimitParam, followers bool) (api.FollowPage, error) {
	page := api.FollowPage{Items: []api.Follow{}}
	if err := follower(ctx); err != nil {
		return page, err
	}
	lim := limitOr(limit)
	var at *time.Time
	var after *uuid.UUID
	if cursor != "" {
		t, id, err := decodeNotificationCursor(string(cursor))
		if err != nil {
			return page, err
		}
		at, after = &t, &id
	}
	var rows []followRow
	if followers {
		rs, err := q(ctx).Followers(ctx, db.FollowersParams{BeforeAt: at, BeforeID: after, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
		if err != nil {
			return page, internalError(err)
		}
		for _, r := range rs {
			rows = append(rows, followRow{r.ID, r.Login, r.Kind, r.At})
		}
	} else {
		rs, err := q(ctx).Following(ctx, db.FollowingParams{BeforeAt: at, BeforeID: after, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
		if err != nil {
			return page, internalError(err)
		}
		for _, r := range rs {
			rows = append(rows, followRow{r.ID, r.Login, r.Kind, r.At})
		}
	}
	if len(rows) > lim {
		rows = rows[:lim]
		last := rows[len(rows)-1]
		page.NextCursor = encodeCursor(strconv.FormatInt(last.at.UnixMicro(), 10) + "|" + last.id.String())
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.id
	}
	who, err := refs(ctx, ids)
	if err != nil {
		return page, err
	}
	for _, r := range rows {
		page.Items = append(page.Items, api.Follow{User: refOf(who, &r.id), At: r.at})
	}
	return page, nil
}

func (s *Server) ListFollowing(ctx context.Context, req api.ListFollowingRequestObject) (api.ListFollowingResponseObject, error) {
	p, err := s.followPage(ctx, req.Params.Cursor, req.Params.Limit, false)
	if err != nil {
		return nil, err
	}
	return api.ListFollowing200JSONResponse(p), nil
}

func (s *Server) ListFollowers(ctx context.Context, req api.ListFollowersRequestObject) (api.ListFollowersResponseObject, error) {
	p, err := s.followPage(ctx, req.Params.Cursor, req.Params.Limit, true)
	if err != nil {
		return nil, err
	}
	return api.ListFollowers200JSONResponse(p), nil
}
