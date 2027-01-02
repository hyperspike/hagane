package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/orgstorage"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	pullthrough "github.com/hyperspike/hagane/internal/upstream"
)

// The OCI registry (00122, docs/design/registry.md): the door at /v2/.
// Manifests, tags and referrers are Postgres's; a private registry (CNCF
// distribution) keeps the bytes, under names made from the repo's id. The
// door checks each request against Hagane's permissions and passes blobs
// on, with a token for the one internal name. It isn't in the OpenAPI
// spec: the protocol is OCI's.

const (
	// DefaultPackageQuota is what a repo's packages may take.
	DefaultPackageQuota = 50 << 30

	// RegistryIssuer and RegistryStorageAudience are the iss and aud of the
	// door's tokens, as the storage registry's configuration names them.
	RegistryIssuer          = "hagane-registry"
	RegistryStorageAudience = "distribution"
	registryStorageTTL      = time.Minute

	maxManifest     = 4 << 20
	maxAnnotations  = 512 << 10 // of a manifest's: referrers list them
	maxRegistryPage = 1000
)

// RegistryOptions configure the registry.
type RegistryOptions struct {
	// Storage is the private registry's URL.
	Storage *url.URL
	// Keys signs the door's tokens for Storage: an issuer of its own
	// (RegistryIssuer), whose keys nothing else trusts.
	Keys *issuer.Issuer
	// URL is where clients find the registry, when it isn't Hagane's own.
	URL *url.URL
	// Quota is the bytes a repo's packages may take; DefaultPackageQuota
	// by default.
	Quota int64
	// Transport reaches Storage; one of the registry's own by default.
	Transport http.RoundTripper
	// Window is how long a deleted manifest stays in Storage, so that a
	// database restored to before its deletion still finds it
	// (HAGANE_BACKUP_WINDOW; docs/design/backup-restore.md §4). Zero
	// deletes it when it's due.
	Window time.Duration
	// Bucket is distribution's own storage, its rootdirectory, for
	// collecting while it runs (R4): nil leaves the bytes to its
	// garbage-collect. It must list (blobstore.Lister).
	Bucket blobstore.Store
	// CollectGrace is how old a blob in Bucket must be before it's
	// collected: an hour when zero, none when negative. Leases are what
	// make it safe; the grace is a margin.
	CollectGrace time.Duration
	// Proxy is the dependency proxy's (registry_proxy.go).
	Proxy ProxyOptions
}

type registry struct {
	RegistryOptions
	proxy *httputil.ReverseProxy
	// up reaches the dependency proxy's upstreams; nil reaches none.
	up *pullthrough.Client
	// collecting is the collection window, as last read (retention.go).
	collecting collectionWindow
}

func newRegistry(s *Server, o RegistryOptions) *registry {
	if o.Quota <= 0 {
		o.Quota = DefaultPackageQuota
	}
	if o.Transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DisableCompression = true // a blob's bytes are its digest's
		t.MaxIdleConnsPerHost = 64
		o.Transport = t
	}
	g := &registry{RegistryOptions: o}
	g.up = newProxy(&g.Proxy)
	g.proxy = &httputil.ReverseProxy{
		Transport:     o.Transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			f := pr.In.Context().Value(forwardKey{}).(*forward)
			u := g.url(f.path, f.query)
			pr.Out.URL, pr.Out.Host = u, u.Host
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Set("Authorization", "Bearer "+f.token)
		},
		ModifyResponse: func(res *http.Response) error {
			f := res.Request.Context().Value(forwardKey{}).(*forward)
			if err := g.answered(res, f.name, f.storage); err != nil {
				return err
			}
			if f.then != nil {
				return f.then(res)
			}
			return nil
		},
		ErrorHandler: s.registryFail,
	}
	return g
}

// url is path's on Storage.
func (g *registry) url(path string, query url.Values) *url.URL {
	u := *g.Storage
	u.Path, u.RawPath, u.RawQuery = strings.TrimSuffix(u.Path, "/")+path, "", query.Encode()
	return &u
}

// answered checks and rewrites an answer of Storage's: its own names stay
// inside.
func (g *registry) answered(res *http.Response, n packageName, storage string) error {
	switch res.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		// It took the door's token for no good: its keys or its
		// configuration are wrong, not the client's credential.
		return fmt.Errorf("registry: the storage registry refused %s %s: %s", res.Request.Method, res.Request.URL.Path, res.Status)
	}
	res.Header.Del("Www-Authenticate")
	loc := res.Header.Get("Location")
	if loc == "" {
		return nil
	}
	u, err := url.Parse(loc)
	if err != nil {
		return fmt.Errorf("registry: the storage registry's Location: %w", err)
	}
	if u.Host != "" && u.Host != g.Storage.Host {
		return nil // a blob's presigned URL
	}
	rest, ok := strings.CutPrefix(u.Path, strings.TrimSuffix(g.Storage.Path, "/")+"/v2/"+storage+"/")
	if !ok {
		return fmt.Errorf("registry: the storage registry's Location is elsewhere: %s", u.Path)
	}
	res.Header.Set("Location", (&url.URL{Path: "/v2/" + n.full + "/" + rest, RawQuery: u.RawQuery}).String())
	return nil
}

// forward is a request to pass on to Storage.
type forward struct {
	name    packageName
	storage string
	path    string
	query   url.Values
	token   string
	// then sees the answer before the client does; an error of its own
	// takes the answer's place.
	then func(*http.Response) error
}

type forwardKey struct{}

// token is for what a request does on Storage, and no more.
func (g *registry) token(ctx context.Context, access ...registryAccess) (string, error) {
	tok, _, err := g.Keys.Sign(ctx, issuer.Token{Subject: "hagane", Audience: RegistryStorageAudience, TTL: registryStorageTTL,
		Claims: map[string]any{"access": access}})
	return tok, err
}

func storageAccess(name, act string) registryAccess {
	a := registryAccess{Type: "repository", Name: name, Actions: []string{actPull}}
	if act == actPush {
		a.Actions = append(a.Actions, actPush)
	}
	return a
}

// --- errors ---

// registryError is an answer in OCI's form.
type registryError struct {
	status    int
	code, msg string
	// challenge, on a 401, is the scope to ask a token for ("" for none)
	// and reason what was wrong with the one there was.
	scope, reason string
}

func (e *registryError) Error() string { return e.msg }

func registryErr(status int, code, msg string) error {
	return &registryError{status: status, code: code, msg: msg}
}

var (
	errNoPackage  = registryErr(http.StatusNotFound, "NAME_UNKNOWN", "No such repository.")
	errNoManifest = registryErr(http.StatusNotFound, "MANIFEST_UNKNOWN", "No such manifest.")
	errNoBlob     = registryErr(http.StatusNotFound, "BLOB_UNKNOWN", "No such blob.")
	errQuota      = registryErr(http.StatusForbidden, "DENIED", "The repository's packages have used up its quota.")
)

// signIn is the 401 that sends a client for a token.
func signIn(r *http.Request, n packageName, act string) error {
	e := &registryError{status: http.StatusUnauthorized, code: "UNAUTHORIZED", msg: "Sign in with a Hagane API token as the password."}
	if n.full != "" {
		e.scope = "repository:" + n.full + ":" + actPull
		if act == actPush {
			e.scope += "," + actPush
		}
	}
	if r.Header.Get("Authorization") != "" {
		e.reason = "invalid_token"
	}
	return e
}

func (s *Server) registryFail(w http.ResponseWriter, r *http.Request, err error) {
	var e *registryError
	if !errors.As(err, &e) {
		if r.Context().Err() == nil {
			slog.ErrorContext(r.Context(), "registry", "method", r.Method, "path", r.URL.Path, "err", err)
		}
		e = &registryError{status: http.StatusBadGateway, code: "UNKNOWN", msg: "The registry is unavailable."}
	}
	if e.status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "" {
		h := fmt.Sprintf(`Bearer realm="%s%s",service="%s"`, s.baseURL, RegistryTokenPath, registryAudience)
		if e.scope != "" {
			h += fmt.Sprintf(`,scope="%s"`, e.scope)
		}
		if e.reason != "" {
			h += fmt.Sprintf(`,error="%s"`, e.reason)
		}
		w.Header().Set("WWW-Authenticate", h)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(e.status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []any{map[string]string{"code": e.code, "message": e.msg}}})
}

// --- the door ---

// ServesRegistry says whether r is the registry's: /v2/ on its own host,
// or on any when it has none. It's to be asked before a ServeMux, which
// redirects paths it doesn't like.
func (s *Server) ServesRegistry(r *http.Request) bool {
	if s.registry == nil {
		return false
	}
	if u := s.registry.URL; u != nil && !strings.EqualFold(r.Host, u.Host) {
		return false
	}
	return r.URL.Path == "/v2" || strings.HasPrefix(r.URL.Path, "/v2/")
}

// Registry serves /v2/.
func (s *Server) Registry() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.registry == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
		if err := s.serveRegistry(w, r); err != nil {
			s.registryFail(w, r, err)
		}
	})
}

var (
	ociTag    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	ociDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	uploadID  = regexp.MustCompile(`^[A-Za-z0-9._=-]{1,255}$`)

	// The paths, each with the name and what's after it. A name may have
	// these words in it, so the last one counts.
	registryPaths = []struct {
		kind string
		re   *regexp.Regexp
	}{
		{"uploads", regexp.MustCompile(`^/v2/(.+)/blobs/uploads(?:/([^/]*))?$`)},
		{"blob", regexp.MustCompile(`^/v2/(.+)/blobs/([^/]+)$`)},
		{"manifest", regexp.MustCompile(`^/v2/(.+)/manifests/([^/]+)$`)},
		{"referrers", regexp.MustCompile(`^/v2/(.+)/referrers/([^/]+)$`)},
		{"tags", regexp.MustCompile(`^/v2/(.+)/tags/(list)$`)},
	}
)

func (s *Server) serveRegistry(w http.ResponseWriter, r *http.Request) error {
	if r.URL.Path == "/v2/" || r.URL.Path == "/v2" {
		c, ok := s.registryCaller(r)
		if ok {
			var err error
			if _, _, ok, err = s.live(r.Context(), c); err != nil {
				return err
			}
		}
		if !ok {
			return signIn(r, packageName{}, "")
		}
		w.Header().Set("Content-Type", "application/json")
		_, err := io.WriteString(w, "{}")
		return err
	}
	var kind, ref string
	var n packageName
	for _, p := range registryPaths {
		if m := p.re.FindStringSubmatch(r.URL.Path); m != nil {
			var ok bool
			if n, ok = parsePackageName(m[1]); !ok {
				return errNoPackage
			}
			kind, ref = p.kind, m[2]
			break
		}
	}
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if kind != "" && (!read || kind == "uploads") {
		if !s.acceptingWrites() {
			st := s.maintenanceState()
			w.Header().Set("Retry-After", retryAfterSeconds(st, s.now()))
			return &registryError{status: http.StatusServiceUnavailable, code: "DENIED", msg: st.Message()}
		}
		if err := s.refuseWhileCollecting(w, r); err != nil {
			return err
		}
	}
	q := registryRequest{s: s, g: s.registry, w: w, r: r, n: n, ref: ref}
	var ok bool
	q.c, ok = s.registryCaller(r)
	if kind != "" && !ok {
		act := actPull
		if !read || kind == "uploads" {
			act = actPush
		}
		return signIn(r, n, act)
	}
	if kind != "" {
		if handled, err := q.proxy(kind, read); handled {
			return err
		}
	}
	switch {
	case kind == "manifest" && read:
		return q.getManifest()
	case kind == "manifest" && r.Method == http.MethodPut:
		return q.putManifest()
	case kind == "blob" && read:
		return q.getBlob()
	case kind == "uploads" && r.Method == http.MethodPost && ref == "":
		return q.startUpload()
	case kind == "uploads" && ref != "" && r.Method == http.MethodPut:
		return q.finishUpload()
	case kind == "uploads" && ref != "" && (read || r.Method == http.MethodPatch || r.Method == http.MethodDelete):
		return q.upload()
	case kind == "tags" && read:
		return q.tags()
	case kind == "referrers" && read:
		return q.referrers()
	case kind == "":
		return registryErr(http.StatusNotFound, "UNSUPPORTED", "There's nothing there.")
	}
	return registryErr(http.StatusMethodNotAllowed, "UNSUPPORTED", "The registry doesn't do that.")
}

// registryRequest is a request about a package.
type registryRequest struct {
	s   *Server
	g   *registry
	w   http.ResponseWriter
	r   *http.Request
	c   registryCaller
	n   packageName
	ref string
	// full is the refusal when the org's storage, not the repo's quota,
	// leaves least room (mayPush).
	full error
}

// quotaErr is the refusal of a push past what's left.
func (q *registryRequest) quotaErr() error {
	if q.full != nil {
		return q.full
	}
	return errQuota
}

// orgRoom is what the repo's org has left, and the refusal past it; a huge
// room with none for no limit.
func (q *registryRequest) orgRoom(ctx context.Context, qs *db.Queries, repo uuid.UUID) (int64, error, error) {
	st, err := qs.RepoOrgStorageState(ctx, db.RepoOrgStorageStateParams{InstanceQuota: q.s.orgStorageQuota, Repo: repo})
	if err != nil || st.Quota <= 0 {
		return math.MaxInt64, nil, err
	}
	return st.Quota - st.Used, registryErr(http.StatusForbidden, "DENIED", orgstorage.Message(st.Used, st.Quota)), nil
}

// tx runs f in a transaction as the caller, once they may do act on the
// package. Everything's looked up now: the token only names a credential,
// and what it was asked for.
func (q *registryRequest) tx(act string, f func(ctx context.Context, qs *db.Queries, repo *repoRow) error) error {
	return q.txOn(q.n, act, f)
}

func (q *registryRequest) txOn(n packageName, act string, f func(ctx context.Context, qs *db.Queries, repo *repoRow) error) error {
	p, cred, ok, err := q.s.live(q.r.Context(), q.c)
	if err != nil {
		return err
	}
	if !ok {
		return signIn(q.r, n, act)
	}
	return q.s.callerTx(q.r, p, cred, func(ctx context.Context, qs *db.Queries) error {
		// A repo the caller can't see isn't there; no one is asked to
		// sign in.
		hidden := errNoPackage
		if p == nil {
			hidden = signIn(q.r, n, act)
		}
		a, err := qs.AuthorizeRepo(ctx, db.AuthorizeRepoParams{Owner: n.owner, Name: n.repo})
		if store.NotFound(err) || err == nil && a.Deleted {
			return hidden
		}
		if err != nil {
			return err
		}
		perm := packagesRead
		if act == actPush {
			perm = packagesWrite
		}
		if why := unmet(a, perm); why != "" {
			return registryErr(http.StatusForbidden, "DENIED", why)
		}
		has := slices.Contains(a.Effective, perm)
		if !has && (p == nil || !slices.Contains(a.Effective, "repo.metadata.read")) {
			return hidden
		}
		if !has {
			return registryErr(http.StatusForbidden, "DENIED", "You need "+perm+" in this repository, and a token that carries it.")
		}
		row, err := qs.GetRepo(ctx, a.RepoID)
		if err != nil {
			return err
		}
		repo := fromGetRepo(row)
		if act == actPush && repo.Archived {
			return registryErr(http.StatusForbidden, "DENIED", "The repository is archived.")
		}
		if !q.c.has(n.full, act) {
			e := signIn(q.r, n, act).(*registryError)
			e.reason = "insufficient_scope"
			return e
		}
		return f(context.WithValue(ctx, repoKey, repo), qs, repo)
	})
}

// leased runs f with a lease on digests, so the collector leaves their
// bytes in Storage until what f stores or names is recorded (R4, 00229).
// Every door takes them, whether or not this one collects.
func (q *registryRequest) leased(repoID string, digests []string, f func() error) error {
	var ids []int64
	err := q.tx(actPush, func(ctx context.Context, qs *db.Queries, _ *repoRow) error {
		var err error
		ids, err = qs.PackageLease(ctx, db.PackageLeaseParams{Repo: uuid.MustParse(repoID), Digests: digests, Now: q.s.now()})
		return err
	})
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(q.r.Context()), 10*time.Second)
		defer cancel()
		if err := q.s.store.Queries().PackageUnlease(ctx, db.PackageUnleaseParams{Ids: ids, Now: q.s.now()}); err != nil {
			slog.WarnContext(ctx, "registry: dropping a lease; it lapses in a day", "err", err)
		}
	}()
	return f()
}

// forward passes the request on to path below the package's name in
// Storage, with a token for act there and for also.
func (q *registryRequest) forward(repo, act, path string, query url.Values, then func(*http.Response) error, also ...registryAccess) error {
	name := q.n.storage(repo)
	tok, err := q.g.token(q.r.Context(), append(also, storageAccess(name, act))...)
	if err != nil {
		return err
	}
	f := &forward{name: q.n, storage: name, path: "/v2/" + name + path, query: query, token: tok, then: then}
	q.g.proxy.ServeHTTP(q.w, q.r.WithContext(context.WithValue(q.r.Context(), forwardKey{}, f)))
	return nil
}

// ask makes a request of the door's own to Storage.
func (q *registryRequest) ask(method, repo, act, path string, query url.Values, contentType string, body []byte) (*http.Response, error) {
	name := q.n.storage(repo)
	return q.g.ask(q.r.Context(), method, storageAccess(name, act), path, query, contentType, body)
}

// ask makes a request about access's name in Storage, with a token for it.
func (g *registry) ask(ctx context.Context, method string, access registryAccess, path string, query url.Values, contentType string, body []byte) (*http.Response, error) {
	head := http.Header{}
	if contentType != "" {
		head.Set("Content-Type", contentType)
	}
	tok, err := g.token(ctx, access)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, g.url("/v2/"+access.Name+path, query).String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = head
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := g.Transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden || res.StatusCode >= 500 {
		_ = res.Body.Close()
		return nil, fmt.Errorf("registry: the storage registry answered %s %s with %s", method, path, res.Status)
	}
	return res, nil
}

// --- pulling ---

func (q *registryRequest) getManifest() error {
	if !ociDigest.MatchString(q.ref) && !ociTag.MatchString(q.ref) {
		return errNoManifest
	}
	var digest, repoID string
	err := q.tx(actPull, func(ctx context.Context, qs *db.Queries, repo *repoRow) error {
		var err error
		repoID = repo.ID
		if digest, err = qs.PackageFind(ctx, db.PackageFindParams{Repo: uuid.MustParse(repo.ID), Image: q.n.image, Ref: q.ref}); err != nil {
			return err
		}
		if digest == "" {
			return errNoManifest
		}
		if q.r.Method == http.MethodGet {
			// Too many for the audit log, whose records are chained one by
			// one: a security signal (security-signals.md §2.1).
			q.s.signal(ctx, q.r, signals.RegistryPull, repo, map[string]any{"image": q.n.image, "ref": q.ref, "digest": digest})
		}
		return nil
	})
	if err != nil {
		return err
	}
	// The client gets the manifest it named, as it was pushed. Storage would
	// refuse one whose type isn't in Accept, though it's the only one there.
	q.r.Header["Accept"] = slices.Sorted(maps.Keys(manifestTypes))
	return q.forward(repoID, actPull, "/manifests/"+digest, nil, nil)
}

func (q *registryRequest) getBlob() error {
	if !ociDigest.MatchString(q.ref) {
		return errNoBlob
	}
	var repoID string
	err := q.tx(actPull, func(ctx context.Context, qs *db.Queries, repo *repoRow) error {
		repoID = repo.ID
		in := db.PackageBlobParams{Repo: uuid.MustParse(repo.ID), Digest: q.ref}
		if q.r.Method == http.MethodHead {
			since := q.s.now().Add(-time.Hour) // a pusher asks this, and then needn't send it
			in.FreedSince = &since
		}
		size, err := qs.PackageBlob(ctx, in)
		if err == nil && size < 0 {
			return errNoBlob
		}
		return err
	})
	if err != nil {
		return err
	}
	return q.forward(repoID, actPull, "/blobs/"+q.ref, nil, nil)
}

// page is a listing's n and last; more is what the next one is after.
func (q *registryRequest) page() (n int, last string, err error) {
	n, last = maxRegistryPage, q.r.URL.Query().Get("last")
	if v := q.r.URL.Query().Get("n"); v != "" {
		if n, err = strconv.Atoi(v); err != nil || n < 0 {
			return 0, "", registryErr(http.StatusBadRequest, "PAGINATION_NUMBER_INVALID", "n isn't a number of entries.")
		}
	}
	return min(n, maxRegistryPage), last, nil
}

func (q *registryRequest) next(path string, query url.Values) {
	u := url.URL{Path: "/v2/" + q.n.full + path, RawQuery: query.Encode()}
	q.w.Header().Set("Link", "<"+u.String()+`>; rel="next"`)
}

func (q *registryRequest) tags() error {
	n, last, err := q.page()
	if err != nil {
		return err
	}
	var tags []string
	err = q.tx(actPull, func(ctx context.Context, qs *db.Queries, repo *repoRow) error {
		rid := uuid.MustParse(repo.ID)
		if ok, err := qs.HasPackage(ctx, db.HasPackageParams{Repo: rid, Image: q.n.image}); err != nil {
			return err
		} else if !ok {
			return errNoPackage
		}
		var err error
		tags, err = qs.PackageTags(ctx, db.PackageTagsParams{Repo: rid, Image: q.n.image, After: last, Lim: int32(n) + 1}) // #nosec G115 -- page caps n at maxRegistryPage (1000)
		return err
	})
	if err != nil {
		return err
	}
	if len(tags) > n {
		if tags = tags[:n]; n > 0 {
			q.next("/tags/list", url.Values{"n": {strconv.Itoa(n)}, "last": {tags[n-1]}})
		}
	}
	return q.json("application/json", map[string]any{"name": q.n.full, "tags": tags})
}

const ociIndex = "application/vnd.oci.image.index.v1+json"

// referrers are the manifests whose subject is the one asked about:
// signatures, SBOMs, attestations. None is an empty list, not a 404.
func (q *registryRequest) referrers() error {
	if !ociDigest.MatchString(q.ref) {
		return registryErr(http.StatusBadRequest, "DIGEST_INVALID", "That isn't a sha256 digest.")
	}
	n, last, err := q.page()
	if err != nil {
		return err
	}
	n = max(n, 1)
	kind := q.r.URL.Query().Get("artifactType")
	type descriptor struct {
		MediaType    string          `json:"mediaType"`
		Digest       string          `json:"digest"`
		Size         int64           `json:"size"`
		ArtifactType string          `json:"artifactType,omitempty"`
		Annotations  json.RawMessage `json:"annotations,omitempty"`
	}
	out := []descriptor{}
	err = q.tx(actPull, func(ctx context.Context, qs *db.Queries, repo *repoRow) error {
		rows, err := qs.PackageReferrers(ctx, db.PackageReferrersParams{Repo: uuid.MustParse(repo.ID), Image: q.n.image, Subject: q.ref,
			ArtifactType: kind, After: last, Lim: int32(n)}) // #nosec G115 -- page caps n at maxRegistryPage (1000)
		if err != nil {
			return err
		}
		if len(rows) > 0 && rows[0].More {
			v := url.Values{"n": {strconv.Itoa(n)}, "last": {rows[len(rows)-1].Digest}}
			if kind != "" {
				v.Set("artifactType", kind)
			}
			q.next("/referrers/"+q.ref, v)
		}
		for _, x := range rows {
			d := descriptor{MediaType: x.MediaType, Digest: x.Digest, Size: x.Size, ArtifactType: x.ArtifactType}
			if string(x.Annotations) != "{}" {
				d.Annotations = x.Annotations
			}
			out = append(out, d)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if kind != "" {
		q.w.Header().Set("OCI-Filters-Applied", "artifactType")
	}
	return q.json(ociIndex, map[string]any{"schemaVersion": 2, "mediaType": ociIndex, "manifests": out})
}

func (q *registryRequest) json(contentType string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	q.w.Header().Set("Content-Type", contentType)
	q.w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	_, _ = q.w.Write(b)
	return nil
}

// --- pushing layers ---

// startUpload begins an upload, or mounts a layer another repo has, for
// who may pull it there. A mount that can't be is an upload, whatever the
// reason, so nobody learns what another repo has.
func (q *registryRequest) startUpload() error {
	repoID, left, err := q.mayPush()
	if err != nil {
		return err
	}
	if left <= 0 {
		return q.quotaErr()
	}
	in := q.r.URL.Query()
	digest := in.Get("mount")
	from, ok := parsePackageName(in.Get("from"))
	if !ok || !ociDigest.MatchString(digest) {
		return q.forward(repoID, actPush, "/blobs/uploads/", nil, nil)
	}
	size := int64(-1)
	var source string
	err = q.txOn(from, actPull, func(ctx context.Context, qs *db.Queries, repo *repoRow) error {
		var err error
		source = from.storage(repo.ID)
		size, err = qs.PackageBlob(ctx, db.PackageBlobParams{Repo: uuid.MustParse(repo.ID), Digest: digest})
		return err
	})
	var refused *registryError
	if err != nil && !errors.As(err, &refused) {
		return err
	}
	if err != nil || size < 0 {
		return q.forward(repoID, actPush, "/blobs/uploads/", nil, nil)
	}
	return q.leased(repoID, []string{digest}, func() error {
		return q.forward(repoID, actPush, "/blobs/uploads/", url.Values{"mount": {digest}, "from": {source}}, func(res *http.Response) error {
			if res.StatusCode != http.StatusCreated {
				return nil
			}
			return q.addBlob(digest, size)
		}, storageAccess(source, actPull))
	})
}

// uploadQuery is what of the client's query Storage gets: the state of the
// upload, which it signed for this one.
func (q *registryRequest) uploadQuery() (url.Values, error) {
	if !uploadID.MatchString(q.ref) {
		return nil, registryErr(http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "No such upload.")
	}
	return url.Values{"_state": q.r.URL.Query()["_state"]}, nil
}

// mayPush is the repo's id, and the bytes its quota has left.
func (q *registryRequest) mayPush() (repoID string, left int64, err error) {
	err = q.tx(actPush, func(ctx context.Context, qs *db.Queries, repo *repoRow) error {
		repoID = repo.ID
		used, err := qs.PackageBytes(ctx, uuid.MustParse(repo.ID))
		if err != nil {
			return err
		}
		left = q.g.Quota - used
		room, full, err := q.orgRoom(ctx, qs, uuid.MustParse(repo.ID))
		if room < left {
			left, q.full = room, full
		}
		return err
	})
	return repoID, left, err
}

// upload is a request about an upload under way: more of it, how far it
// is, or its end without a layer.
func (q *registryRequest) upload() error {
	query, err := q.uploadQuery()
	if err != nil {
		return err
	}
	repoID, left, err := q.mayPush()
	if err != nil {
		return err
	}
	switch q.r.Method {
	case http.MethodPatch:
		if _, _, err := q.receive(repoID, query, left); err != nil {
			return err
		}
	case http.MethodDelete:
		return q.forward(repoID, actPush, "/blobs/uploads/"+q.ref, query, nil,
			registryAccess{Type: "repository", Name: q.n.storage(repoID), Actions: []string{"delete"}})
	}
	return q.forward(repoID, actPush, "/blobs/uploads/"+q.ref, query, nil)
}

// receive readies the request's body to go on to Storage: with what the
// upload has already (before), it mustn't pass the quota.
func (q *registryRequest) receive(repoID string, query url.Values, left int64) (before int64, body *counted, err error) {
	res, err := q.ask(http.MethodGet, repoID, actPush, "/blobs/uploads/"+q.ref, query, "", nil)
	if err != nil {
		return 0, nil, err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return 0, nil, registryErr(http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "No such upload.")
	}
	if before, err = uploaded(res.Header.Get("Range")); err != nil {
		return 0, nil, err
	}
	left -= before
	if left < 0 || q.r.ContentLength > left {
		return 0, nil, q.quotaErr()
	}
	body = &counted{ReadCloser: q.r.Body, max: left}
	q.r.Body = body
	return before, body, nil
}

// counted counts a body's bytes, and fails past max.
type counted struct {
	io.ReadCloser
	max int64
	n   atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	if c.n.Add(int64(n)) > c.max {
		return 0, errQuota
	}
	return n, err
}

// finishUpload is the last request of an upload, which names its digest.
// Storage checks the bytes against it; the door records their number, for
// the quota: those there before, and those this request brings.
func (q *registryRequest) finishUpload() error {
	query, err := q.uploadQuery()
	if err != nil {
		return err
	}
	digest := q.r.URL.Query().Get("digest")
	if !ociDigest.MatchString(digest) {
		return registryErr(http.StatusBadRequest, "DIGEST_INVALID", "The digest must be a sha256 one.")
	}
	repoID, left, err := q.mayPush()
	if err != nil {
		return err
	}
	before, body, err := q.receive(repoID, query, left)
	if err != nil {
		return err
	}
	query.Set("digest", digest)
	return q.leased(repoID, []string{digest}, func() error {
		return q.forward(repoID, actPush, "/blobs/uploads/"+q.ref, query, func(res *http.Response) error {
			if res.StatusCode != http.StatusCreated {
				return nil
			}
			return q.addBlob(digest, before+body.n.Load())
		})
	})
}

// uploaded is the bytes an upload's Range (0-{last}) says are there. One
// byte and none look the same.
func uploaded(rng string) (int64, error) {
	last, ok := strings.CutPrefix(rng, "0-")
	n, err := strconv.ParseInt(last, 10, 64)
	if !ok || err != nil || n < 0 {
		return 0, fmt.Errorf("registry: the storage registry's Range %q", rng)
	}
	if n == 0 {
		return 0, nil
	}
	return n + 1, nil
}

// addBlob records a layer Storage now has. Until then the repo doesn't
// have it. The caller is checked again: an upload can take a while.
func (q *registryRequest) addBlob(digest string, size int64) error {
	return q.tx(actPush, func(ctx context.Context, qs *db.Queries, repo *repoRow) error {
		ok, err := qs.PackageAddBlob(ctx, db.PackageAddBlobParams{Repo: uuid.MustParse(repo.ID), Digest: digest, Size: size,
			Quota: q.g.Quota, Now: q.s.now()})
		if err == nil && !ok {
			return errQuota
		}
		return err
	})
}

// --- pushing a manifest ---

// manifestTypes are the media types taken, and whether each is an index.
var manifestTypes = map[string]bool{
	"application/vnd.oci.image.manifest.v1+json": false,
	ociIndex: true,
	"application/vnd.docker.distribution.manifest.v2+json":      false,
	"application/vnd.docker.distribution.manifest.list.v2+json": true,
}

// manifest is what the door reads of one.
type manifest struct {
	mediaType, artifactType, subject string
	annotations                      []byte
	layers, children                 []string
	platforms                        []string // the children's; "" for one that has none
}

func readManifest(contentType string, b []byte) (*manifest, error) {
	invalid := func(why string) error { return registryErr(http.StatusBadRequest, "MANIFEST_INVALID", why) }
	type descriptor struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
	}
	var in struct {
		MediaType    string       `json:"mediaType"`
		ArtifactType string       `json:"artifactType"`
		Config       *descriptor  `json:"config"`
		Layers       []descriptor `json:"layers"`
		Manifests    []struct {
			descriptor
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
				Variant      string `json:"variant"`
			} `json:"platform"`
		} `json:"manifests"`
		Subject     *descriptor       `json:"subject"`
		Annotations map[string]string `json:"annotations"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, invalid("The manifest isn't valid JSON: " + err.Error())
	}
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mt = in.MediaType
	}
	index, ok := manifestTypes[mt]
	if !ok {
		return nil, invalid("That media type isn't an image's, an artifact's or an index's: " + mt)
	}
	if in.MediaType != "" && in.MediaType != mt {
		return nil, invalid("The manifest's mediaType isn't its Content-Type.")
	}
	m := &manifest{mediaType: mt, artifactType: in.ArtifactType, layers: []string{}, children: []string{}, platforms: []string{}, annotations: []byte("{}")}
	if len(in.Annotations) > 0 {
		if m.annotations, err = json.Marshal(in.Annotations); err != nil {
			return nil, err
		}
		if len(m.annotations) > maxAnnotations {
			return nil, invalid("The manifest has over 512 KiB of annotations.")
		}
	}
	if index {
		if in.Config != nil || len(in.Layers) > 0 {
			return nil, invalid("An index has no layers.")
		}
		for _, d := range in.Manifests {
			m.children = append(m.children, d.Digest)
			name := ""
			if p := d.Platform; p.OS != "" && p.OS != "unknown" { // BuildKit's attestations are unknown/unknown
				name = strings.TrimSuffix(p.OS+"/"+p.Architecture+"/"+p.Variant, "/")
			}
			m.platforms = append(m.platforms, name)
		}
	} else {
		if in.Config == nil || len(in.Manifests) > 0 {
			return nil, invalid("A manifest has a config, and no manifests.")
		}
		if m.artifactType == "" {
			m.artifactType = in.Config.MediaType
		}
		m.layers = append(m.layers, in.Config.Digest)
		for _, d := range in.Layers {
			m.layers = append(m.layers, d.Digest)
		}
	}
	if in.Subject != nil {
		m.subject = in.Subject.Digest
		if !ociDigest.MatchString(m.subject) {
			return nil, invalid("The subject's digest isn't a sha256 one.")
		}
	}
	for _, d := range slices.Concat(m.layers, m.children) {
		if !ociDigest.MatchString(d) {
			return nil, invalid("A digest in the manifest isn't a sha256 one: " + d)
		}
	}
	// Postgres's text has no NUL.
	if strings.ContainsRune(m.artifactType, 0) || strings.ContainsRune(strings.Join(m.platforms, ""), 0) || bytes.Contains(m.annotations, []byte(`\u0000`)) {
		return nil, invalid("The manifest has a NUL character in it.")
	}
	return m, nil
}

func refusedPut(why string) error {
	switch why {
	case "":
		return nil
	case "quota":
		return errQuota
	case "agent":
		return registryErr(http.StatusForbidden, "DENIED", "An agent pushes by digest, or to tags that start with agent-. "+
			"Then ask for the tag you want with setPackageTag (PUT /repos/{owner}/{repo}/packages/tags/{tag}), which a person approves.")
	case "immutable":
		return registryErr(http.StatusForbidden, "DENIED", "The tag is immutable in this repository, and names another image.")
	case "blob":
		return registryErr(http.StatusBadRequest, "MANIFEST_BLOB_UNKNOWN", "The manifest names a layer that wasn't uploaded to this repository.")
	}
	return registryErr(http.StatusBadRequest, "MANIFEST_BLOB_UNKNOWN", "The index names a manifest that this package doesn't have.")
}

// putManifest is where a push becomes real: Storage takes the manifest
// first, and then it's recorded, with its tag, audit records and events,
// in one transaction. Between the two nobody sees it, and a retry works.
func (q *registryRequest) putManifest() error {
	b, err := io.ReadAll(http.MaxBytesReader(q.w, q.r.Body, maxManifest))
	if err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			return registryErr(http.StatusRequestEntityTooLarge, "MANIFEST_INVALID", "A manifest is at most 4 MiB.")
		}
		return err
	}
	sum := sha256.Sum256(b)
	digest, tag := "sha256:"+hex.EncodeToString(sum[:]), ""
	switch {
	case strings.Contains(q.ref, ":"):
		if q.ref != digest {
			return registryErr(http.StatusBadRequest, "DIGEST_INVALID", "The manifest's sha256 digest is "+digest+".")
		}
	case !ociTag.MatchString(q.ref):
		return registryErr(http.StatusBadRequest, "TAG_INVALID", "That can't be a tag.")
	default:
		tag = q.ref
	}
	m, err := readManifest(q.r.Header.Get("Content-Type"), b)
	if err != nil {
		return err
	}
	var repoID string
	err = q.tx(actPush, func(ctx context.Context, qs *db.Queries, repo *repoRow) error {
		repoID = repo.ID
		why, err := qs.PackageCheck(ctx, db.PackageCheckParams{Repo: uuid.MustParse(repo.ID), Image: q.n.image, Digest: digest,
			Size: int64(len(b)), Layers: m.layers, Children: m.children, Tag: tag, Quota: q.g.Quota, Now: q.s.now()})
		if err != nil {
			return err
		}
		if err := refusedPut(why); err != nil {
			return err
		}
		// A full org takes no new manifest, though its layers be there.
		room, full, err := q.orgRoom(ctx, qs, uuid.MustParse(repo.ID))
		if err == nil && room < int64(len(b)) {
			return full
		}
		return err
	})
	if err != nil {
		return err
	}
	// The manifest's bytes are a blob in Storage too: leased until it's
	// recorded, as a layer's are.
	var attestation int64
	return q.leased(repoID, []string{digest}, func() error {
		// Under a private tag, always: distribution's collector, told to
		// delete untagged manifests (-m), would take every layer (§8).
		res, err := q.ask(http.MethodPut, repoID, actPush, "/manifests/m-"+hex.EncodeToString(sum[:]), nil, m.mediaType, b)
		if err != nil {
			return err
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusCreated {
			why, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
			slog.WarnContext(q.r.Context(), "registry: a manifest the storage registry refused", "status", res.Status, "body", string(why))
			return registryErr(http.StatusBadRequest, "MANIFEST_INVALID", "The storage registry refused the manifest: a layer is missing from this package, or it's malformed.")
		}
		err = q.tx(actPush, func(ctx context.Context, qs *db.Queries, repo *repoRow) error {
			row, err := qs.PackagePut(ctx, db.PackagePutParams{Repo: uuid.MustParse(repo.ID), Image: q.n.image, Digest: digest, MediaType: m.mediaType,
				ArtifactType: m.artifactType, Subject: m.subject, Size: int64(len(b)), Annotations: m.annotations, Layers: m.layers,
				Children: m.children, Platforms: m.platforms, Tag: tag, Quota: q.g.Quota, Now: q.s.now()})
			if err != nil {
				return err
			}
			if err := refusedPut(row.Refused); err != nil {
				return err
			}
			pushed := func(event string, detail map[string]any) error {
				detail["package"] = map[string]any{"name": q.n.full, "image": q.n.image}
				detail["digest"] = digest
				emit(ctx, event, packagesRead, detail)
				return q.s.record(ctx, AuditRecord{Event: event, Operation: "registryPush", Resource: "repo:" + repo.ID, Detail: detail}, "")
			}
			if row.Published {
				d := map[string]any{"media_type": m.mediaType, "artifact_type": m.artifactType, "size": len(b)}
				if m.subject != "" {
					d["subject"] = m.subject
				}
				if err := pushed("package.published", d); err != nil {
					return err
				}
				// A job's or an agent's push gets provenance, signed
				// once this commits (attest.go).
				if attestation, err = q.s.attestPush(ctx, qs, repo.ID, q.n, digest); err != nil {
					return err
				}
			}
			if row.Tagged {
				d := map[string]any{"tag": tag}
				if row.Previous != "" {
					d["previous"] = row.Previous
				}
				if err := pushed("package.tagged", d); err != nil {
					return err
				}
			}
			// After the audit records: the audit lock, then the outbox's.
			return q.s.writeEvents(ctx, stateFrom(ctx).events)
		})
		if err != nil {
			return err
		}
		if attestation != 0 {
			// Signing never fails the push: the worker tries again.
			q.s.attestNow(q.r.Context(), attestation)
		}
		h := q.w.Header()
		h.Set("Location", "/v2/"+q.n.full+"/manifests/"+digest)
		h.Set("Docker-Content-Digest", digest)
		if m.subject != "" {
			h.Set("OCI-Subject", m.subject)
		}
		q.w.WriteHeader(http.StatusCreated)
		return nil
	})
}

// --- deleted packages ---

// RunPackageGarbage deletes from Storage the manifests that people deleted,
// or whose repo was purged, until ctx ends. Their bytes go when its collector next runs.
func (s *Server) RunPackageGarbage(ctx context.Context, every time.Duration) {
	if s.registry == nil {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := metrics.Run(ctx, "package_garbage", s.PackageGarbage); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "registry: deleting packages from the storage registry", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// PackageGarbage deletes what's due. One that fails is tried again later,
// after the rest.
func (s *Server) PackageGarbage(ctx context.Context) error {
	var failed error
	for {
		more, err := s.packageGarbage(ctx)
		if err != nil {
			failed = err
		}
		if !more {
			return failed
		}
	}
}

// packageGarbage deletes one manifest. Its row is locked until Storage has
// answered, so a push of the same one waits, and puts it there again.
func (s *Server) packageGarbage(ctx context.Context) (more bool, err error) {
	tx, qs, err := s.store.Tx(ctx, store.Caller{}, false)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Due times count from the deletion; one is deleted only once the
	// window has passed since it was due.
	cutoff := s.now().Add(-s.registry.Window)
	x, err := qs.PackageGarbageNext(ctx, cutoff)
	if store.NotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	name := packageName{image: x.Image}.storage(x.RepoID.String())
	why := func() error {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		res, err := s.registry.ask(ctx, http.MethodDelete, registryAccess{Type: "repository", Name: name, Actions: []string{"delete"}},
			"/manifests/"+x.Digest, nil, "", nil)
		if err != nil {
			return err
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusAccepted && res.StatusCode != http.StatusNotFound {
			return fmt.Errorf("registry: deleting %s from %s: %s", x.Digest, name, res.Status)
		}
		return nil
	}()
	if why != nil {
		err = qs.PackageGarbageLater(ctx, db.PackageGarbageLaterParams{Repo: x.RepoID, Image: x.Image, Digest: x.Digest, Due: cutoff.Add(10 * time.Minute)})
	} else {
		err = qs.PackageGarbageDone(ctx, db.PackageGarbageDoneParams{Repo: x.RepoID, Image: x.Image, Digest: x.Digest})
	}
	if err != nil {
		return false, errors.Join(why, err)
	}
	return true, errors.Join(why, tx.Commit(ctx))
}
