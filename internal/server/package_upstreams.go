package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The dependency proxy's upstreams, for an org's owners (00305,
// docs/design/dependency-proxy.md §3): listPackageUpstreams,
// setPackageUpstream, deletePackageUpstream. A password is sealed bound to
// its row and never shown; changing the host forgets it.

var upstreamAlias = regexp.MustCompile(`^` + ociComponent + `$`)

const (
	defaultTagTTL    = 600
	defaultCacheDays = 30
)

// upstreamsOf is the org's upstreams, Docker Hub's default among them.
func (s *Server) upstreamsOf(ctx context.Context, oid uuid.UUID, org string) (api.PackageUpstreamList, []db.PackageUpstreamsRow, error) {
	rows, err := q(ctx).PackageUpstreams(ctx, db.PackageUpstreamsParams{Org: oid, Format: proxyFormat})
	if err != nil {
		return api.PackageUpstreamList{}, nil, internalError(err)
	}
	out := api.PackageUpstreamList{Upstreams: []api.PackageUpstream{}, Quota: s.registry.Proxy.Quota}
	host := s.baseURL
	if s.registry.URL != nil {
		host = s.registry.URL.String()
	}
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	for _, r := range rows {
		u := api.PackageUpstream{Alias: r.Alias, Format: api.PackageUpstreamFormat(proxyFormat), Url: r.Url, Enabled: r.Enabled, Username: r.Username,
			HasPassword: r.HasPassword, Images: r.Images, TagTtlSeconds: int(r.TagTtl), CacheDays: int(r.CacheDays), Used: r.Used,
			Address: strings.ToLower(host + "/" + org + "/proxy/" + r.Alias)}
		if r.Alias == dockerHubAlias {
			u.Url = s.registry.Proxy.DockerHub.String()
		}
		if r.ID != uuid.Nil {
			u.CreatedAt, u.UpdatedAt = r.CreatedAt, r.UpdatedAt
		}
		out.Used += r.Used
		out.Upstreams = append(out.Upstreams, u)
	}
	return out, rows, nil
}

func (s *Server) noRegistry() error {
	return problem(http.StatusNotFound, "not_found", "This forge has no registry, so no dependency proxy.")
}

// ListPackageUpstreams is the listPackageUpstreams operation.
func (s *Server) ListPackageUpstreams(ctx context.Context, req api.ListPackageUpstreamsRequestObject) (api.ListPackageUpstreamsResponseObject, error) {
	if s.registry == nil {
		return nil, s.noRegistry()
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, _, err := s.upstreamsOf(ctx, oid, req.Org)
	if err != nil {
		return nil, err
	}
	return api.ListPackageUpstreams200JSONResponse(out), nil
}

// SetPackageUpstream is the setPackageUpstream operation.
func (s *Server) SetPackageUpstream(ctx context.Context, req api.SetPackageUpstreamRequestObject) (api.SetPackageUpstreamResponseObject, error) {
	if s.registry == nil {
		return nil, s.noRegistry()
	}
	b := req.Body
	alias := req.Alias
	if !upstreamAlias.MatchString(alias) || len(alias) > 64 {
		return nil, problem(http.StatusBadRequest, "invalid_request", "An upstream's alias is a lower-case OCI name component, such as ghcr.io, of up to 64 characters.")
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	_, rows, err := s.upstreamsOf(ctx, oid, req.Org)
	if err != nil {
		return nil, err
	}
	var was *db.PackageUpstreamsRow
	for i := range rows {
		if rows[i].Alias == alias && rows[i].ID != uuid.Nil {
			was = &rows[i]
		}
	}
	addr := ""
	if alias == dockerHubAlias {
		if b.Url != "" && strings.TrimSuffix(b.Url, "/") != s.registry.Proxy.DockerHub.String() {
			return nil, problem(http.StatusBadRequest, "invalid_request", "Docker Hub's address is fixed. Give another registry an alias of its own.")
		}
	} else {
		if b.Url == "" {
			return nil, problem(http.StatusBadRequest, "invalid_request", "Give the registry's address, as https://host.")
		}
		u, err := checkUpstreamURL(b.Url, s.registry.Proxy.Insecure)
		if err != nil {
			return nil, problem(http.StatusBadRequest, "invalid_request", err.Error())
		}
		addr = u.String()
	}
	for _, p := range b.Images {
		if !imagePattern.MatchString(p) {
			return nil, problem(http.StatusBadRequest, "invalid_request", "An image pattern is a lower-case image name, with * for any characters and ? for one.")
		}
	}
	ttl := defaultTagTTL
	if b.TagTtlSeconds != nil {
		ttl = *b.TagTtlSeconds
	}
	days := b.CacheDays
	if days == 0 {
		days = defaultCacheDays
	}
	if ttl < 0 || ttl > 604800 || days < 1 || days > 3650 || len(b.Images) > 50 || len(b.Username) > 255 {
		return nil, problem(http.StatusBadRequest, "invalid_request", "A tag TTL is at most a week, an entry is kept 1 to 3650 days, and there are at most 50 patterns.")
	}
	id := uuid.New()
	if was != nil {
		id = was.ID
	}
	// The password: kept, removed, or sealed to this row. A new host
	// forgets it, so it can't be sent somewhere else.
	keep, password, said := true, (*string)(nil), "none"
	if was != nil && was.HasPassword {
		said = "kept"
	}
	switch {
	case b.Password != nil && *b.Password != "":
		if _, ok := s.seal.(secrets.None); ok {
			return nil, problem(http.StatusServiceUnavailable, "not_configured", "This forge has no secret store, so it can't hold an upstream's password.")
		}
		sealed, err := s.seal.Seal(ctx, *b.Password, secrets.AAD("package_upstreams", "password", id.String()))
		if err != nil {
			return nil, internalError(err)
		}
		keep, password, said = false, &sealed, "set"
	case b.Password != nil, said == "kept" && hostOf(was.Url) != hostOf(addr):
		keep = false
		if said == "kept" {
			said = "removed"
		}
	}
	images := b.Images
	if images == nil {
		images = []string{}
	}
	got, err := q(ctx).SetPackageUpstream(ctx, db.SetPackageUpstreamParams{Org: oid, ID: id, Format: proxyFormat, Alias: alias, Url: addr,
		Enabled: b.Enabled, Username: b.Username, Password: password, KeepPassword: keep, Images: images, TagTtl: int32(ttl), CacheDays: int32(days),
		Now: s.now()})
	switch {
	case store.IsUniqueViolation(err, "package_upstreams_proxy_repo"):
		return nil, problem(http.StatusConflict, "proxy_repo", "The org has a repository named proxy, which is the dependency proxy's name. Rename it first.")
	case store.IsCode(err, "40001"), store.IsUniqueViolation(err, ""):
		return nil, problem(http.StatusConflict, "conflict", "The upstream changed meanwhile. Try again.")
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusNotFound, "not_found", "No such org.")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "org:" + oid.String()
	st.detail = map[string]any{"alias": alias, "upstream": json.RawMessage(got.Became), "was": json.RawMessage(got.Was), "password": said}
	out, _, err := s.upstreamsOf(ctx, oid, req.Org)
	if err != nil {
		return nil, err
	}
	for _, u := range out.Upstreams {
		if u.Alias == alias {
			return api.SetPackageUpstream200JSONResponse(u), nil
		}
	}
	return nil, internalError(errors.New("package upstreams: the one just set isn't listed"))
}

// DeletePackageUpstream is the deletePackageUpstream operation.
func (s *Server) DeletePackageUpstream(ctx context.Context, req api.DeletePackageUpstreamRequestObject) (api.DeletePackageUpstreamResponseObject, error) {
	if s.registry == nil {
		return nil, s.noRegistry()
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	was, err := q(ctx).DeletePackageUpstream(ctx, db.DeletePackageUpstreamParams{Org: oid, Format: proxyFormat, Alias: req.Alias})
	switch {
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusNotFound, "not_found", "No such org.")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "org:" + oid.String()
	st.detail = map[string]any{"alias": req.Alias, "was": json.RawMessage(was)}
	return api.DeletePackageUpstream204Response{}, nil
}

// checkUpstreamURL is an upstream's address as given: https (or http, for
// tests), a host, and no credentials or query in it.
func checkUpstreamURL(raw string, insecure bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, errBadUpstream
	}
	if u.Scheme != "https" && !(insecure && u.Scheme == "http") {
		return nil, errBadUpstream
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

var errBadUpstream = problem(http.StatusBadRequest, "invalid_request", "Give the registry's address as https://host[/path], with no credentials in it.")

// hostOf is an address's host, lower case; "" for Docker Hub's.
func hostOf(addr string) string {
	u, err := url.Parse(addr)
	if err != nil {
		return addr
	}
	return strings.ToLower(u.Host)
}
