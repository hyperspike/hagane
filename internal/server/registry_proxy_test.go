package server_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
)

// fakeUpstream is a registry the proxy pulls through: the OCI distribution
// API's pulls, with bearer-token auth as Docker Hub has it (a 401 naming a
// realm, which gives a token for a scope), and blobs redirected to a CDN
// that takes no credentials. Tests never reach the internet.
type fakeUpstream struct {
	t   *testing.T
	ts  *httptest.Server
	cdn *httptest.Server
	// user and pass, when set, are what the realm wants.
	user, pass string
	// realm, when set, is where the challenge sends clients for a token.
	realm string
	// blobAt, when set, is where blobs are redirected instead of the CDN.
	blobAt string

	mu        sync.Mutex
	down      bool
	tags      map[string]string          // image:tag → digest
	manifests map[string]string          // digest → body
	blobs     map[string]string          // digest → bytes
	hits      map[string]int             // "GET manifest image:ref", "HEAD blob digest", "token", "cdn digest"
	auth      map[string]map[string]bool // where → the Authorization headers it saw
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	f := &fakeUpstream{t: t, tags: map[string]string{}, manifests: map[string]string{}, blobs: map[string]string{}, hits: map[string]int{},
		auth: map[string]map[string]bool{}}
	f.cdn = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := strings.TrimPrefix(r.URL.Path, "/")
		f.mu.Lock()
		f.hits["cdn "+d]++
		f.saw("cdn", r.Header.Get("Authorization"))
		b, ok := f.blobs[d]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		_, _ = w.Write([]byte(b))
	}))
	t.Cleanup(f.cdn.Close)
	f.ts = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakeUpstream) saw(where, auth string) {
	if f.auth[where] == nil {
		f.auth[where] = map[string]bool{}
	}
	f.auth[where][auth] = true
}

func (f *fakeUpstream) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[key]
}

func (f *fakeUpstream) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

// image puts an image of config and one layer at image:tag, and gives its
// manifest.
func (f *fakeUpstream) image(image, tag, layer string) string {
	m := imageOf("{}", layer)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blobs[digestOf("{}")] = "{}"
	f.blobs[digestOf(layer)] = layer
	f.manifests[digestOf(m)] = m
	f.tags[image+":"+tag] = digestOf(m)
	return m
}

func (f *fakeUpstream) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == "/token" {
		f.hits["token"]++
		f.saw("token", r.Header.Get("Authorization"))
		if f.user != "" {
			if u, p, ok := r.BasicAuth(); !ok || u != f.user || p != f.pass {
				http.Error(w, "who?", http.StatusUnauthorized)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok:" + r.URL.Query().Get("scope"), "expires_in": 300})
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/v2/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var image, kind, ref string
	for _, k := range []string{"/manifests/", "/blobs/"} {
		if i := strings.LastIndex(rest, k); i > 0 {
			image, kind, ref = rest[:i], strings.Trim(k, "/"), rest[i+len(k):]
			break
		}
	}
	scope := "repository:" + image + ":pull"
	f.saw("registry", r.Header.Get("Authorization"))
	if r.Header.Get("Authorization") != "Bearer tok:"+scope {
		realm := f.realm
		if realm == "" {
			realm = f.ts.URL + "/token"
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s",service="fake.registry",scope="%s"`, realm, scope))
		http.Error(w, "sign in", http.StatusUnauthorized)
		return
	}
	switch kind {
	case "manifests":
		f.hits[r.Method+" manifest "+image+":"+ref]++
		d := ref
		if !strings.HasPrefix(ref, "sha256:") {
			d = f.tags[image+":"+ref]
		}
		m, ok := f.manifests[d]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", mtImage)
		w.Header().Set("Docker-Content-Digest", d)
		w.Header().Set("Content-Length", fmt.Sprint(len(m)))
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(m))
		}
	case "blobs":
		f.hits[r.Method+" blob "+ref]++
		b, ok := f.blobs[ref]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprint(len(b)))
			return
		}
		to := f.cdn.URL + "/" + ref
		if f.blobAt != "" {
			to = f.blobAt
		}
		http.Redirect(w, r, to, http.StatusTemporaryRedirect)
	default:
		http.NotFound(w, r)
	}
}

// newProxyRig is a registry with the dependency proxy, which may reach
// loopback addresses, and the fake as Docker Hub.
func newProxyRig(t *testing.T, h *harness, hub *fakeUpstream, quota int64, bucket string) *ociRig {
	t.Helper()
	return newOCIOpts(t, h, 0, bucket, func(o *server.Options) {
		o.Secrets = h.srv.Secrets
		o.Registry.Proxy = server.ProxyOptions{HTTP: egress.ClientAllowing([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, 0),
			Insecure: true, Quota: quota}
		if hub != nil {
			o.Registry.Proxy.DockerHub, _ = url.Parse(hub.ts.URL)
		}
	})
}

// upstream sets the org's upstream alias.
func (o *ociRig) upstream(alias string, body client.SetPackageUpstream) client.PackageUpstream {
	o.t.Helper()
	r, err := o.as(fixture.TokenAlice).SetPackageUpstreamWithResponse(ctx, "acme", alias, nil, body)
	want(o.t, "an upstream", r, err, 200)
	return *r.JSON200
}

// pull is a GET of the proxy's name for path, with a token for it.
func (o *ociRig) pull(secret, name, path string) ociAnswer {
	o.t.Helper()
	tok, code := o.login(secret, "repository:"+name+":pull")
	if code != 200 {
		o.t.Fatalf("a token: %d", code)
	}
	return o.send(tok, "GET", "/v2/"+name+path, "", "")
}

// TestProxyPull: a member pulls an image through an upstream once, and
// then from the cache; the tag's TTL is kept; a down upstream still
// serves the cache; and the upstream's password is sealed, and reaches
// only its token realm.
func TestProxyPull(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := newFakeUpstream(t)
	up.user, up.pass = "robot", "s3cret-upstream-pass"
	o := newProxyRig(t, h, nil, 0, "")
	o.credential(fixture.Bob, "bob-r", specmeta.Scopes["packages:read"])
	o.credential(fixture.Bob, "bob-code", specmeta.Scopes["repo:read"])
	layer := strings.Repeat("an upstream layer ", 500)
	m := up.image("team/app", "v1", layer)

	name := "acme/proxy/fake/team/app"
	// Off, or not there: nothing.
	o.want("no upstream yet", o.pull("bob-r", name, "/manifests/v1"), 404)
	got := o.upstream("fake", client.SetPackageUpstream{Url: ptr(up.ts.URL), Enabled: true, Username: ptr("robot"), Password: ptr(up.pass)})
	if !got.HasPassword || got.Address != strings.ToLower(strings.TrimPrefix(o.url, "http://"))+"/acme/proxy/fake" {
		t.Fatalf("set %+v", got)
	}

	// The first pull fetches.
	a := o.want("a pull", o.pull("bob-r", name, "/manifests/v1"), 200)
	if a.body != m || a.head.Get("Docker-Content-Digest") != digestOf(m) || a.head.Get("Content-Type") != mtImage {
		t.Fatalf("pulled %+v", a)
	}
	for _, b := range []string{"{}", layer} {
		if a := o.want("a blob", o.pull("bob-r", name, "/blobs/"+digestOf(b)), 200); a.body != b {
			t.Fatalf("a blob of %d bytes", len(a.body))
		}
	}
	// The second, from the cache: by tag, by digest, its blobs.
	for range 2 {
		o.want("a pull again", o.pull("bob-r", name, "/manifests/v1"), 200)
		o.want("by digest", o.pull("bob-r", name, "/manifests/"+digestOf(m)), 200)
		if a := o.want("a blob again", o.pull("bob-r", name, "/blobs/"+digestOf(layer)), 200); a.body != layer {
			t.Fatal("other bytes")
		}
	}
	if n := up.count("GET manifest team/app:v1") + up.count("HEAD manifest team/app:v1"); n != 1 {
		t.Errorf("the tag was asked for %d times", n)
	}
	if n := up.count("GET manifest team/app:" + digestOf(m)); n != 0 {
		t.Errorf("the digest was asked for %d times", n)
	}
	if n := up.count("GET blob "+digestOf(layer)) + up.count("cdn "+digestOf(layer)); n != 2 {
		t.Errorf("the layer was fetched %d times (a redirect and the CDN's once each)", n/2)
	}
	if n := up.count("token"); n != 1 {
		t.Errorf("%d tokens fetched", n)
	}
	if n := o.n(`SELECT count(*) FROM proxy_blobs`); n != 2 {
		t.Errorf("%d blobs cached", n)
	}

	// The password went to the realm only, never to the CDN, and is
	// sealed, and never shown.
	basic := "Basic " + "cm9ib3Q6czNjcmV0LXVwc3RyZWFtLXBhc3M=" // robot:s3cret-upstream-pass
	if !up.auth["token"][basic] || up.auth["registry"][basic] || len(up.auth["cdn"]) != 1 || !up.auth["cdn"][""] {
		t.Errorf("Authorization seen: %v", up.auth)
	}
	var sealed string
	if err := h.srv.DB.Super.QueryRow(ctx, `SELECT password FROM package_upstreams WHERE alias = 'fake'`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, "hgs1:") || strings.Contains(sealed, up.pass) {
		t.Errorf("stored as %q", sealed)
	}
	list, err := o.as(fixture.TokenAlice).ListPackageUpstreamsWithResponse(ctx, "acme", &client.ListPackageUpstreamsParams{Format: ptr(client.PackageUpstreamFormatOci)})
	want(t, "the list", list, err, 200)
	if strings.Contains(string(list.Body), up.pass) || len(list.JSON200.Upstreams) != 2 || list.JSON200.Upstreams[0].Alias != "docker.io" ||
		list.JSON200.Upstreams[0].Enabled || list.JSON200.Used != int64(len(m)+len(layer)+2) {
		t.Errorf("listed %s", list.Body)
	}
	if n := o.n(`SELECT count(*) FROM audit_log WHERE event = 'org.package.upstream.updated' AND detail->>'password' = 'set'
		AND detail::text NOT LIKE '%' || $1 || '%' AND detail::text NOT LIKE '%hgs1:%'`, up.pass); n != 1 {
		t.Errorf("%d audit records of the change without its password", n)
	}
	if a.head.Get("Authorization") != "" || a.head.Get("Www-Authenticate") != "" {
		t.Errorf("headers %v", a.head)
	}
	// Changing the host forgets the password; a new one is sealed again.
	other := o.upstream("fake", client.SetPackageUpstream{Url: ptr(strings.Replace(up.ts.URL, "127.0.0.1", "localhost", 1)), Enabled: true, Username: ptr("robot")})
	if other.HasPassword {
		t.Error("a new host kept the password")
	}
	o.upstream("fake", client.SetPackageUpstream{Url: ptr(up.ts.URL), Enabled: true, Username: ptr("robot"), Password: ptr(up.pass)})

	// Within the TTL, the upstream isn't asked; past it, a HEAD.
	o.exec(`UPDATE proxy_tags SET checked_at = checked_at - interval '11 minutes'`)
	o.want("past the TTL", o.pull("bob-r", name, "/manifests/v1"), 200)
	if up.count("HEAD manifest team/app:v1") != 1 || up.count("GET manifest team/app:v1") != 1 {
		t.Errorf("past the TTL: %v", up.hits)
	}
	o.want("within it", o.pull("bob-r", name, "/manifests/v1"), 200)
	if up.count("HEAD manifest team/app:v1") != 1 {
		t.Error("asked within the TTL")
	}
	// The tag moved upstream: the new image.
	m2 := up.image("team/app", "v1", "a newer layer")
	o.exec(`UPDATE proxy_tags SET checked_at = checked_at - interval '11 minutes'`)
	if a := o.want("moved", o.pull("bob-r", name, "/manifests/v1"), 200); a.body != m2 {
		t.Fatal("the old image")
	}
	if up.count("GET manifest team/app:v1") != 2 {
		t.Errorf("moved: %v", up.hits)
	}

	// The upstream down: what's cached is served, stale tags too.
	up.setDown(true)
	o.exec(`UPDATE proxy_tags SET checked_at = checked_at - interval '1 day'`)
	if a := o.want("down, a stale tag", o.pull("bob-r", name, "/manifests/v1"), 200); a.body != m2 {
		t.Fatal("not the cached image")
	}
	o.want("down, by digest", o.pull("bob-r", name, "/manifests/"+digestOf(m)), 200)
	o.want("down, a blob", o.pull("bob-r", name, "/blobs/"+digestOf(layer)), 200)
	a = o.want("down, never cached", o.pull("bob-r", name, "/manifests/v2"), 503)
	if !strings.Contains(a.body, "UNAVAILABLE") || strings.Contains(a.body, up.ts.URL) {
		t.Errorf("down: %s", a.body)
	}
	up.setDown(false)

	// Who may: members with packages:read, nobody else.
	o.want("dave, a member", o.pull(fixture.TokenDave, name, "/manifests/v1"), 200)
	o.want("a token without packages:read", o.pull("bob-code", name, "/manifests/v1"), 403)
	o.want("carol, not a member", o.pull(fixture.TokenCarol, name, "/manifests/v1"), 404)
	o.want("nobody", o.send("", "GET", "/v2/"+name+"/manifests/v1", "", ""), 401)
	anon, _ := o.login("", "repository:"+name+":pull")
	o.want("nobody, with a token", o.send(anon, "GET", "/v2/"+name+"/manifests/v1", "", ""), 401)
	if n := up.count("GET manifest team/app:v1"); n != 2 {
		t.Errorf("those refused fetched: %d", n)
	}
	// Read only, and only manifests and blobs.
	w := o.tok(fixture.TokenBob, pushTo(name))
	o.want("a push", o.send(w, "PUT", "/v2/"+name+"/manifests/v1", mtImage, m), 405)
	o.want("an upload", o.send(w, "POST", "/v2/"+name+"/blobs/uploads/", "", ""), 405)
	o.want("tags", o.send(w, "GET", "/v2/"+name+"/tags/list", "", ""), 404)
	// The allowlist.
	o.upstream("fake", client.SetPackageUpstream{Url: ptr(up.ts.URL), Enabled: true, Username: ptr("robot"), Images: &[]string{"other/*"}})
	o.want("an image not allowed", o.pull("bob-r", name, "/manifests/v1"), 403)

	// Docker Hub: off until turned on, and library/ for one-part names.
	hub := newFakeUpstream(t)
	hm := hub.image("library/alpine", "3.20", "alpine's layer")
	o2 := newProxyRig(t, h, hub, 0, "")
	o2.want("docker.io, off", o2.pull("bob-r", "acme/proxy/docker.io/alpine", "/manifests/3.20"), 404)
	o2.upstream("docker.io", client.SetPackageUpstream{Enabled: true})
	for _, n := range []string{"acme/proxy/docker.io/alpine", "acme/proxy/docker.io/library/alpine"} {
		if a := o2.want(n, o2.pull("bob-r", n, "/manifests/3.20"), 200); a.body != hm {
			t.Fatal("not alpine")
		}
	}
	if hub.count("GET manifest library/alpine:3.20") != 1 {
		t.Errorf("Docker Hub: %v", hub.hits)
	}
	r, err := o2.as(fixture.TokenAlice).SetPackageUpstreamWithResponse(ctx, "acme", "docker.io", nil, client.SetPackageUpstream{Enabled: true, Url: ptr("https://evil.example")})
	want(t, "docker.io elsewhere", r, err, 400)
}

// TestProxyApart: two upstreams with the same image name never serve each
// other's; a layer both have is fetched once, and mounted for the second
// once its upstream has said it has it.
func TestProxyApart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	one, two := newFakeUpstream(t), newFakeUpstream(t)
	shared := strings.Repeat("a layer both have ", 300)
	m1 := one.image("team/app", "v1", shared)
	m2 := two.image("team/app", "v1", "only two's")
	two.mu.Lock()
	two.blobs[digestOf(shared)] = shared
	two.mu.Unlock()
	o := newProxyRig(t, h, nil, 0, "")
	o.upstream("one", client.SetPackageUpstream{Url: ptr(one.ts.URL), Enabled: true})
	o.upstream("two", client.SetPackageUpstream{Url: ptr(two.ts.URL), Enabled: true})

	if a := o.want("one's", o.pull(fixture.TokenBob, "acme/proxy/one/team/app", "/manifests/v1"), 200); a.body != m1 {
		t.Fatal("not one's")
	}
	if a := o.want("two's", o.pull(fixture.TokenBob, "acme/proxy/two/team/app", "/manifests/v1"), 200); a.body != m2 {
		t.Fatal("not two's")
	}
	// Neither's digest through the other.
	o.want("one's by two", o.pull(fixture.TokenBob, "acme/proxy/two/team/app", "/manifests/"+digestOf(m1)), 404)
	o.want("two's by one", o.pull(fixture.TokenBob, "acme/proxy/one/team/app", "/manifests/"+digestOf(m2)), 404)
	o.want("two's layer by one", o.pull(fixture.TokenBob, "acme/proxy/one/team/app", "/blobs/"+digestOf("only two's")), 404)

	// The shared layer: fetched from one, mounted for two after a HEAD.
	o.want("one's layer", o.pull(fixture.TokenBob, "acme/proxy/one/team/app", "/blobs/"+digestOf(shared)), 200)
	if a := o.want("two's layer", o.pull(fixture.TokenBob, "acme/proxy/two/team/app", "/blobs/"+digestOf(shared)), 200); a.body != shared {
		t.Fatal("other bytes")
	}
	if one.count("cdn "+digestOf(shared)) != 1 || two.count("cdn "+digestOf(shared)) != 0 || two.count("HEAD blob "+digestOf(shared)) != 1 {
		t.Errorf("one %v, two %v", one.hits, two.hits)
	}
	// A digest only one has, asked of two, isn't given from one's cache.
	o.want("one's config", o.pull(fixture.TokenBob, "acme/proxy/one/team/app", "/blobs/"+digestOf("{}")), 200)
	two.mu.Lock()
	delete(two.blobs, digestOf("{}"))
	two.mu.Unlock()
	o.want("not two's", o.pull(fixture.TokenBob, "acme/proxy/two/team/app", "/blobs/"+digestOf("{}")), 404)
	if n := o.n(`SELECT count(DISTINCT upstream_id) FROM proxy_manifests WHERE image = 'team/app'`); n != 2 {
		t.Errorf("%d upstreams' manifests", n)
	}
}

// TestProxyEgress: an upstream can't make Hagane fetch from a private
// address, through its URL, its token realm, or a redirect; an upstream's
// bytes that don't match their digest are never cached.
func TestProxyEgress(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newProxyRig(t, h, nil, 0, "")
	// The rig reaches 127.0.0.0/8 only: these are private addresses it
	// mayn't, refused before connecting.
	o.upstream("metadata", client.SetPackageUpstream{Url: ptr("http://169.254.169.254"), Enabled: true})
	a := o.want("a private URL", o.pull(fixture.TokenBob, "acme/proxy/metadata/team/app", "/manifests/v1"), 503)
	if !strings.Contains(a.body, "may not reach") {
		t.Errorf("said %s", a.body)
	}
	realm := newFakeUpstream(t)
	realm.realm = "http://10.0.0.1/token"
	realm.image("team/app", "v1", "x")
	o.upstream("realm", client.SetPackageUpstream{Url: ptr(realm.ts.URL), Enabled: true})
	if a := o.want("a private realm", o.pull(fixture.TokenBob, "acme/proxy/realm/team/app", "/manifests/v1"), 503); !strings.Contains(a.body, "may not reach") {
		t.Errorf("said %s", a.body)
	}

	cdn := newFakeUpstream(t)
	m := cdn.image("team/app", "v1", "a layer")
	cdn.blobAt = "http://192.168.0.1/blob"
	o.upstream("cdn", client.SetPackageUpstream{Url: ptr(cdn.ts.URL), Enabled: true})
	o.want("the manifest", o.pull(fixture.TokenBob, "acme/proxy/cdn/team/app", "/manifests/v1"), 200)
	if a := o.want("a private redirect", o.pull(fixture.TokenBob, "acme/proxy/cdn/team/app", "/blobs/"+digestOf("a layer")), 503); !strings.Contains(a.body, "may not reach") {
		t.Errorf("said %s", a.body)
	}

	// Bytes that aren't their digest: the answer is cut, and nothing kept.
	cdn.mu.Lock()
	cdn.blobAt = ""
	cdn.blobs[digestOf("a layer")] = "another layer"
	cdn.mu.Unlock()
	tok := o.tok(fixture.TokenBob, "repository:acme/proxy/cdn/team/app:pull")
	r, _ := http.NewRequest("GET", o.url+"/v2/acme/proxy/cdn/team/app/blobs/"+digestOf("a layer"), nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if res, err := http.DefaultClient.Do(r); err == nil {
		_, err = io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err == nil && res.StatusCode == 200 {
			t.Error("a blob of other bytes arrived whole")
		}
	}
	if n := o.n(`SELECT count(*) FROM proxy_blobs`); n != 0 {
		t.Errorf("%d blobs cached", n)
	}
	if m == "" {
		t.Fatal("no manifest")
	}
	r2, err := o.as(fixture.TokenAlice).SetPackageUpstreamWithResponse(ctx, "acme", "creds", nil, client.SetPackageUpstream{Url: ptr("https://user:pw@registry.example"), Enabled: true})
	want(t, "credentials in the URL", r2, err, 400)
	r2, err = o.as(fixture.TokenBob).SetPackageUpstreamWithResponse(ctx, "acme", "mine", nil, client.SetPackageUpstream{Url: ptr("https://registry.example"), Enabled: true})
	want(t, "a member", r2, err, 403)
}

// TestProxyRetention: what nobody has pulled for an upstream's cache_days
// goes, and its bytes are then collected; a pull since keeps it; and
// what went is fetched again.
func TestProxyRetention(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := newFakeUpstream(t)
	old := up.image("team/old", "v1", "an old layer")
	up.image("team/new", "v1", "a new layer")
	bucket := t.TempDir()
	o := newProxyRig(t, h, nil, 0, bucket)
	o.upstream("fake", client.SetPackageUpstream{Url: ptr(up.ts.URL), Enabled: true, CacheDays: ptr(7)})
	for _, img := range []string{"team/old", "team/new"} {
		o.want(img, o.pull(fixture.TokenBob, "acme/proxy/fake/"+img, "/manifests/v1"), 200)
	}
	o.want("the old layer", o.pull(fixture.TokenBob, "acme/proxy/fake/team/old", "/blobs/"+digestOf("an old layer")), 200)
	o.want("the new layer", o.pull(fixture.TokenBob, "acme/proxy/fake/team/new", "/blobs/"+digestOf("a new layer")), 200)
	data := func(content string) string {
		hex := strings.TrimPrefix(digestOf(content), "sha256:")
		return bucket + "/docker/registry/v2/blobs/sha256/" + hex[:2] + "/" + hex + "/data"
	}
	if _, err := o.srv.CollectStorage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(data("an old layer")); err != nil {
		t.Fatalf("a cached blob collected: %v", err)
	}
	o.exec(`UPDATE proxy_tags SET pulled_at = pulled_at - interval '8 days' WHERE image = 'team/old'`)
	o.exec(`UPDATE proxy_manifests SET pulled_at = pulled_at - interval '8 days' WHERE image = 'team/old'`)
	o.exec(`UPDATE proxy_blobs SET pulled_at = pulled_at - interval '8 days' WHERE digest = $1`, digestOf("an old layer"))
	if _, err := o.srv.RetainPackages(ctx); err != nil {
		t.Fatal(err)
	}
	if n := o.n(`SELECT count(*) FROM proxy_manifests WHERE image = 'team/old'`) + o.n(`SELECT count(*) FROM proxy_blobs WHERE digest = $1`, digestOf("an old layer")); n != 0 {
		t.Errorf("%d stale entries kept", n)
	}
	if n := o.n(`SELECT count(*) FROM proxy_tags WHERE image = 'team/new'`) + o.n(`SELECT count(*) FROM proxy_blobs WHERE digest = $1`, digestOf("a new layer")); n != 2 {
		t.Errorf("%d recent entries kept, want 2", n)
	}
	if _, err := o.srv.CollectStorage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(data("an old layer")); !os.IsNotExist(err) {
		t.Errorf("the stale blob's bytes are still there: %v", err)
	}
	if _, err := os.Stat(data("a new layer")); err != nil {
		t.Errorf("the recent blob's bytes are gone: %v", err)
	}
	// Gone from the cache: fetched again.
	if a := o.want("the old again", o.pull(fixture.TokenBob, "acme/proxy/fake/team/old", "/manifests/v1"), 200); a.body != old {
		t.Fatal("other bytes")
	}
	if a := o.want("its layer again", o.pull(fixture.TokenBob, "acme/proxy/fake/team/old", "/blobs/"+digestOf("an old layer")), 200); a.body != "an old layer" {
		t.Fatal("other bytes")
	}
	if up.count("GET manifest team/old:v1") != 2 || up.count("cdn "+digestOf("an old layer")) != 2 {
		t.Errorf("fetched: %v", up.hits)
	}
	// Bytes storage lost while the cache has them: fetched again.
	if err := os.Remove(data("a new layer")); err != nil {
		t.Fatal(err)
	}
	if a := o.want("lost bytes", o.pull(fixture.TokenBob, "acme/proxy/fake/team/new", "/blobs/"+digestOf("a new layer")), 200); a.body != "a new layer" {
		t.Fatal("other bytes")
	}
}

// TestProxyName: proxy is the proxy's name only in an org with an upstream
// on, and then no repo can take it.
func TestProxyName(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newProxyRig(t, h, nil, 0, "")
	alice := o.as(fixture.TokenAlice)
	r, err := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateRepository{Name: "Proxy"})
	want(t, "a repo named Proxy, before", r, err, 201)
	s, err := alice.SetPackageUpstreamWithResponse(ctx, "acme", "ghcr.io", nil, client.SetPackageUpstream{Url: ptr("https://ghcr.io"), Enabled: true})
	want(t, "an upstream on, with the repo", s, err, 409)
	s, err = alice.SetPackageUpstreamWithResponse(ctx, "acme", "ghcr.io", nil, client.SetPackageUpstream{Url: ptr("https://ghcr.io"), Enabled: false})
	want(t, "an upstream off, with the repo", s, err, 200)
	d, err := alice.DeleteRepositoryWithResponse(ctx, "acme", "Proxy")
	want(t, "the repo deleted", d, err, 204)
	s, err = alice.SetPackageUpstreamWithResponse(ctx, "acme", "ghcr.io", nil, client.SetPackageUpstream{Url: ptr("https://ghcr.io"), Enabled: true})
	want(t, "an upstream on, now", s, err, 200)
	r, err = alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateRepository{Name: "proxy"})
	want(t, "a repo named proxy, after", r, err, 409)
	if n := o.n(`SELECT count(*) FROM repos WHERE lower(name) = 'proxy' AND deleted_at IS NULL`); n != 0 {
		t.Errorf("%d", n)
	}
	del, err := alice.DeletePackageUpstreamWithResponse(ctx, "acme", "ghcr.io", nil)
	want(t, "deleted", del, err, 204)
	if n := o.n(`SELECT count(*) FROM audit_log WHERE event = 'org.package.upstream.deleted'`); n != 1 {
		t.Errorf("%d deletions audited", n)
	}
}

// TestProxyJobs: a job of one of the org's repos pulls through with its
// own token while it runs, as its packages: read lets it.
func TestProxyJobs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := newFakeUpstream(t)
	m := up.image("team/app", "v1", "a layer")
	o := newProxyRig(t, h, nil, 0, "")
	o.upstream("fake", client.SetPackageUpstream{Url: ptr(up.ts.URL), Enabled: true})
	o.exec(`UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob)
	h.srv.Git.UserIDs = map[string]int64{"bob": 42}
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now }})
	drain := func() {
		t.Helper()
		if err := errors.Join(h.srv.Pushes(ctx), h.srv.TriggerActions(ctx, svc)); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	h.srv.Git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/build.yml": `on: push
jobs:
  build:
    runs-on: linux
    steps: [{run: echo}]
`}, 42)
	drain()
	rt, err := h.as(fixture.TokenAlice).CreateRepoRunnerTokenWithResponse(ctx, "acme", "widgets", client.CreateRunnerToken{})
	want(t, "a runner token", rt, err, 201)
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	rc := runnerv1connect.NewRunnerServiceClient(ts.Client(), ts.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
	req.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
	req.Header().Set("x-runner-token", reg.Msg.Runner.Token)
	res, err := rc.FetchTask(ctx, req)
	if err != nil || res.Msg.Task == nil {
		t.Fatalf("fetch: %v %v", res, err)
	}
	job := res.Msg.Task.Context.Fields["token"].GetStringValue()
	if a := o.want("a job's pull", o.pull(job, "acme/proxy/fake/team/app", "/manifests/v1"), 200); a.body != m {
		t.Fatal("other bytes")
	}
	o.exec(`UPDATE job_tasks SET status = 'success'`)
	if _, code := o.login(job, "repository:acme/proxy/fake/team/app:pull"); code != 401 {
		tok, _ := o.login(job, "repository:acme/proxy/fake/team/app:pull")
		if a := o.send(tok, "GET", "/v2/acme/proxy/fake/team/app/manifests/v1", "", ""); a.code == 200 {
			t.Error("a finished job pulled through")
		}
	}
}
