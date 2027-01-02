package server

import (
	"context"
	"strconv"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The Actions cache (S4 A9, 00071): jobs save and restore through the
// cache API (internal/actions/cache.go); people list and delete entries
// here. Deleting by key is how a poisoned entry is purged, at every ref.

func cacheOf(r db.ListActionsCachesRow) api.ActionsCache {
	return api.ActionsCache{Id: r.ID, Key: r.Key, Version: r.Version, Ref: r.Ref, Tier: api.ActionsCacheTier(r.Tier), Size: r.Size,
		CreatedAt: r.CreatedAt, LastAccessedAt: r.UsedAt}
}

func (s *Server) ListActionsCaches(ctx context.Context, req api.ListActionsCachesRequestObject) (api.ListActionsCachesResponseObject, error) {
	c, err := cursorOr(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	var before int64
	if c != "" {
		if before, err = strconv.ParseInt(c, 10, 64); err != nil || before < 1 {
			return nil, invalid("cursor", "not a cursor this list gave")
		}
	}
	n := limitOr(req.Params.Limit)
	rows, err := q(ctx).ListActionsCaches(ctx, db.ListActionsCachesParams{Repo: uuid.MustParse(s.repoFrom(ctx).ID), Before: before,
		KeyPrefix: req.Params.Key, Ref: req.Params.Ref, Lim: int32(n + 1)}) // #nosec G115 -- n is at most 100, the limit parameter's maximum
	if err != nil {
		return nil, internalError(err)
	}
	page := api.ActionsCachePage{Items: []api.ActionsCache{}}
	for i, r := range rows {
		if i == n {
			page.NextCursor = encodeCursor(strconv.FormatInt(rows[i-1].ID, 10))
			break
		}
		page.Items = append(page.Items, cacheOf(r))
	}
	return api.ListActionsCaches200JSONResponse(page), nil
}

// removeCaches deletes the repo's entries id's, or key's (at ref, unless
// it's ""), and audits what went.
func (s *Server) removeCaches(ctx context.Context, id *int64, key, ref string) ([]api.ActionsCache, error) {
	p := db.RemoveActionsCachesParams{Repo: uuid.MustParse(s.repoFrom(ctx).ID), ID: id}
	if id == nil {
		p.Key = &key
		if ref != "" {
			p.Ref = &ref
		}
	}
	rows, err := q(ctx).RemoveActionsCaches(ctx, p)
	if err != nil {
		return nil, internalError(err)
	}
	out := []api.ActionsCache{}
	ids := []int64{}
	for _, r := range rows {
		out = append(out, cacheOf(db.ListActionsCachesRow(r)))
		ids = append(ids, r.ID)
	}
	st := stateFrom(ctx)
	if id != nil {
		st.resource = "actions_cache:" + strconv.FormatInt(*id, 10)
	} else {
		st.resource = "actions_cache_key:" + key
	}
	st.detail = map[string]any{"ids": ids}
	if id == nil {
		st.detail["key"] = key
		if ref != "" {
			st.detail["ref"] = ref
		}
	}
	// Their chunks' blobs go through blob_garbage, once this commits.
	return out, nil
}

func (s *Server) DeleteActionsCache(ctx context.Context, req api.DeleteActionsCacheRequestObject) (api.DeleteActionsCacheResponseObject, error) {
	gone, err := s.removeCaches(ctx, &req.CacheId, "", "")
	if err != nil {
		return nil, err
	}
	if len(gone) == 0 {
		return nil, notFound()
	}
	return api.DeleteActionsCache204Response{}, nil
}

func (s *Server) DeleteActionsCachesByKey(ctx context.Context, req api.DeleteActionsCachesByKeyRequestObject) (api.DeleteActionsCachesByKeyResponseObject, error) {
	gone, err := s.removeCaches(ctx, nil, req.Params.Key, req.Params.Ref)
	if err != nil {
		return nil, err
	}
	return api.DeleteActionsCachesByKey200JSONResponse(api.ActionsCachePage{Items: gone}), nil
}
