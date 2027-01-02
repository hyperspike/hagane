package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
	pullthrough "github.com/hyperspike/hagane/internal/upstream"
)

// The dependency proxy's package upstreams (00336,
// docs/design/dependency-proxy.md §11): npm, PyPI and Maven. A read that
// the org's own registry of a format can't answer falls through to one of
// the org's upstreams of the format, which serves the name's document
// (npm's packument, PyPI's project page, Maven's maven-metadata.xml),
// cached for the upstream's TTL and rewritten to be fetched from here, and
// its files, each checked against the hash the document gave before a
// byte of it reaches the client, then kept in the blob store.
//
// Dependency confusion is closed in Postgres (hagane_pkg_is_local): a name
// the org has or had is never an upstream's, nor npm's @{org} scope, and
// every cache function checks it again. Only the org's members with
// packages:read and its repos' jobs pull through; nobody signed in never
// makes Hagane fetch anything.

const (
	npmjsAlias        = "npmjs.org"
	pypiAlias         = "pypi.org"
	mavenCentralAlias = "maven-central"

	// NpmJS, PyPI and MavenCentral are the public registries every org
	// has an upstream of, off until an owner turns it on.
	NpmJS        = "https://registry.npmjs.org"
	PyPI         = "https://pypi.org"
	MavenCentral = "https://repo.maven.apache.org/maven2"

	// maxProxyDoc is the largest document cached (proxy_pkg_docs' check).
	maxProxyDoc = 32 << 20
	// maxProxyFile is the largest file fetched.
	maxProxyFile = 2 << 30

	proxyDocTimeout  = 30 * time.Second
	proxyFileTimeout = time.Hour
)

// errNoUpstream is a read no upstream answers: none may, or it has no
// such name. Each format answers it as its own miss.
var errNoUpstream = errors.New("packages: no upstream has that")

// PackageProxyOptions configure the dependency proxy's package upstreams.
type PackageProxyOptions struct {
	// HTTP reaches upstreams: an egress client (internal/egress). Without
	// it, nothing is fetched, and only what's cached is served.
	HTTP *http.Client
	// Insecure takes http upstreams too, for tests.
	Insecure bool
	// Quota is the bytes an org's proxy cache may hold, images and
	// packages together: the registry's proxy quota, or DefaultProxyQuota.
	Quota int64
	// NpmJS, PyPI and MavenCentral are where npmjs.org, pypi.org and
	// maven-central are: the public registries by default, or mirrors.
	NpmJS, PyPI, MavenCentral *url.URL
}

// pkgProxy is the package upstreams' setup.
type pkgProxy struct {
	opts    PackageProxyOptions
	quota   int64
	clients map[string]*pullthrough.Client // by format; none without HTTP
}

func newPkgProxy(o PackageProxyOptions, reg *registry) pkgProxy {
	def := func(u **url.URL, s string) {
		if *u == nil {
			*u, _ = url.Parse(s)
		}
	}
	def(&o.NpmJS, NpmJS)
	def(&o.PyPI, PyPI)
	def(&o.MavenCentral, MavenCentral)
	p := pkgProxy{opts: o, quota: o.Quota, clients: map[string]*pullthrough.Client{}}
	if p.quota <= 0 && reg != nil {
		p.quota = reg.Proxy.Quota
	}
	if p.quota <= 0 {
		p.quota = DefaultProxyQuota
	}
	if o.HTTP != nil {
		for _, f := range []string{pkgNpm, pkgPypi, pkgMaven} {
			p.clients[f] = &pullthrough.Client{HTTP: o.HTTP, Insecure: o.Insecure, Format: f}
		}
	}
	return p
}

// nameAllowed says whether an upstream with these patterns may serve name:
// one of images matches it, or there are none, and none of blocked does.
func nameAllowed(images, blocked []string, name string) bool {
	return imageAllowed(images, name) && !slices.ContainsFunc(blocked, func(p string) bool { return glob(p, name) })
}

// pkgPull is a read, through one of the org's upstreams of a format, of a
// name the org's registry doesn't have.
type pkgPull struct {
	s      *Server
	r      *http.Request
	p      *Principal
	cred   *Credential
	org    string
	format string
	name   string // the format's own: npm's with its scope, PyPI's normalized, Maven's group:artifact
	up     db.PkgUpstreamRow
}

// pkgUpstream is the upstream that may serve name to the caller:
// errNoUpstream when none may (the name is the org's own, the caller may
// not pull through, or no upstream's patterns let it through), or a 403
// for a member whose credential lacks packages:read.
func (s *Server) pkgUpstream(r *http.Request, p *Principal, cred *Credential, org, format, name string) (*pkgPull, error) {
	if s.blobs == nil {
		return nil, errNoUpstream
	}
	x := &pkgPull{s: s, r: r, p: p, cred: cred, org: org, format: format, name: name}
	var rows []db.PkgUpstreamRow
	err := x.tx(func(ctx context.Context, qs *db.Queries) error {
		var err error
		rows, err = qs.PkgUpstream(ctx, db.PkgUpstreamParams{Org: org, Format: format, Name: name})
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errNoUpstream
	}
	switch rows[0].Route {
	case "ok":
	case "scope":
		return nil, npmErr(http.StatusForbidden, "You need packages:read to fetch through the org's upstreams, and a token that carries it.")
	default: // none, or local: the name is the org's, and never an upstream's
		return nil, errNoUpstream
	}
	for _, u := range rows {
		if nameAllowed(u.Images, u.Blocked, name) {
			x.up = u
			return x, nil
		}
	}
	return nil, errNoUpstream
}

func (x *pkgPull) tx(f func(ctx context.Context, qs *db.Queries) error) error {
	return x.s.callerTx(x.r, x.p, x.cred, f)
}

func (x *pkgPull) client() *pullthrough.Client { return x.s.pkgProxy.clients[x.format] }

func (x *pkgPull) counted(kind, result string) { metrics.ProxyCache(x.format, kind, result) }

// remote is the upstream, its password opened.
func (x *pkgPull) remote(ctx context.Context) (pullthrough.Remote, error) {
	rm := pullthrough.Remote{ID: x.up.ID.String(), Username: x.up.Username, Preemptive: true}
	if d := x.s.defaultUpstream(x.format, x.up.Alias); d != nil && x.up.Url == "" {
		rm.URL = d
	} else {
		u, err := url.Parse(x.up.Url)
		if err != nil {
			return rm, err
		}
		rm.URL = u
	}
	if x.up.Password != "" {
		var err error
		if rm.Password, err = x.s.seal.Open(ctx, x.up.Password, secrets.AAD("package_upstreams", "password", x.up.ID.String())); err != nil {
			return rm, fmt.Errorf("packages: opening the upstream's password: %w", err)
		}
	}
	return rm, nil
}

// below is the address of path below the upstream's, which rawPath
// spells as it's to be sent (npm's %2f in a scoped name).
func (x *pkgPull) below(ctx context.Context, path, rawPath string) (pullthrough.Remote, *url.URL, error) {
	rm, err := x.remote(ctx)
	if err != nil {
		return rm, nil, err
	}
	u := *rm.URL
	u.Path = strings.TrimSuffix(u.Path, "/") + path
	u.RawPath = strings.TrimSuffix(rm.URL.EscapedPath(), "/") + rawPath
	return rm, &u, nil
}

// unreachable is what a client is told when the upstream fails it.
func (x *pkgPull) unreachable(err error, res *http.Response) error {
	why := "can't be reached"
	switch {
	case pullthrough.Refused(err):
		why = "is at an address this forge may not reach"
	case res != nil:
		why = "answered " + res.Status
	}
	if err != nil || res != nil {
		slog.WarnContext(x.r.Context(), "packages: an upstream failed", "org", x.org, "format", x.format, "upstream", x.up.Alias, "name", x.name,
			"err", err, "status", statusOf(res))
	}
	return npmErr(http.StatusServiceUnavailable, "The upstream "+x.up.Alias+" "+why+".")
}

func statusOf(res *http.Response) int {
	if res == nil {
		return 0
	}
	return res.StatusCode
}

// proxyDoc is a document as the upstream gave it, read by its format.
type proxyDoc struct {
	body    []byte
	baseURL string // where it was fetched from
}

// docParser reads an upstream's document: what's kept of it, or an error
// when it isn't one.
type docParser func(body []byte, contentType string, base *url.URL) ([]byte, error)

// doc is the upstream's document of kind for the name: cached, while its
// TTL lasts; re-checked with a conditional GET after it, and served stale
// when the upstream fails; fetched when there's none. errNoUpstream when
// the upstream has no such name.
func (x *pkgPull) doc(kind, path, rawPath, accept string, parse docParser) (proxyDoc, error) {
	var cached *db.ProxyDocRow
	err := x.tx(func(ctx context.Context, qs *db.Queries) error {
		rows, err := qs.ProxyDoc(ctx, db.ProxyDocParams{Upstream: x.up.ID, Name: x.name, Kind: kind, Now: x.s.now()})
		if len(rows) > 0 {
			cached = &rows[0]
		}
		return err
	})
	if err != nil {
		return proxyDoc{}, err
	}
	ttl := time.Duration(x.up.TagTtl) * time.Second
	if cached != nil && x.s.now().Sub(cached.CheckedAt) < ttl {
		x.counted("metadata", "hit")
		return proxyDoc{body: cached.Body, baseURL: cached.BaseUrl}, nil
	}
	stale := func(err error, res *http.Response) (proxyDoc, error) {
		e := x.unreachable(err, res)
		if cached == nil {
			return proxyDoc{}, e
		}
		x.counted("metadata", "stale")
		return proxyDoc{body: cached.Body, baseURL: cached.BaseUrl}, nil
	}
	c := x.client()
	if c == nil {
		return stale(errors.New("this forge reaches no upstreams"), nil)
	}
	ctx, cancel := context.WithTimeout(x.r.Context(), proxyDocTimeout)
	defer cancel()
	rm, u, err := x.below(ctx, path, rawPath)
	if err != nil {
		return proxyDoc{}, err
	}
	head := http.Header{}
	if accept != "" {
		head.Set("Accept", accept)
	}
	kindLabel := "metadata"
	if cached != nil {
		// Past its TTL: a conditional GET, which an upstream answers with
		// a 304 and no body when nothing changed.
		kindLabel = "metadata_check"
		if cached.Etag != "" {
			head.Set("If-None-Match", cached.Etag)
		}
		if cached.LastModified != "" {
			head.Set("If-Modified-Since", cached.LastModified)
		}
	}
	res, err := c.DoURL(ctx, rm, kindLabel, http.MethodGet, u, head, "")
	if err != nil {
		return stale(err, nil)
	}
	defer func() { _ = res.Body.Close() }()
	switch {
	case res.StatusCode == http.StatusNotModified && cached != nil:
		if err := x.tx(func(ctx context.Context, qs *db.Queries) error {
			return qs.ProxyDocChecked(ctx, db.ProxyDocCheckedParams{Upstream: x.up.ID, Name: x.name, Kind: kind, Now: x.s.now()})
		}); err != nil {
			return proxyDoc{}, err
		}
		x.counted("metadata", "hit")
		return proxyDoc{body: cached.Body, baseURL: cached.BaseUrl}, nil
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
		// Gone upstream, so gone here: its documents are dropped.
		if cached != nil && x.s.acceptingWrites() {
			if err := x.tx(func(ctx context.Context, qs *db.Queries) error {
				return qs.ProxyDropDoc(ctx, db.ProxyDropDocParams{Upstream: x.up.ID, Name: x.name})
			}); err != nil {
				return proxyDoc{}, err
			}
		}
		return proxyDoc{}, errNoUpstream
	case res.StatusCode != http.StatusOK:
		return stale(nil, res)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxProxyDoc+1))
	if err != nil {
		return stale(err, nil)
	}
	if len(b) > maxProxyDoc {
		return proxyDoc{}, npmErr(http.StatusBadGateway, "The upstream's document of that is over 32 MiB.")
	}
	base := u
	if res.Request != nil && res.Request.URL != nil {
		base = res.Request.URL
	}
	kept, err := parse(b, res.Header.Get("Content-Type"), base)
	if err != nil {
		slog.WarnContext(x.r.Context(), "packages: an upstream's document isn't one", "org", x.org, "format", x.format, "upstream", x.up.Alias,
			"name", x.name, "err", err)
		return proxyDoc{}, npmErr(http.StatusBadGateway, "The upstream "+x.up.Alias+" gave a document the proxy can't read.")
	}
	if len(kept) > maxProxyDoc {
		return proxyDoc{}, npmErr(http.StatusBadGateway, "The upstream's document of that is over 32 MiB.")
	}
	stored := false
	if x.s.acceptingWrites() {
		err = x.tx(func(ctx context.Context, qs *db.Queries) error {
			var err error
			stored, err = qs.ProxyPutDoc(ctx, db.ProxyPutDocParams{Upstream: x.up.ID, Name: x.name, Kind: kind, Body: kept,
				Etag: trimTo(res.Header.Get("ETag"), 1024), LastModified: trimTo(res.Header.Get("Last-Modified"), 128),
				BaseUrl: trimTo(base.String(), 4096), Quota: x.s.pkgProxy.quota, Now: x.s.now()})
			return err
		})
		if err != nil {
			return proxyDoc{}, err
		}
	}
	x.counted("metadata", map[bool]string{true: "miss", false: "passthrough"}[stored])
	return proxyDoc{body: kept, baseURL: base.String()}, nil
}

func trimTo(s string, n int) string {
	if len(s) > n {
		return ""
	}
	return s
}

// fileSource is where a file is fetched from, and the hashes the upstream
// gave for it, hex: at least one, or it isn't fetched.
type fileSource struct {
	url                    *url.URL
	sha1, sha256, sha512   string
	contentType            string
}

// proxied is a file served through an upstream: cached, or just fetched
// and spooled.
type proxied struct {
	size                      int64
	sha1, md5, sha256, sha512 string
	cached                    io.ReadCloser // the blob store's bytes, when it's cached
	spool                     *pkgFile      // the fetched bytes, when they aren't
	contentType               string
}

// open is the file's bytes; drop closes them.
func (f *proxied) open() (io.ReadCloser, error) {
	if f.spool != nil {
		return os.Open(f.spool.path) // #nosec G703 -- the spool's path is the name os.CreateTemp gave pkgSpool
	}
	body := f.cached
	f.cached = nil
	return body, nil
}

func (f *proxied) drop() {
	if f == nil {
		return
	}
	if f.cached != nil {
		_ = f.cached.Close()
	}
	f.spool.drop()
}

// file is the upstream's filename of the name: from the cache, or fetched
// from where locate says, its hash checked, and cached. A file is
// immutable once fetched: it's never fetched again while it's cached.
func (x *pkgPull) file(filename string, locate func() (fileSource, error)) (*proxied, error) {
	var cached *db.ProxyPkgFileRow
	err := x.tx(func(ctx context.Context, qs *db.Queries) error {
		rows, err := qs.ProxyPkgFile(ctx, db.ProxyPkgFileParams{Upstream: x.up.ID, Name: x.name, Filename: filename, Now: x.s.now()})
		if len(rows) > 0 {
			cached = &rows[0]
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if cached != nil {
		body, err := x.s.blobs.Get(context.WithoutCancel(x.r.Context()), cached.BlobKey)
		if err == nil {
			x.counted("file", "hit")
			return &proxied{size: cached.Size, sha1: cached.Sha1, md5: cached.Md5, sha256: cached.Sha256, sha512: cached.Sha512, cached: body}, nil
		}
		if !errors.Is(err, blobstore.ErrNotFound) {
			return nil, err
		}
		// The blob store lost it: fetched again.
		slog.WarnContext(x.r.Context(), "packages: a cached upstream file is gone from the blob store; fetching it again", "upstream", x.up.ID,
			"name", x.name, "file", filename)
		if err := x.tx(func(ctx context.Context, qs *db.Queries) error {
			return qs.ProxyForgetFile(ctx, db.ProxyForgetFileParams{Upstream: x.up.ID, Name: x.name, Filename: filename})
		}); err != nil {
			return nil, err
		}
	}
	src, err := locate()
	if err != nil {
		return nil, err
	}
	if src.sha1 == "" && src.sha256 == "" && src.sha512 == "" {
		slog.WarnContext(x.r.Context(), "packages: an upstream gives no hash for a file", "upstream", x.up.Alias, "name", x.name, "file", filename)
		return nil, npmErr(http.StatusBadGateway, "The upstream "+x.up.Alias+" gives no hash for that file, so the proxy doesn't serve it.")
	}
	c := x.client()
	if c == nil {
		return nil, x.unreachable(errors.New("this forge reaches no upstreams"), nil)
	}
	// The fetch carries on if the client goes away, so the cache fills.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(x.r.Context()), proxyFileTimeout)
	defer cancel()
	rm, err := x.remote(ctx)
	if err != nil {
		return nil, err
	}
	res, err := c.DoURL(ctx, rm, "file", http.MethodGet, src.url, nil, "")
	if err != nil {
		return nil, x.unreachable(err, nil)
	}
	defer func() { _ = res.Body.Close() }()
	switch {
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
		return nil, errNoUpstream
	case res.StatusCode != http.StatusOK:
		return nil, x.unreachable(nil, res)
	}
	spool, ok, err := pkgSpool(res.Body, maxProxyFile)
	if err != nil {
		return nil, x.unreachable(err, nil)
	}
	if !ok {
		return nil, npmErr(http.StatusBadGateway, "The upstream's file is over 2 GiB.")
	}
	if src.sha512 != "" && src.sha512 != spool.sha512 || src.sha256 != "" && src.sha256 != spool.sha256 || src.sha1 != "" && src.sha1 != spool.sha1 {
		spool.drop()
		c.Count("file", "digest")
		slog.WarnContext(x.r.Context(), "packages: an upstream's file doesn't match its hash", "org", x.org, "format", x.format, "upstream", x.up.Alias,
			"name", x.name, "file", filename, "sha256", spool.sha256)
		return nil, npmErr(http.StatusBadGateway, "The upstream "+x.up.Alias+"'s file doesn't match the hash it gave for it, so it isn't served.")
	}
	f := &proxied{size: spool.size, sha1: spool.sha1, md5: spool.md5, sha256: spool.sha256, sha512: spool.sha512, spool: spool, contentType: src.contentType}
	x.counted("file", x.keep(filename, spool))
	return f, nil
}

// keep caches a fetched file, unless writes are refused or the org's
// quota is used up; it says how it went, for the metrics.
func (x *pkgPull) keep(filename string, spool *pkgFile) string {
	if !x.s.acceptingWrites() {
		return "passthrough"
	}
	ctx := context.WithoutCancel(x.r.Context())
	fh, err := os.Open(spool.path)
	if err != nil {
		return "passthrough"
	}
	defer func() { _ = fh.Close() }()
	key := "proxy/" + x.format + "/" + x.up.ID.String() + "/" + uuid.NewString()
	if err := x.s.blobs.Put(ctx, key, fh, spool.size); err != nil {
		slog.WarnContext(ctx, "packages: caching an upstream's file", "key", key, "err", err)
		return "passthrough"
	}
	var result string
	err = x.tx(func(ctx context.Context, qs *db.Queries) error {
		var err error
		result, err = qs.ProxyPutFile(ctx, db.ProxyPutFileParams{Upstream: x.up.ID, Name: x.name, Filename: filename, Key: key, Size: spool.size,
			Sha1: spool.sha1, Md5: spool.md5, Sha256: spool.sha256, Sha512: spool.sha512, Quota: x.s.pkgProxy.quota, Now: x.s.now()})
		return err
	})
	if err != nil || result != "ok" {
		if err != nil {
			slog.WarnContext(ctx, "packages: recording an upstream's file", "key", key, "err", err)
		}
		if derr := x.s.blobs.Delete(ctx, key); derr != nil {
			slog.WarnContext(ctx, "packages: an uncached upstream file's blob", "key", key, "err", derr)
		}
		if result == "exists" {
			return "miss"
		}
		return "passthrough"
	}
	return "miss"
}

// serveFile answers with a file fetched through an upstream, as the
// formats' own files are answered.
func (x *pkgPull) serveFile(w http.ResponseWriter, f *proxied, filename, contentType string) error {
	defer f.drop()
	etag := `"` + f.sha256 + `"`
	h := w.Header()
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	h.Set("ETag", etag)
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("Content-Disposition", "attachment; filename="+fmt.Sprintf("%q", filename))
	h.Set("X-Checksum-Sha1", f.sha1)
	if etagMatches(x.r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	h.Set("Content-Length", fmt.Sprint(f.size))
	if x.r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return nil
	}
	body, err := f.open()
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	// A log line, as the image proxy's pulls are.
	slog.InfoContext(x.r.Context(), "packages: proxy pull", "org", x.org, "format", x.format, "upstream", x.up.Alias, "name", x.name,
		"file", filename, "sha256", f.sha256)
	_, err = io.Copy(w, body)
	return err
}

// ExpireProxyPackages deletes package documents and files no one has read
// through an upstream for its cache_days; their bytes then go as deleted
// packages' do.
func (s *Server) ExpireProxyPackages(ctx context.Context) error {
	n, err := s.store.Queries().ProxyPkgExpire(ctx, s.now())
	if err == nil && n.Docs+n.Files > 0 {
		slog.InfoContext(ctx, "packages: the dependency proxy's cache expired", "documents", n.Docs, "files", n.Files)
	}
	return err
}
