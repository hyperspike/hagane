package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The dependency proxy's upstreams, for an org's owners (00332,
// docs/design/dependency-proxy.md §3): listPackageUpstreams,
// setPackageUpstream, deletePackageUpstream. A password is sealed bound to
// its row and never shown; changing the host forgets it.

var (
	upstreamAlias = regexp.MustCompile(`^` + ociComponent + `$`)
	// packagePattern is a package upstream's allowlist or blocklist
	// pattern: a name with * and ?. npm's have @ and /, Maven's :.
	packagePattern = regexp.MustCompile(`^[A-Za-z0-9._/*?@:-]{1,255}$`)
)

const (
	defaultTagTTL    = 600
	defaultCacheDays = 30
)

// upstreamFormats is the formats this forge proxies: images with a
// registry, packages with a blob store for their files; only want, when
// it's given.
func (s *Server) upstreamFormats(want api.PackageUpstreamFormat) []string {
	var out []string
	for _, f := range []string{proxyFormat, pkgNpm, pkgPypi, pkgMaven} {
		if want != "" && string(want) != f {
			continue
		}
		if f == proxyFormat && s.registry != nil || f != proxyFormat && s.blobs != nil {
			out = append(out, f)
		}
	}
	return out
}

// upstreamFormat is the format a request names, oci when it names none,
// once this forge proxies it.
func (s *Server) upstreamFormat(f api.PackageUpstreamFormat) (string, error) {
	if f == "" {
		f = api.PackageUpstreamFormatOci
	}
	if !f.Valid() {
		return "", problem(http.StatusBadRequest, "invalid_request", "An upstream's format is oci, npm, pypi or maven.")
	}
	if len(s.upstreamFormats(f)) == 0 {
		return "", s.noRegistry()
	}
	return string(f), nil
}

// proxyQuota is the bytes an org's proxy cache may hold, images and
// packages together.
func (s *Server) proxyQuota() int64 {
	if s.registry != nil {
		return s.registry.Proxy.Quota
	}
	return s.pkgProxy.quota
}

// upstreamsOf is the org's upstreams of formats, the public registries'
// defaults among them.
func (s *Server) upstreamsOf(ctx context.Context, oid uuid.UUID, org string, formats []string) (api.PackageUpstreamList, map[string][]db.PackageUpstreamsRow, error) {
	out := api.PackageUpstreamList{Upstreams: []api.PackageUpstream{}, Quota: s.proxyQuota()}
	all := map[string][]db.PackageUpstreamsRow{}
	for _, f := range formats {
		rows, err := q(ctx).PackageUpstreams(ctx, db.PackageUpstreamsParams{Org: oid, Format: f})
		if err != nil {
			return out, nil, internalError(err)
		}
		all[f] = rows
		for _, r := range rows {
			u := api.PackageUpstream{Alias: r.Alias, Format: api.PackageUpstreamFormat(f), Url: r.Url, Enabled: r.Enabled, Username: r.Username,
				HasPassword: r.HasPassword, Images: r.Images, Blocked: r.Blocked, TagTtlSeconds: int(r.TagTtl), CacheDays: int(r.CacheDays), Used: r.Used,
				Address: s.upstreamAddress(f, org, r.Alias)}
			if d := s.defaultUpstream(f, r.Alias); d != nil {
				u.Url = d.String()
			}
			if r.ID != uuid.Nil {
				u.CreatedAt, u.UpdatedAt = r.CreatedAt, r.UpdatedAt
			}
			out.Used += r.Used
			out.Upstreams = append(out.Upstreams, u)
		}
	}
	return out, all, nil
}

// upstreamAddress is where clients pull through an upstream: an image
// proxy's name, or the org's registry of the format, which its upstreams
// serve behind.
func (s *Server) upstreamAddress(format, org, alias string) string {
	if format != proxyFormat {
		return s.baseURL + PackagesPrefix + url.PathEscape(org) + "/" + format + "/"
	}
	host := s.baseURL
	if s.registry.URL != nil {
		host = s.registry.URL.String()
	}
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	return strings.ToLower(host + "/" + org + "/proxy/" + alias)
}

// defaultUpstream is the fixed address of a public registry's alias in
// format; nil for any other.
func (s *Server) defaultUpstream(format, alias string) *url.URL {
	switch {
	case format == proxyFormat && alias == dockerHubAlias:
		return s.registry.Proxy.DockerHub
	case format == pkgNpm && alias == npmjsAlias:
		return s.pkgProxy.opts.NpmJS
	case format == pkgPypi && alias == pypiAlias:
		return s.pkgProxy.opts.PyPI
	case format == pkgMaven && alias == mavenCentralAlias:
		return s.pkgProxy.opts.MavenCentral
	}
	return nil
}

func (s *Server) noRegistry() error {
	return problem(http.StatusNotFound, "not_found", "This forge has no registry for that, so no dependency proxy.")
}

// ListPackageUpstreams is the listPackageUpstreams operation.
func (s *Server) ListPackageUpstreams(ctx context.Context, req api.ListPackageUpstreamsRequestObject) (api.ListPackageUpstreamsResponseObject, error) {
	if req.Params.Format != "" && !req.Params.Format.Valid() {
		return nil, problem(http.StatusBadRequest, "invalid_request", "An upstream's format is oci, npm, pypi or maven.")
	}
	formats := s.upstreamFormats(req.Params.Format)
	if len(formats) == 0 && req.Params.Format == "" {
		return nil, s.noRegistry()
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, _, err := s.upstreamsOf(ctx, oid, req.Org, formats)
	if err != nil {
		return nil, err
	}
	return api.ListPackageUpstreams200JSONResponse(out), nil
}

// SetPackageUpstream is the setPackageUpstream operation.
func (s *Server) SetPackageUpstream(ctx context.Context, req api.SetPackageUpstreamRequestObject) (api.SetPackageUpstreamResponseObject, error) {
	format, err := s.upstreamFormat(req.Params.Format)
	if err != nil {
		return nil, err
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
	_, all, err := s.upstreamsOf(ctx, oid, req.Org, []string{format})
	if err != nil {
		return nil, err
	}
	rows := all[format]
	var was *db.PackageUpstreamsRow
	for i := range rows {
		if rows[i].Alias == alias && rows[i].ID != uuid.Nil {
			was = &rows[i]
		}
	}
	addr := ""
	if d := s.defaultUpstream(format, alias); d != nil {
		if b.Url != "" && strings.TrimSuffix(b.Url, "/") != d.String() {
			return nil, problem(http.StatusBadRequest, "invalid_request", alias+"'s address is fixed. Give another registry an alias of its own.")
		}
	} else {
		if b.Url == "" {
			return nil, problem(http.StatusBadRequest, "invalid_request", "Give the registry's address, as https://host.")
		}
		insecure := s.pkgProxy.opts.Insecure
		if format == proxyFormat {
			insecure = s.registry.Proxy.Insecure
		}
		u, err := checkUpstreamURL(b.Url, insecure)
		if err != nil {
			return nil, problem(http.StatusBadRequest, "invalid_request", err.Error())
		}
		if format == pkgPypi {
			u.Path = strings.TrimSuffix(u.Path, "/simple")
		}
		addr = u.String()
	}
	for _, p := range append(slices.Clone(b.Images), b.Blocked...) {
		if format == proxyFormat && !imagePattern.MatchString(p) {
			return nil, problem(http.StatusBadRequest, "invalid_request", "An image pattern is a lower-case image name, with * for any characters and ? for one.")
		}
		if !packagePattern.MatchString(p) {
			return nil, problem(http.StatusBadRequest, "invalid_request", "A name pattern is a package's name, with * for any characters and ? for one.")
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
	if ttl < 0 || ttl > 604800 || days < 1 || days > 3650 || len(b.Images) > 50 || len(b.Blocked) > 50 || len(b.Username) > 255 {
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
	images, blocked := b.Images, b.Blocked
	if images == nil {
		images = []string{}
	}
	if blocked == nil {
		blocked = []string{}
	}
	got, err := q(ctx).SetPackageUpstream(ctx, db.SetPackageUpstreamParams{Org: oid, ID: id, Format: format, Alias: alias, Url: addr,
		Enabled: b.Enabled, Username: b.Username, Password: password, KeepPassword: keep, Images: images, Blocked: blocked, TagTtl: int32(ttl),
		CacheDays: int32(days), Now: s.now()})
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
	st.detail = map[string]any{"alias": alias, "format": format, "upstream": json.RawMessage(got.Became), "was": json.RawMessage(got.Was), "password": said}
	out, _, err := s.upstreamsOf(ctx, oid, req.Org, []string{format})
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
	format, err := s.upstreamFormat(req.Params.Format)
	if err != nil {
		return nil, err
	}
	oid, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	was, err := q(ctx).DeletePackageUpstream(ctx, db.DeletePackageUpstreamParams{Org: oid, Format: format, Alias: req.Alias})
	switch {
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusNotFound, "not_found", "No such org.")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "org:" + oid.String()
	st.detail = map[string]any{"alias": req.Alias, "format": format, "was": json.RawMessage(was)}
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
