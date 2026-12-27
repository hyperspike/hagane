package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
	pullthrough "github.com/hyperspike/hagane/internal/upstream"
)

// The dependency proxy (00305, docs/design/dependency-proxy.md): an org's
// pull-through cache of other registries' images, at
// {org}/proxy/{alias}/{image} on the door. Manifests and tags are kept in
// Postgres, blobs in Storage under p/{upstream id}; everything is keyed by
// the upstream, so two never serve each other's images. Only the org's
// members, with packages:read, and its repos' jobs pull through.

const (
	// DefaultProxyQuota is what an org's cache may hold.
	DefaultProxyQuota = 50 << 30
	// DockerHub is Docker Hub's registry, the docker.io upstream's.
	DockerHub      = "https://registry-1.docker.io"
	dockerHubAlias = "docker.io"
	proxyFormat    = "oci"

	proxyManifestTimeout = 30 * time.Second
	proxyBlobTimeout     = time.Hour
)

// ProxyOptions configure the dependency proxy.
type ProxyOptions struct {
	// HTTP reaches upstreams: an egress client (internal/egress), which
	// refuses private addresses and follows no redirects. Without it,
	// nothing is fetched, and only what's cached is served.
	HTTP *http.Client
	// Insecure takes http upstreams too, for tests.
	Insecure bool
	// Quota is the bytes an org's cache may hold; DefaultProxyQuota by
	// default. Past it, pulls pass through uncached.
	Quota int64
	// DockerHub is where docker.io is: DockerHub by default, or a mirror.
	DockerHub *url.URL
}

// newProxy readies o's upstream client.
func newProxy(o *ProxyOptions) *pullthrough.Client {
	if o.Quota <= 0 {
		o.Quota = DefaultProxyQuota
	}
	if o.DockerHub == nil {
		o.DockerHub, _ = url.Parse(DockerHub)
	}
	if o.HTTP == nil {
		return nil
	}
	return &pullthrough.Client{HTTP: o.HTTP, Insecure: o.Insecure, Format: proxyFormat}
}

// proxyName is the alias and the upstream's image of a name that may be
// the proxy's: {org}/proxy/{alias}/{image}.
func proxyName(n packageName) (alias, image string, ok bool) {
	if n.repo != "proxy" {
		return "", "", false
	}
	alias, image, ok = strings.Cut(n.image, "/")
	if !ok || alias == "" || image == "" {
		return "", "", false
	}
	if alias == dockerHubAlias && !strings.Contains(image, "/") {
		image = "library/" + image // as Docker Hub has it
	}
	return alias, image, true
}

// imagePattern is an allowlist pattern: an image's name with * and ?.
var imagePattern = regexp.MustCompile(`^[a-z0-9._/*?-]{1,255}$`)

// imageAllowed says whether image matches one of patterns, or there are
// none. * is any characters, / included; ? is one.
func imageAllowed(patterns []string, image string) bool {
	if len(patterns) == 0 {
		return true
	}
	return slices.ContainsFunc(patterns, func(p string) bool { return glob(p, image) })
}

func glob(p, s string) bool {
	for len(p) > 0 {
		switch p[0] {
		case '*':
			for i := len(s); i >= 0; i-- {
				if glob(p[1:], s[i:]) {
					return true
				}
			}
			return false
		case '?':
			if s == "" {
				return false
			}
			p, s = p[1:], s[1:]
		default:
			if s == "" || s[0] != p[0] {
				return false
			}
			p, s = p[1:], s[1:]
		}
	}
	return s == ""
}

// proxyPull is a pull through an upstream.
type proxyPull struct {
	*registryRequest
	up    db.ProxyUpstreamRow
	alias string
	image string // the upstream's name
}

// storage is the upstream's name in Storage.
func (x *proxyPull) storage() string { return "p/" + x.up.ID.String() }

// proxy serves a request to a proxy's name; handled is false when it's an
// ordinary repo's.
func (q *registryRequest) proxy(kind string, read bool) (handled bool, err error) {
	alias, image, ok := proxyName(q.n)
	if !ok {
		return false, nil
	}
	x := &proxyPull{registryRequest: q, alias: alias, image: image}
	var p *Principal
	err = x.tx(func(ctx context.Context, qs *db.Queries, who *Principal) error {
		p = who
		var err error
		x.up, err = qs.ProxyUpstream(ctx, db.ProxyUpstreamParams{Org: q.n.owner, Alias: alias})
		return err
	})
	if err != nil {
		return true, err
	}
	switch x.up.Route {
	case "repo":
		return false, nil
	case "none":
		if p == nil {
			return true, signIn(q.r, q.n, actPull)
		}
		return true, errNoPackage
	case "scope":
		return true, registryErr(http.StatusForbidden, "DENIED", "You need packages:read to pull through the org's dependency proxy, and a token that carries it.")
	}
	if !q.c.has(q.n.full, actPull) {
		e := signIn(q.r, q.n, actPull).(*registryError)
		e.reason = "insufficient_scope"
		return true, e
	}
	switch {
	case !read:
		return true, registryErr(http.StatusMethodNotAllowed, "DENIED", "The dependency proxy is read-only: push to a repository instead.")
	case kind != "manifest" && kind != "blob":
		return true, registryErr(http.StatusNotFound, "UNSUPPORTED", "The dependency proxy serves manifests and blobs only.")
	case !imageAllowed(x.up.Images, image):
		return true, registryErr(http.StatusForbidden, "DENIED", "The org's owners don't let that image be pulled from "+alias+".")
	case kind == "manifest":
		return true, x.manifest()
	}
	return true, x.blob()
}

// tx runs f as the caller, who is looked up again: the cache's functions
// check them too.
func (x *proxyPull) tx(f func(ctx context.Context, qs *db.Queries, p *Principal) error) error {
	p, cred, ok, err := x.s.live(x.r.Context(), x.c)
	if err != nil {
		return err
	}
	if !ok {
		return signIn(x.r, x.n, actPull)
	}
	return x.s.callerTx(x.r, p, cred, func(ctx context.Context, qs *db.Queries) error { return f(ctx, qs, p) })
}

// remote is the upstream, its password opened.
func (x *proxyPull) remote(ctx context.Context) (pullthrough.Remote, error) {
	rm := pullthrough.Remote{ID: x.up.ID.String(), Username: x.up.Username}
	var err error
	if x.up.Url == "" {
		rm.URL = x.g.Proxy.DockerHub
	} else if rm.URL, err = url.Parse(x.up.Url); err != nil {
		return rm, err
	}
	if x.up.Password != "" {
		if rm.Password, err = x.s.seal.Open(ctx, x.up.Password, secrets.AAD("package_upstreams", "password", x.up.ID.String())); err != nil {
			return rm, fmt.Errorf("registry: opening the upstream's password: %w", err)
		}
	}
	return rm, nil
}

// ask makes a request of the upstream, below /v2/{image}.
func (x *proxyPull) ask(ctx context.Context, kind, method, path string, head http.Header) (*http.Response, error) {
	if x.g.up == nil {
		return nil, errors.New("registry: this forge reaches no upstreams")
	}
	rm, err := x.remote(ctx)
	if err != nil {
		return nil, err
	}
	return x.g.up.Do(ctx, rm, kind, method, "/v2/"+x.image+path, head, "repository:"+x.image+":pull")
}

// unreachable is what a client is told when the upstream fails it.
func (x *proxyPull) unreachable(err error, res *http.Response) error {
	why := "can't be reached"
	switch {
	case pullthrough.Refused(err):
		why = "is at an address this forge may not reach"
	case res != nil:
		why = "answered " + res.Status
	}
	if err != nil {
		slog.WarnContext(x.r.Context(), "registry: an upstream failed", "org", x.n.owner, "upstream", x.alias, "image", x.image, "err", err)
	}
	return registryErr(http.StatusServiceUnavailable, "UNAVAILABLE", "The upstream registry "+x.alias+" "+why+".")
}

// storing says whether a miss may be cached now: not while writes are
// refused, nor in the collection window.
func (x *proxyPull) storing() bool {
	if !x.s.acceptingWrites() {
		return false
	}
	until, err := x.s.CollectingUntil(x.r.Context())
	return err == nil && until.IsZero()
}

func (x *proxyPull) counted(kind, result string) { metrics.ProxyCache(proxyFormat, kind, result) }

// --- manifests ---

func manifestAccept() http.Header {
	return http.Header{"Accept": slices.Sorted(maps.Keys(manifestTypes))}
}

func (x *proxyPull) manifest() error {
	ref := x.ref
	byDigest := ociDigest.MatchString(ref)
	if !byDigest && !ociTag.MatchString(ref) {
		return errNoManifest
	}
	var cached *db.ProxyFindRow
	err := x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
		rows, err := qs.ProxyFind(ctx, db.ProxyFindParams{Upstream: x.up.ID, Image: x.image, Ref: ref, Now: x.s.now()})
		if len(rows) > 0 {
			cached = &rows[0]
		}
		return err
	})
	if err != nil {
		return err
	}
	if cached != nil && (byDigest || x.s.now().Sub(cached.CheckedAt) < time.Duration(x.up.TagTtl)*time.Second) {
		x.counted("manifest", "hit")
		return x.serveManifest(cached.Digest, cached.MediaType, cached.Body)
	}
	ctx, cancel := context.WithTimeout(x.r.Context(), proxyManifestTimeout)
	defer cancel()
	if cached != nil {
		// A tag past its TTL: HEAD, which Docker Hub doesn't count.
		res, err := x.ask(ctx, "manifest_head", http.MethodHead, "/manifests/"+ref, manifestAccept())
		if err == nil {
			_ = res.Body.Close()
		}
		switch {
		case err != nil || res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNotFound:
			_ = x.unreachable(err, res)
			x.counted("manifest", "stale")
			return x.serveManifest(cached.Digest, cached.MediaType, cached.Body)
		case res.StatusCode == http.StatusNotFound:
			if err := x.untag(ref); err != nil {
				return err
			}
			return errNoManifest
		case res.Header.Get("Docker-Content-Digest") == cached.Digest:
			err := x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
				return qs.ProxyChecked(ctx, db.ProxyCheckedParams{Upstream: x.up.ID, Image: x.image, Tag: ref, Now: x.s.now()})
			})
			if err != nil {
				return err
			}
			x.counted("manifest", "hit")
			return x.serveManifest(cached.Digest, cached.MediaType, cached.Body)
		}
	}
	res, err := x.ask(ctx, "manifest", http.MethodGet, "/manifests/"+ref, manifestAccept())
	if err != nil || res.StatusCode != http.StatusOK {
		if err == nil {
			_ = res.Body.Close()
		}
		if err == nil && res.StatusCode == http.StatusNotFound {
			if !byDigest && cached != nil {
				if err := x.untag(ref); err != nil {
					return err
				}
			}
			return errNoManifest
		}
		e := x.unreachable(err, res)
		if cached != nil {
			x.counted("manifest", "stale")
			return x.serveManifest(cached.Digest, cached.MediaType, cached.Body)
		}
		return e
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxManifest+1))
	if err != nil {
		return x.unreachable(err, nil)
	}
	if len(b) > maxManifest {
		return registryErr(http.StatusBadGateway, "MANIFEST_INVALID", "The upstream's manifest is over 4 MiB.")
	}
	sum := sha256.Sum256(b)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if byDigest && digest != ref {
		x.g.up.Count("manifest", "digest")
		slog.WarnContext(x.r.Context(), "registry: an upstream's manifest isn't its digest", "org", x.n.owner, "upstream", x.alias, "image", x.image,
			"asked", ref, "got", digest)
		return registryErr(http.StatusBadGateway, "DIGEST_INVALID", "The upstream's manifest doesn't match its digest.")
	}
	ct := res.Header.Get("Content-Type")
	m, err := readManifest(ct, b)
	if err != nil {
		return registryErr(http.StatusBadGateway, "MANIFEST_INVALID", "The upstream gave a manifest the proxy doesn't take.")
	}
	tag := ""
	if !byDigest {
		tag = ref
	}
	stored := false
	if x.s.acceptingWrites() {
		err = x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
			var err error
			stored, err = qs.ProxyPut(ctx, db.ProxyPutParams{Upstream: x.up.ID, Image: x.image, Digest: digest, MediaType: m.mediaType, Body: b,
				Tag: tag, Quota: x.g.Proxy.Quota, Now: x.s.now()})
			return err
		})
		if err != nil {
			return err
		}
	}
	x.counted("manifest", map[bool]string{true: "miss", false: "passthrough"}[stored])
	return x.serveManifest(digest, m.mediaType, b)
}

func (x *proxyPull) untag(tag string) error {
	return x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
		return qs.ProxyUntag(ctx, db.ProxyUntagParams{Upstream: x.up.ID, Image: x.image, Tag: tag})
	})
}

func (x *proxyPull) serveManifest(digest, mediaType string, body []byte) error {
	h := x.w.Header()
	h.Set("Content-Type", mediaType)
	h.Set("Docker-Content-Digest", digest)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if x.r.Method == http.MethodGet {
		// A log line, as a repo's pulls are (registry.md §7).
		slog.InfoContext(x.r.Context(), "registry: proxy pull", "org", x.n.owner, "upstream", x.alias, "image", x.image, "ref", x.ref, "digest", digest)
		_, _ = x.w.Write(body)
	} else {
		x.w.WriteHeader(http.StatusOK)
	}
	return nil
}

// --- blobs ---

func (x *proxyPull) blob() error {
	if !ociDigest.MatchString(x.ref) {
		return errNoBlob
	}
	size := int64(-1)
	err := x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
		var err error
		size, err = qs.ProxyBlob(ctx, db.ProxyBlobParams{Upstream: x.up.ID, Digest: x.ref, Now: x.s.now()})
		return err
	})
	if err != nil {
		return err
	}
	if size >= 0 {
		served, err := x.fromStorage()
		if served || err != nil {
			if served {
				x.counted("blob", "hit")
			}
			return err
		}
		// Storage lost it (its own collector ran): fetched again.
		slog.InfoContext(x.r.Context(), "registry: a cached blob is gone from storage; fetching it again", "upstream", x.up.ID, "digest", x.ref)
		err = x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
			return qs.ProxyForgetBlob(ctx, db.ProxyForgetBlobParams{Upstream: x.up.ID, Digest: x.ref})
		})
		if err != nil {
			return err
		}
	}
	if x.r.Method == http.MethodHead {
		return x.headUpstream()
	}
	store := x.storing()
	if store {
		if done, err := x.mount(); done || err != nil {
			return err
		}
	}
	return x.fetch(store)
}

// fromStorage passes the client's request on to Storage's blob; served is
// false when Storage hasn't got it.
func (x *proxyPull) fromStorage() (served bool, err error) {
	head := http.Header{}
	for _, k := range []string{"Range", "If-None-Match", "If-Range"} {
		if v := x.r.Header.Get(k); v != "" {
			head.Set(k, v)
		}
	}
	res, err := x.g.storageDo(x.r.Context(), x.r.Method, x.g.url("/v2/"+x.storage()+"/blobs/"+x.ref, nil), nil, -1, head,
		storageAccess(x.storage(), actPull))
	if err != nil {
		return false, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if loc := res.Header.Get("Location"); loc != "" {
		if u, err := url.Parse(loc); err != nil || u.Host == "" || u.Host == x.g.Storage.Host {
			return false, fmt.Errorf("registry: the storage registry's Location for a blob: %q", loc)
		}
	}
	h := x.w.Header()
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Docker-Content-Digest", "Etag", "Cache-Control", "Location"} {
		if v := res.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	x.w.WriteHeader(res.StatusCode)
	if x.r.Method == http.MethodGet {
		_, _ = io.Copy(x.w, res.Body)
	}
	return true, nil
}

// headUpstream answers a HEAD for a blob that isn't cached from the
// upstream, which keeps nothing.
func (x *proxyPull) headUpstream() error {
	ctx, cancel := context.WithTimeout(x.r.Context(), proxyManifestTimeout)
	defer cancel()
	res, err := x.ask(ctx, "blob_head", http.MethodHead, "/blobs/"+x.ref, nil)
	if err != nil {
		return x.unreachable(err, nil)
	}
	_ = res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return errNoBlob
	case res.StatusCode != http.StatusOK:
		return x.unreachable(nil, res)
	}
	h := x.w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Docker-Content-Digest", x.ref)
	if res.ContentLength >= 0 {
		h.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
	}
	x.w.WriteHeader(http.StatusOK)
	return nil
}

// mount takes a blob that another upstream's cache has, once this one's
// upstream has said, with a HEAD, that the image has it: otherwise a caller
// could name a digest only another org has, and get it.
func (x *proxyPull) mount() (done bool, err error) {
	var other db.ProxyBlobElsewhereRow
	err = x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
		var err error
		other, err = qs.ProxyBlobElsewhere(ctx, db.ProxyBlobElsewhereParams{Upstream: x.up.ID, Digest: x.ref})
		return err
	})
	if err != nil || other.UpstreamID == uuid.Nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(x.r.Context(), proxyManifestTimeout)
	defer cancel()
	res, err := x.ask(ctx, "blob_head", http.MethodHead, "/blobs/"+x.ref, nil)
	if err != nil {
		return false, nil // then fetching it will say
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return false, nil
	}
	from := "p/" + other.UpstreamID.String()
	stored := false
	err = x.leased(func() error {
		res, err := x.g.storageDo(x.r.Context(), http.MethodPost, x.g.url("/v2/"+x.storage()+"/blobs/uploads/", url.Values{"mount": {x.ref}, "from": {from}}),
			nil, 0, nil, storageAccess(x.storage(), actPush), storageAccess(from, actPull))
		if err != nil {
			return err
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusCreated {
			return nil // an upload began, which is left to lapse: fetch it
		}
		return x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
			var err error
			stored, err = qs.ProxyAddBlob(ctx, db.ProxyAddBlobParams{Upstream: x.up.ID, Digest: x.ref, Size: other.Size, Quota: x.g.Proxy.Quota, Now: x.s.now()})
			return err
		})
	})
	if err != nil || !stored {
		return false, err
	}
	served, err := x.fromStorage()
	if served {
		x.counted("blob", "miss")
	}
	return served, err
}

// leased runs f with a lease on the blob's digest, so the collector leaves
// its bytes in Storage until it's recorded (00229).
func (x *proxyPull) leased(f func() error) error {
	var ids []int64
	err := x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
		var err error
		ids, err = qs.ProxyLease(ctx, db.ProxyLeaseParams{Upstream: x.up.ID, Digests: []string{x.ref}, Now: x.s.now()})
		return err
	})
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(x.r.Context()), 10*time.Second)
		defer cancel()
		if err := x.s.store.Queries().PackageUnlease(ctx, db.PackageUnleaseParams{Ids: ids, Now: x.s.now()}); err != nil {
			slog.WarnContext(ctx, "registry: dropping a lease; it lapses in a day", "err", err)
		}
	}()
	return f()
}

// lenient writes until its first failure, and then pretends to: a client
// that goes away doesn't stop the cache filling, nor Storage failing the
// client's pull.
type lenient struct {
	w   io.Writer
	err error
}

func (l *lenient) Write(p []byte) (int, error) {
	if l.err == nil {
		_, l.err = l.w.Write(p)
	}
	return len(p), nil
}

// fetch streams the blob from the upstream to the client and, when store,
// into Storage at the same time, checking its digest as it goes. A blob
// that doesn't match is never recorded, and the client's answer is cut.
// The fetch goes on if the client goes away.
func (x *proxyPull) fetch(store bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(x.r.Context()), proxyBlobTimeout)
	defer cancel()
	res, err := x.ask(ctx, "blob", http.MethodGet, "/blobs/"+x.ref, nil)
	if err != nil {
		return x.unreachable(err, nil)
	}
	defer func() { _ = res.Body.Close() }()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return errNoBlob
	case res.StatusCode != http.StatusOK:
		return x.unreachable(nil, res)
	}
	if !store || res.ContentLength > x.g.Proxy.Quota {
		x.counted("blob", "passthrough")
		_, err := x.stream(res, nil)
		return err
	}
	var stored bool
	err = x.leased(func() error {
		up, err := x.g.storageDo(ctx, http.MethodPost, x.g.url("/v2/"+x.storage()+"/blobs/uploads/", nil), nil, 0, nil, storageAccess(x.storage(), actPush))
		if err != nil {
			return err
		}
		_ = up.Body.Close()
		loc, err := url.Parse(up.Header.Get("Location"))
		if up.StatusCode != http.StatusAccepted || err != nil {
			slog.WarnContext(ctx, "registry: the storage registry wouldn't start an upload for the proxy", "status", up.Status)
			x.counted("blob", "passthrough")
			_, err := x.stream(res, nil)
			return err
		}
		put := x.g.Storage.ResolveReference(loc)
		q := put.Query()
		q.Set("digest", x.ref)
		put.RawQuery = q.Encode()
		pr, pw := io.Pipe()
		answered := make(chan *http.Response, 1)
		go func() {
			ans, err := x.g.storageDo(ctx, http.MethodPut, put, pr, res.ContentLength, http.Header{"Content-Type": {"application/octet-stream"}},
				storageAccess(x.storage(), actPush))
			if err != nil {
				slog.WarnContext(ctx, "registry: storing a blob for the proxy", "err", err)
				ans = nil
			} else {
				_ = ans.Body.Close()
			}
			_ = pr.CloseWithError(errors.New("registry: the storage registry answered"))
			answered <- ans
		}()
		n, err := x.stream(res, pw)
		_ = pw.CloseWithError(err)
		put201 := <-answered
		if err != nil {
			return err
		}
		if put201 == nil || put201.StatusCode != http.StatusCreated {
			x.counted("blob", "passthrough")
			return nil
		}
		return x.tx(func(ctx context.Context, qs *db.Queries, _ *Principal) error {
			stored, err = qs.ProxyAddBlob(ctx, db.ProxyAddBlobParams{Upstream: x.up.ID, Digest: x.ref, Size: n, Quota: x.g.Proxy.Quota, Now: x.s.now()})
			return err
		})
	})
	if err != nil {
		if errors.Is(err, errDigest) {
			panic(http.ErrAbortHandler) // the client checks digests too; it mustn't take these bytes as whole
		}
		// The client has had its answer: only the log hears.
		slog.WarnContext(x.r.Context(), "registry: caching a blob", "upstream", x.up.ID, "digest", x.ref, "err", err)
		return nil
	}
	x.counted("blob", map[bool]string{true: "miss", false: "passthrough"}[stored])
	return nil
}

var errDigest = errors.New("registry: the upstream's blob doesn't match its digest")

// stream copies the upstream's blob to the client, and to also unless
// nil, checking its digest; n is its size.
func (x *proxyPull) stream(res *http.Response, also io.Writer) (n int64, err error) {
	h := x.w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Docker-Content-Digest", x.ref)
	if res.ContentLength >= 0 {
		h.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
	}
	x.w.WriteHeader(http.StatusOK)
	sum := sha256.New()
	client := &holdback{w: &lenient{w: x.w}}
	dst := []io.Writer{sum, client}
	if also != nil {
		dst = append(dst, &lenient{w: also})
	}
	n, err = io.Copy(io.MultiWriter(dst...), res.Body)
	if err == nil && !digestIs(sum, x.ref) {
		x.g.up.Count("blob", "digest")
		slog.WarnContext(x.r.Context(), "registry: an upstream's blob isn't its digest", "org", x.n.owner, "upstream", x.alias, "image", x.image, "digest", x.ref)
		err = errDigest
	}
	if err != nil && also == nil {
		panic(http.ErrAbortHandler)
	}
	if err == nil {
		client.flush()
	}
	return n, err
}

// holdback passes on each write once the next comes, so that the last
// isn't sent until the digest is checked: a blob that doesn't match never
// reaches the client whole.
type holdback struct {
	w       io.Writer
	pending []byte
}

func (h *holdback) Write(p []byte) (int, error) {
	if len(h.pending) > 0 {
		if _, err := h.w.Write(h.pending); err != nil {
			return 0, err
		}
	}
	h.pending = append(h.pending[:0], p...)
	return len(p), nil
}

func (h *holdback) flush() {
	if len(h.pending) > 0 {
		_, _ = h.w.Write(h.pending)
		h.pending = h.pending[:0]
	}
}

func digestIs(h hash.Hash, digest string) bool {
	return "sha256:"+hex.EncodeToString(h.Sum(nil)) == digest
}

// storageDo makes a request of Storage's at u, with a token for access.
func (g *registry) storageDo(ctx context.Context, method string, u *url.URL, body io.Reader, size int64, head http.Header, access ...registryAccess) (*http.Response, error) {
	tok, err := g.token(ctx, access...)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if head != nil {
		req.Header = head.Clone()
	}
	if size >= 0 && body != nil {
		req.ContentLength = size
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := g.Transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden || res.StatusCode >= 500 {
		_ = res.Body.Close()
		return nil, fmt.Errorf("registry: the storage registry answered %s %s with %s", method, u.Path, res.Status)
	}
	return res, nil
}
