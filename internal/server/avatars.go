package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/avatar"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// An avatar's URL carries its hash (v), so it is cached for good and a new
// picture is a new URL. The surface (/api/ui or /api/v1) is the caller's.
func userAvatarURL(ctx context.Context, login, hash string) string {
	if hash == "" {
		return ""
	}
	return mountFrom(ctx) + "/users/" + url.PathEscape(login) + "/avatar?v=" + hash
}

func orgAvatarURL(ctx context.Context, org, hash string) string {
	if hash == "" {
		return ""
	}
	return mountFrom(ctx) + "/orgs/" + url.PathEscape(org) + "/avatar?v=" + hash
}

func processAvatar(body interface{ Read([]byte) (int, error) }) ([]byte, string, error) {
	img, hash, err := avatar.Process(body)
	switch {
	case errors.Is(err, avatar.ErrTooLarge):
		return nil, "", problem(http.StatusBadRequest, "image_too_large", "The image is over 5 MiB or 8192 pixels on a side.")
	case errors.Is(err, avatar.ErrInvalid):
		return nil, "", problem(http.StatusBadRequest, "invalid_image", "Send a PNG, JPEG, GIF or WebP at least 16 pixels on a side.")
	case err != nil:
		return nil, "", internalError(err)
	}
	return img, hash, nil
}

// avatarCache: a URL with the picture's hash never changes. A user's is
// private, since who may see it depends on who asks; an org's is public.
func avatarCache(v, hash string, public bool) string {
	scope := "private"
	if public {
		scope = "public"
	}
	if v == hash {
		return scope + ", max-age=31536000, immutable"
	}
	return scope + ", no-cache"
}

func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		if t = strings.TrimSpace(t); t == etag || t == "*" {
			return true
		}
	}
	return false
}

func (s *Server) SetAuthenticatedUserAvatar(ctx context.Context, req api.SetAuthenticatedUserAvatarRequestObject) (api.SetAuthenticatedUserAvatarResponseObject, error) {
	img, hash, err := processAvatar(req.Body)
	if err != nil {
		return nil, err
	}
	if err := q(ctx).SetPrincipalAvatar(ctx, db.SetPrincipalAvatarParams{Hash: hash, Image: img}); err != nil {
		return nil, internalError(err)
	}
	return api.SetAuthenticatedUserAvatar200JSONResponse{AvatarUrl: userAvatarURL(ctx, principalFrom(ctx).Login, hash)}, nil
}

func (s *Server) DeleteAuthenticatedUserAvatar(ctx context.Context, _ api.DeleteAuthenticatedUserAvatarRequestObject) (api.DeleteAuthenticatedUserAvatarResponseObject, error) {
	if err := q(ctx).DeletePrincipalAvatar(ctx); err != nil {
		return nil, internalError(err)
	}
	return api.DeleteAuthenticatedUserAvatar204Response{}, nil
}

func (s *Server) GetUserAvatar(ctx context.Context, req api.GetUserAvatarRequestObject) (api.GetUserAvatarResponseObject, error) {
	if strings.HasPrefix(strings.ToLower(req.Login), "deleted-") {
		return nil, notFound()
	}
	a, err := q(ctx).GetPrincipalAvatar(ctx, req.Login)
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	etag := `"` + a.Hash + `"`
	if etagMatches(req.Params.IfNoneMatch, etag) {
		return api.GetUserAvatar304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, nil
	}
	return avatarImage{body: a.Image, etag: etag, cache: avatarCache(req.Params.V, a.Hash, false)}, nil
}

func (s *Server) SetOrganizationAvatar(ctx context.Context, req api.SetOrganizationAvatarRequestObject) (api.SetOrganizationAvatarResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	img, hash, err := processAvatar(req.Body)
	if err != nil {
		return nil, err
	}
	if err := q(ctx).SetOrgAvatar(ctx, db.SetOrgAvatarParams{Hash: hash, Image: img, OrgID: a.OrgID}); err != nil {
		return nil, internalError(err)
	}
	return api.SetOrganizationAvatar200JSONResponse{AvatarUrl: orgAvatarURL(ctx, req.Org, hash)}, nil
}

func (s *Server) DeleteOrganizationAvatar(ctx context.Context, req api.DeleteOrganizationAvatarRequestObject) (api.DeleteOrganizationAvatarResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	if err := q(ctx).DeleteOrgAvatar(ctx, a.OrgID); err != nil {
		return nil, internalError(err)
	}
	return api.DeleteOrganizationAvatar204Response{}, nil
}

func (s *Server) GetOrganizationAvatar(ctx context.Context, req api.GetOrganizationAvatarRequestObject) (api.GetOrganizationAvatarResponseObject, error) {
	o, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	a, err := q(ctx).GetOrgAvatar(ctx, o.OrgID)
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	etag := `"` + a.Hash + `"`
	if etagMatches(req.Params.IfNoneMatch, etag) {
		return api.GetOrganizationAvatar304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, nil
	}
	return avatarImage{body: a.Image, etag: etag, cache: avatarCache(req.Params.V, a.Hash, true)}, nil
}

// avatarImage serves a stored PNG, which the server encoded itself, with
// the headers that keep any image inert: no sniffing, and a sandbox should
// it be opened as a page.
type avatarImage struct {
	body        []byte
	etag, cache string
}

func (a avatarImage) write(w http.ResponseWriter) error {
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("ETag", a.etag)
	w.Header().Set("Cache-Control", a.cache)
	w.WriteHeader(http.StatusOK)
	_, err := bytes.NewReader(a.body).WriteTo(w)
	return err
}

func (a avatarImage) VisitGetUserAvatarResponse(w http.ResponseWriter) error { return a.write(w) }
func (a avatarImage) VisitGetOrganizationAvatarResponse(w http.ResponseWriter) error {
	return a.write(w)
}
