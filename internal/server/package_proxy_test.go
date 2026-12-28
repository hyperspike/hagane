package server_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
	"github.com/hyperspike/hagane/internal/store"
)

// fakePkgUpstream is npm's, PyPI's and Maven's public registries, on
// httptest: npm's at /npm, PyPI's index at /pypi with its files on a
// second host (as files.pythonhosted.org is), Maven's at /maven. It asks
// for Basic credentials when user is set, answers conditional GETs of its
// documents, and counts what it's asked.
type fakePkgUpstream struct {
	t     *testing.T
	ts    *httptest.Server
	files *httptest.Server

	mu          sync.Mutex
	hits        []string // method and path, both hosts
	auth        []string // Authorization on ts
	filesAuth   []string // Authorization on the files host
	notModified int
	down        bool
	tamper      bool
	html        bool // PyPI's pages as HTML only
	user, pass  string
	gen         int
	npm         map[string]map[string][]byte // name, version: tarball
	pypi        map[string]map[string][]byte // normalized name, filename: bytes
	maven       map[string]map[string][]byte // group/as/dirs/artifact, version: jar
}

func newFakePkgUpstream(t *testing.T) *fakePkgUpstream {
	f := &fakePkgUpstream{t: t, npm: map[string]map[string][]byte{}, pypi: map[string]map[string][]byte{}, maven: map[string]map[string][]byte{}}
	f.ts = httptest.NewServer(http.HandlerFunc(f.serve))
	f.files = httptest.NewServer(http.HandlerFunc(f.serveFiles))
	t.Cleanup(f.ts.Close)
	t.Cleanup(f.files.Close)
	return f
}

func (f *fakePkgUpstream) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
	f.gen++
}

// count is how many requests' paths start with prefix.
func (f *fakePkgUpstream) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, h := range f.hits {
		if _, p, _ := strings.Cut(h, " "); strings.HasPrefix(p, prefix) {
			n++
		}
	}
	return n
}

func (f *fakePkgUpstream) etag() string { return fmt.Sprintf(`"g%d"`, f.gen) }

// fresh answers a conditional GET of a document that hasn't changed.
func (f *fakePkgUpstream) fresh(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("ETag", f.etag())
	if r.Header.Get("If-None-Match") == f.etag() {
		f.notModified++
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	return false
}

func (f *fakePkgUpstream) body(b []byte) []byte {
	if f.tamper {
		return append(slices.Clone(b), '!')
	}
	return b
}

func (f *fakePkgUpstream) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits = append(f.hits, r.Method+" "+r.URL.Path)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	if f.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	if f.user != "" {
		if u, p, ok := r.BasicAuth(); !ok || u != f.user || p != f.pass {
			w.Header().Set("WWW-Authenticate", `Basic realm="fake"`)
			http.Error(w, "sign in", http.StatusUnauthorized)
			return
		}
	}
	switch p := r.URL.Path; {
	case strings.HasPrefix(p, "/npm/"):
		f.serveNpm(w, r, strings.TrimPrefix(p, "/npm/"))
	case strings.HasPrefix(p, "/pypi/simple/"):
		f.servePypi(w, r, strings.TrimSuffix(strings.TrimPrefix(p, "/pypi/simple/"), "/"))
	case strings.HasPrefix(p, "/maven/"):
		f.serveMaven(w, r, strings.TrimPrefix(p, "/maven/"))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakePkgUpstream) serveNpm(w http.ResponseWriter, r *http.Request, rest string) {
	if name, file, ok := strings.Cut(rest, "/-/"); ok {
		for v, tgz := range f.npm[name] {
			if file == npmShort(name)+"-"+v+".tgz" {
				_, _ = w.Write(f.body(tgz))
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	vs, ok := f.npm[rest]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if f.fresh(w, r) {
		return
	}
	versions, latest := map[string]any{}, ""
	for v, tgz := range vs {
		versions[v] = map[string]any{"name": rest, "version": v, "dist": map[string]any{
			"tarball":   f.ts.URL + "/npm/" + rest + "/-/" + npmShort(rest) + "-" + v + ".tgz",
			"integrity": sri(tgz), "shasum": shasum(tgz)}}
		if v > latest {
			latest = v
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"name": rest, "dist-tags": map[string]string{"latest": latest}, "versions": versions,
		"readme": "upstream's " + rest})
}

func npmShort(name string) string { return name[strings.LastIndex(name, "/")+1:] }

func (f *fakePkgUpstream) servePypi(w http.ResponseWriter, r *http.Request, name string) {
	files, ok := f.pypi[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if f.fresh(w, r) {
		return
	}
	names := make([]string, 0, len(files))
	for fn := range files {
		if !strings.HasSuffix(fn, ".metadata") {
			names = append(names, fn)
		}
	}
	sort.Strings(names)
	link := func(fn string) string { return f.files.URL + "/f/" + name + "/" + fn }
	if strings.Contains(r.Header.Get("Accept"), "json") && !f.html {
		var out []map[string]any
		for _, fn := range names {
			j := map[string]any{"filename": fn, "url": link(fn), "hashes": map[string]string{"sha256": sha256hex(files[fn])}, "size": len(files[fn]),
				"requires-python": ">=3.8", "yanked": false, "core-metadata": false}
			if m, ok := files[fn+".metadata"]; ok {
				j["core-metadata"] = map[string]string{"sha256": sha256hex(m)}
			}
			out = append(out, j)
		}
		w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
		_ = json.NewEncoder(w).Encode(map[string]any{"meta": map[string]string{"api-version": "1.1"}, "name": name, "files": out})
		return
	}
	w.Header().Set("Content-Type", "text/html")
	var b strings.Builder
	b.WriteString("<!DOCTYPE html><html><body><h1>Links for " + name + "</h1>\n")
	for _, fn := range names {
		meta := ""
		if m, ok := files[fn+".metadata"]; ok {
			meta = ` data-dist-info-metadata="sha256=` + sha256hex(m) + `"`
		}
		fmt.Fprintf(&b, "<a href=\"%s#sha256=%s\" data-requires-python=\"%s\"%s>%s</a><br/>\n", html.EscapeString(link(fn)), sha256hex(files[fn]),
			html.EscapeString(">=3.8"), meta, fn)
	}
	b.WriteString("</body></html>\n")
	_, _ = w.Write([]byte(b.String()))
}

func (f *fakePkgUpstream) serveFiles(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits = append(f.hits, r.Method+" files:"+r.URL.Path)
	f.filesAuth = append(f.filesAuth, r.Header.Get("Authorization"))
	if f.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/f/"), "/")
	if len(parts) == 2 {
		if b, ok := f.pypi[parts[0]][parts[1]]; ok {
			_, _ = w.Write(f.body(b))
			return
		}
	}
	http.NotFound(w, r)
}

func (f *fakePkgUpstream) serveMaven(w http.ResponseWriter, r *http.Request, rest string) {
	if dir, ok := strings.CutSuffix(rest, "/maven-metadata.xml"); ok {
		vs, ok := f.maven[dir]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if f.fresh(w, r) {
			return
		}
		group := strings.ReplaceAll(dir[:strings.LastIndex(dir, "/")], "/", ".")
		art := dir[strings.LastIndex(dir, "/")+1:]
		var list []string
		for v := range vs {
			list = append(list, "<version>"+v+"</version>")
		}
		sort.Strings(list)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprintf(w, "<?xml version=\"1.0\"?>\n<metadata><groupId>%s</groupId><artifactId>%s</artifactId><versioning><versions>%s</versions></versioning></metadata>\n",
			group, art, strings.Join(list, ""))
		return
	}
	file, sum := rest, ""
	for _, s := range []string{".sha1", ".sha256", ".md5"} {
		if b, ok := strings.CutSuffix(rest, s); ok {
			file, sum = b, s[1:]
		}
	}
	i := strings.LastIndex(file, "/")
	j := strings.LastIndex(file[:i], "/")
	dir, version := file[:j], file[j+1:i]
	jar, ok := f.maven[dir][version]
	if !ok || !strings.HasSuffix(file, ".jar") {
		http.NotFound(w, r)
		return
	}
	switch sum {
	case "":
		_, _ = w.Write(f.body(jar))
	case "sha1":
		_, _ = w.Write([]byte(hexSum(jar, "sha1") + "  " + file[i+1:] + "\n"))
	default:
		http.NotFound(w, r)
	}
}

// pkgProxyRig is a server whose package registries fall through to the
// fake, which it may reach on loopback, with a clock a test moves.
type pkgProxyRig struct {
	*harness // the API and the registries are this server's
	t        *testing.T
	srv      *server.Server
	up       *fakePkgUpstream
	clock    *atomic.Int64
}

func newPkgProxyRig(t *testing.T, quota int64) *pkgProxyRig {
	t.Helper()
	h := newHarness(t)
	up := newFakePkgUpstream(t)
	clock := &atomic.Int64{}
	mux := http.NewServeMux()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	at := func(p string) *url.URL { u, _ := url.Parse(up.ts.URL + p); return u }
	so := server.Options{Now: func() time.Time { return fixture.Now.Add(time.Duration(clock.Load())) }, BaseURL: servertest.BaseURL,
		Secrets: h.srv.Secrets, Blobs: h.srv.Blobs,
		PackageProxy: server.PackageProxyOptions{HTTP: egress.ClientAllowing([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, 0),
			Insecure: true, Quota: quota, NpmJS: at("/npm"), PyPI: at("/pypi"), MavenCentral: at("/maven")}}
	srv := server.NewServer(&store.Store{Pool: h.srv.DB.App}, h.srv.Git, so)
	mux.Handle(server.PackagesPrefix, srv.Packages())
	mux.Handle("/api/", checkPerms(t, h.srv.DB, newConformance(t).wrap(server.New(srv))))
	return &pkgProxyRig{harness: &harness{t: t, srv: h.srv, ts: ts}, t: t, srv: srv, up: up, clock: clock}
}

func (o *pkgProxyRig) advance(d time.Duration) { o.clock.Add(int64(d)) }

// upstream sets the org's upstream alias of format.
func (o *pkgProxyRig) upstream(format, alias string, body client.SetPackageUpstream) client.PackageUpstream {
	o.t.Helper()
	f := client.PackageUpstreamFormat(format)
	r, err := o.as(fixture.TokenAlice).SetPackageUpstreamWithResponse(ctx, "acme", alias, &client.SetPackageUpstreamParams{Format: &f}, body)
	want(o.t, "an upstream", r, err, 200)
	return *r.JSON200
}

func (o *pkgProxyRig) npm() npmRig     { return npmRig{o.harness, o.t, o.ts.URL + "/api/packages/acme/npm/"} }
func (o *pkgProxyRig) pypi() pypiRig   { return pypiRig{o.harness, o.t, o.ts.URL + "/api/packages/acme/pypi/"} }
func (o *pkgProxyRig) maven() mavenRig { return mavenRig{o.harness, o.t, o.ts.URL + "/api/packages/acme/maven/"} }

// count is a count(*) query's answer, past RLS.
func (o *pkgProxyRig) count(q string, args ...any) int {
	o.t.Helper()
	var n int
	if err := o.harness.srv.DB.Super.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		o.t.Fatal(err)
	}
	return n
}

// TestPackageProxySettings: the public registries are listed per org,
// off, at fixed addresses; others take a URL, credentials and patterns;
// the password is never shown; and a package upstream doesn't reserve the
// repo name proxy.
func TestPackageProxySettings(t *testing.T) {
	t.Parallel()
	o := newPkgProxyRig(t, 0)
	alice := o.as(fixture.TokenAlice)
	list, err := alice.ListPackageUpstreamsWithResponse(ctx, "acme", nil)
	want(t, "the list", list, err, 200)
	got := map[string]client.PackageUpstream{}
	for _, u := range list.JSON200.Upstreams {
		got[string(u.Format)+" "+u.Alias] = u
	}
	for key, addr := range map[string]string{"npm npmjs.org": o.up.ts.URL + "/npm", "pypi pypi.org": o.up.ts.URL + "/pypi",
		"maven maven-central": o.up.ts.URL + "/maven"} {
		u, ok := got[key]
		if !ok || u.Enabled || u.Url != addr || u.CreatedAt != nil {
			t.Errorf("%s: %+v (of %s)", key, u, list.Body)
		}
	}
	if _, ok := got["oci docker.io"]; ok {
		t.Errorf("images listed without a registry: %s", list.Body)
	}
	if a := got["npm npmjs.org"].Address; a != servertest.BaseURL+"/api/packages/acme/npm/" {
		t.Errorf("address %s", a)
	}
	npmF := client.PackageUpstreamFormatNpm
	r, err := alice.SetPackageUpstreamWithResponse(ctx, "acme", "npmjs.org", &client.SetPackageUpstreamParams{Format: &npmF},
		client.SetPackageUpstream{Enabled: true, Url: ptr("https://evil.example")})
	want(t, "npmjs.org elsewhere", r, err, 400)
	ociF := client.PackageUpstreamFormatOci
	r, err = alice.SetPackageUpstreamWithResponse(ctx, "acme", "ghcr.io", &client.SetPackageUpstreamParams{Format: &ociF},
		client.SetPackageUpstream{Enabled: true, Url: ptr("https://ghcr.io")})
	want(t, "images without a registry", r, err, 404)
	r, err = alice.SetPackageUpstreamWithResponse(ctx, "acme", "nexus", &client.SetPackageUpstreamParams{Format: &npmF},
		client.SetPackageUpstream{Enabled: true, Url: ptr(o.up.ts.URL + "/npm"), Blocked: &[]string{"bad pattern"}})
	want(t, "a bad pattern", r, err, 400)

	u := o.upstream("npm", "nexus", client.SetPackageUpstream{Enabled: true, Url: ptr(o.up.ts.URL + "/npm"), Username: ptr("robot"),
		Password: ptr("hunter2-upstream"), Images: &[]string{"@corp/*", "left-*"}, Blocked: &[]string{"left-evil"}})
	if !u.HasPassword || u.Format != "npm" || len(u.Blocked) != 1 || u.Url != o.up.ts.URL+"/npm" {
		t.Errorf("set: %+v", u)
	}
	pf := client.PackageUpstreamFormatPypi
	o.upstream("pypi", "mirror", client.SetPackageUpstream{Enabled: true, Url: ptr(o.up.ts.URL + "/pypi/simple/")})
	list, err = alice.ListPackageUpstreamsWithResponse(ctx, "acme", &client.ListPackageUpstreamsParams{Format: &pf})
	want(t, "pypi's", list, err, 200)
	if len(list.JSON200.Upstreams) != 2 || list.JSON200.Upstreams[0].Url != o.up.ts.URL+"/pypi" {
		t.Errorf("pypi's, its URL above simple/: %s", list.Body)
	}
	list, _ = alice.ListPackageUpstreamsWithResponse(ctx, "acme", nil)
	if strings.Contains(string(list.Body), "hunter2") {
		t.Errorf("the password is shown: %s", list.Body)
	}
	if n := o.count(`SELECT count(*) FROM audit_log WHERE event = 'org.package.upstream.updated' AND detail->>'format' = 'npm'
		AND detail->'upstream'->'blocked' = '["left-evil"]' AND detail::text NOT LIKE '%hunter2%' AND detail::text NOT LIKE '%hgs1:%'`); n != 1 {
		t.Errorf("%d audit records of the change without its password", n)
	}
	// Only an image upstream makes proxy the proxy's name.
	cr, err := alice.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateRepository{Name: "proxy"})
	want(t, "a repo named proxy, with package upstreams on", cr, err, 201)

	d, err := alice.DeletePackageUpstreamWithResponse(ctx, "acme", "nexus", &client.DeletePackageUpstreamParams{Format: &npmF})
	want(t, "delete", d, err, 204)
	if n := o.count(`SELECT count(*) FROM package_upstreams WHERE alias = 'nexus'`); n != 0 {
		t.Errorf("%d left", n)
	}
	d, err = o.as(fixture.TokenDave).DeletePackageUpstreamWithResponse(ctx, "acme", "mirror", &client.DeletePackageUpstreamParams{Format: &pf})
	if err != nil || d.StatusCode() == 204 {
		t.Errorf("a member deleted an upstream: %v %v", d.StatusCode(), err)
	}
}

// get is a GET of path below an org's registry of format, with token as
// npm sends it (a bearer token) and pip and Maven do (Basic's password).
func (o *pkgProxyRig) get(token, format, path string, header ...string) npmAnswer {
	o.t.Helper()
	r, _ := http.NewRequest("GET", o.ts.URL+"/api/packages/acme/"+format+"/"+path, nil)
	if token != "" {
		if format == "npm" {
			r.Header.Set("Authorization", "Bearer "+token)
		} else {
			r.SetBasicAuth("__token__", token)
		}
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		o.t.Fatal(err)
	}
	defer res.Body.Close()
	var b strings.Builder
	_, _ = io.Copy(&b, res.Body)
	return npmAnswer{res.StatusCode, []byte(b.String()), res.Header}
}

func (o *pkgProxyRig) want(what string, a npmAnswer, code int) npmAnswer {
	o.t.Helper()
	if a.code != code {
		o.t.Fatalf("%s: %d %s, want %d", what, a.code, a.body, code)
	}
	return a
}

// TestPackageProxyNpm: a member fetches an npm package from an upstream
// once and then from the cache; the packument's tarballs are Hagane's,
// with the upstream's hashes; the TTL is kept with a conditional GET; a
// tampered tarball is refused and not cached; a down upstream still
// serves what's cached; the upstream's credentials go to it.
func TestPackageProxyNpm(t *testing.T) {
	t.Parallel()
	o := newPkgProxyRig(t, 0)
	up := o.up
	tgz := npmTarball(t, map[string]any{"name": "left-pad", "version": "1.0.0"})
	scoped := npmTarball(t, map[string]any{"name": "@types/pad", "version": "2.0.0"})
	up.set(func() {
		up.user, up.pass = "robot", "s3cret"
		up.npm["left-pad"] = map[string][]byte{"1.0.0": tgz}
		up.npm["@types/pad"] = map[string][]byte{"2.0.0": scoped}
	})
	o.upstream("npm", "npmjs.org", client.SetPackageUpstream{Enabled: true, Username: ptr("robot"), Password: ptr("s3cret")})
	dave := fixture.TokenDave // a member with no repo role

	doc := o.want("packument", o.get(dave, "npm", "left-pad"), 200).json(t)
	dist := doc["versions"].(map[string]any)["1.0.0"].(map[string]any)["dist"].(map[string]any)
	tarball := servertest.BaseURL + "/api/packages/acme/npm/left-pad/-/left-pad-1.0.0.tgz"
	if doc["name"] != "left-pad" || dist["tarball"] != tarball || dist["integrity"] != sri(tgz) || dist["shasum"] != shasum(tgz) {
		t.Fatalf("packument: %v", doc)
	}
	got := o.want("tarball", o.get(dave, "npm", "left-pad/-/left-pad-1.0.0.tgz"), 200)
	if string(got.body) != string(tgz) || got.h.Get("ETag") != `"`+sha256hex(tgz)+`"` {
		t.Fatal("the tarball isn't the upstream's")
	}
	// The packument, then the abbreviated one the tarball is found in, then
	// the tarball.
	if up.count("/npm/left-pad/-/") != 1 || up.count("/npm/left-pad") != 3 {
		t.Fatalf("upstream asked %v", up.hits)
	}
	// From the cache: the packument within its TTL, the tarball for good.
	o.want("packument again", o.get(dave, "npm", "left-pad"), 200)
	o.want("tarball again", o.get(dave, "npm", "left-pad/-/left-pad-1.0.0.tgz"), 200)
	if up.count("/npm/left-pad") != 3 {
		t.Fatalf("upstream asked again: %v", up.hits)
	}
	if n := o.count(`SELECT count(*) FROM proxy_pkg_files WHERE name = 'left-pad' AND filename = 'left-pad-1.0.0.tgz'`); n != 1 {
		t.Fatalf("%d cached", n)
	}
	small := o.want("abbreviated", o.get(dave, "npm", "left-pad", "Accept", "application/vnd.npm.install-v1+json"), 200)
	if small.h.Get("Content-Type") != "application/vnd.npm.install-v1+json" {
		t.Errorf("content type %q", small.h.Get("Content-Type"))
	}
	// Scoped, with npm's %2f.
	sd := o.want("scoped", o.get(dave, "npm", "@types%2fpad"), 200).json(t)
	if sd["versions"].(map[string]any)["2.0.0"].(map[string]any)["dist"].(map[string]any)["tarball"] != servertest.BaseURL+"/api/packages/acme/npm/@types/pad/-/pad-2.0.0.tgz" {
		t.Errorf("scoped: %v", sd)
	}
	if b := o.want("scoped tarball", o.get(dave, "npm", "@types/pad/-/pad-2.0.0.tgz"), 200).body; string(b) != string(scoped) {
		t.Error("the scoped tarball isn't the upstream's")
	}
	up.mu.Lock()
	for _, a := range up.auth {
		if a != "Basic "+base64.StdEncoding.EncodeToString([]byte("robot:s3cret")) {
			t.Errorf("Authorization %q", a)
		}
	}
	up.mu.Unlock()

	// Past the TTL (10 minutes), a conditional GET: nothing changed.
	o.advance(11 * time.Minute)
	o.want("packument, past its TTL", o.get(dave, "npm", "left-pad"), 200)
	if up.notModified != 1 {
		t.Errorf("%d 304s", up.notModified)
	}
	// A new version upstream shows once the TTL is past again.
	tgz11 := npmTarball(t, map[string]any{"name": "left-pad", "version": "1.1.0"})
	up.set(func() { up.npm["left-pad"]["1.1.0"] = tgz11 })
	if d := o.get(dave, "npm", "left-pad").json(t); d["versions"].(map[string]any)["1.1.0"] != nil {
		t.Error("1.1.0 within the TTL")
	}
	o.advance(11 * time.Minute)
	if d := o.get(dave, "npm", "left-pad").json(t); d["versions"].(map[string]any)["1.1.0"] == nil {
		t.Errorf("no 1.1.0 past the TTL: %v", d)
	}
	o.get(dave, "npm", "left-pad", "Accept", "application/vnd.npm.install-v1+json") // its abbreviated packument, which tarballs are found in

	// A tampered tarball is refused, and not cached.
	up.set(func() { up.tamper = true })
	o.want("tampered", o.get(dave, "npm", "left-pad/-/left-pad-1.1.0.tgz"), 502)
	if n := o.count(`SELECT count(*) FROM proxy_pkg_files WHERE filename = 'left-pad-1.1.0.tgz'`); n != 0 {
		t.Fatalf("a tampered tarball cached: %d", n)
	}
	up.set(func() { up.tamper = false })
	if b := o.want("untampered", o.get(dave, "npm", "left-pad/-/left-pad-1.1.0.tgz"), 200).body; string(b) != string(tgz11) {
		t.Fatal("1.1.0 isn't the upstream's")
	}

	// Down: the cache is served, stale; what was never fetched can't be.
	up.set(func() { up.down = true; up.npm["is-odd"] = map[string][]byte{"1.0.0": tgz} })
	o.advance(11 * time.Minute)
	if d := o.want("stale packument", o.get(dave, "npm", "left-pad"), 200).json(t); d["versions"].(map[string]any)["1.1.0"] == nil {
		t.Errorf("stale: %v", d)
	}
	o.want("a cached tarball, upstream down", o.get(dave, "npm", "left-pad/-/left-pad-1.0.0.tgz"), 200)
	o.want("never fetched, upstream down", o.get(dave, "npm", "is-odd"), 503)
	o.want("a name no upstream has", o.get(dave, "npm", "@nobody%2fnothing"), 503)
}

// TestPackageProxyPypi: a project's page and files from an upstream, its
// files on another host that never sees the upstream's credentials; the
// page's links are Hagane's with the upstream's sha256s; PEP 658's core
// metadata; an upstream that speaks only HTML; the TTL, a tampered file,
// and a down upstream.
func TestPackageProxyPypi(t *testing.T) {
	t.Parallel()
	o := newPkgProxyRig(t, 0)
	up := o.up
	whl := pyWheel(t, "tiny-up", "2.0", "py3-none-any")
	sdist := pySdist(t, "tiny-up", "2.0")
	meta := []byte(pyMetadata("tiny-up", "2.0"))
	up.set(func() {
		up.user, up.pass = "robot", "s3cret"
		up.pypi["tiny-up"] = map[string][]byte{"tiny_up-2.0-py3-none-any.whl": whl, "tiny_up-2.0-py3-none-any.whl.metadata": meta, "tiny_up-2.0.tar.gz": sdist}
	})
	o.upstream("pypi", "pypi.org", client.SetPackageUpstream{Enabled: true, Username: ptr("robot"), Password: ptr("s3cret")})
	p := o.pypi()
	dave := fixture.TokenDave

	page := p.project(dave, "tiny-up")
	if len(page.Files) != 2 || !slices.Equal(page.Versions, []string{"2.0"}) {
		t.Fatalf("page: %+v", page)
	}
	byName := map[string]int{}
	for i, f := range page.Files {
		byName[f.Filename] = i
	}
	w := page.Files[byName["tiny_up-2.0-py3-none-any.whl"]]
	if w.URL != "../../files/tiny-up/tiny_up-2.0-py3-none-any.whl" || w.Hashes["sha256"] != sha256hex(whl) || w.RequiresPython != ">=3.8" {
		t.Errorf("the wheel: %+v", w)
	}
	if cm, _ := w.CoreMetadata.(map[string]any); cm["sha256"] != sha256hex(meta) {
		t.Errorf("core metadata: %v", w.CoreMetadata)
	}
	h := p.get(dave, "simple/tiny-up/", "text/html", 200)
	if !strings.Contains(string(h.body), `href="../../files/tiny-up/tiny_up-2.0.tar.gz#sha256=`+sha256hex(sdist)+`"`) {
		t.Errorf("html: %s", h.body)
	}
	if b := p.get(dave, "files/tiny-up/tiny_up-2.0-py3-none-any.whl", "", 200).body; string(b) != string(whl) {
		t.Fatal("the wheel isn't the upstream's")
	}
	if b := p.get(dave, "files/tiny-up/tiny_up-2.0-py3-none-any.whl.metadata", "", 200).body; string(b) != string(meta) {
		t.Fatal("the core metadata isn't the upstream's")
	}
	p.get(dave, "files/tiny-up/tiny_up-2.0-py3-none-any.whl", "", 200)
	p.project(dave, "tiny-up")
	if up.count("files:/f/tiny-up/tiny_up-2.0-py3-none-any.whl") != 2 || up.count("/pypi/simple/tiny-up/") != 1 {
		t.Fatalf("upstream asked %v", up.hits)
	}
	up.mu.Lock()
	for _, a := range up.filesAuth {
		if a != "" {
			t.Errorf("the files host was sent %q", a)
		}
	}
	up.mu.Unlock()
	// The page from another spelling redirects to the normalized one, as
	// for the org's own.
	if a := p.get(dave, "simple/Tiny_Up/", "", 301); !strings.HasSuffix(a.h.Get("Location"), "/simple/tiny-up/") {
		t.Errorf("redirect %s", a.h.Get("Location"))
	}

	// The TTL: nothing changed, with a 304; then a new file shows.
	o.advance(11 * time.Minute)
	p.project(dave, "tiny-up")
	if up.notModified != 1 {
		t.Errorf("%d 304s", up.notModified)
	}

	// An upstream whose pages are HTML only.
	other := pySdist(t, "html-only", "0.1")
	up.set(func() { up.html = true; up.pypi["html-only"] = map[string][]byte{"html_only-0.1.tar.gz": other} })
	hp := p.project(dave, "html-only")
	if len(hp.Files) != 1 || hp.Files[0].Hashes["sha256"] != sha256hex(other) || !slices.Equal(hp.Versions, []string{"0.1"}) {
		t.Fatalf("from HTML: %+v", hp)
	}
	if b := p.get(dave, "files/html-only/html_only-0.1.tar.gz", "", 200).body; string(b) != string(other) {
		t.Fatal("html-only's sdist")
	}
	whl21 := pyWheel(t, "tiny-up", "2.1", "py3-none-any")
	up.set(func() { up.html = false; up.pypi["tiny-up"]["tiny_up-2.1-py3-none-any.whl"] = whl21 })
	o.advance(11 * time.Minute)
	if page := p.project(dave, "tiny-up"); len(page.Files) != 3 {
		t.Fatalf("past the TTL: %+v", page)
	}
	up.set(func() { up.tamper = true })
	p.get(dave, "files/tiny-up/tiny_up-2.1-py3-none-any.whl", "", 502)
	if n := o.count(`SELECT count(*) FROM proxy_pkg_files WHERE filename = 'tiny_up-2.1-py3-none-any.whl'`); n != 0 {
		t.Fatalf("a tampered wheel cached: %d", n)
	}
	up.set(func() { up.tamper = false; up.down = true })
	o.advance(11 * time.Minute)
	if page := p.project(dave, "tiny-up"); len(page.Files) != 3 {
		t.Fatalf("stale: %+v", page)
	}
	p.get(dave, "files/tiny-up/tiny_up-2.0-py3-none-any.whl", "", 200)
	p.get(dave, "files/tiny-up/tiny_up-2.1-py3-none-any.whl", "", 503)
}

// TestPackageProxyMaven: an artifact's maven-metadata.xml and a jar from
// an upstream, checked against its .sha1, with every checksum answered
// from the bytes; the TTL, a tampered jar, a down upstream; SNAPSHOTs
// aren't fetched.
func TestPackageProxyMaven(t *testing.T) {
	t.Parallel()
	o := newPkgProxyRig(t, 0)
	up := o.up
	jar := []byte("PK\x03\x04 the upstream's lib 1.0")
	up.set(func() { up.maven["org/example/lib"] = map[string][]byte{"1.0": jar} })
	o.upstream("maven", "maven-central", client.SetPackageUpstream{Enabled: true})
	m := o.maven()
	dave := fixture.TokenDave

	md := m.want("metadata", m.do(dave, "GET", "org/example/lib/maven-metadata.xml", nil), 200)
	mustHave(t, "metadata", md.body, "<groupId>org.example</groupId>", "<version>1.0</version>")
	if s := m.want("metadata.sha1", m.do(dave, "GET", "org/example/lib/maven-metadata.xml.sha1", nil), 200); string(s.body) != hexSum(md.body, "sha1") {
		t.Errorf("metadata's sha1 %s", s.body)
	}
	got := m.want("jar", m.do(dave, "GET", "org/example/lib/1.0/lib-1.0.jar", nil), 200)
	if string(got.body) != string(jar) || got.h.Get("X-Checksum-Sha1") != hexSum(jar, "sha1") || got.h.Get("Content-Type") != "application/java-archive" {
		t.Fatalf("jar: %q %v", got.body, got.h)
	}
	for _, alg := range []string{"sha1", "md5", "sha256", "sha512"} {
		if s := m.want(alg, m.do(dave, "GET", "org/example/lib/1.0/lib-1.0.jar."+alg, nil), 200); string(s.body) != hexSum(jar, alg) {
			t.Errorf("%s: %s", alg, s.body)
		}
	}
	m.want("HEAD", m.do(dave, "HEAD", "org/example/lib/1.0/lib-1.0.jar", nil), 200)
	if up.count("/maven/org/example/lib/1.0/lib-1.0.jar") != 2 { // the jar and its .sha1, once
		t.Fatalf("upstream asked %v", up.hits)
	}
	m.want("a POM the upstream hasn't", m.do(dave, "GET", "org/example/lib/1.0/lib-1.0.pom", nil), 404)
	m.want("a SNAPSHOT", m.do(dave, "GET", "org/example/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.jar", nil), 404)
	if up.count("/maven/org/example/lib/1.1-SNAPSHOT") != 0 {
		t.Error("a SNAPSHOT was asked for")
	}

	o.advance(11 * time.Minute)
	m.want("metadata, past its TTL", m.do(dave, "GET", "org/example/lib/maven-metadata.xml", nil), 200)
	if up.notModified != 1 {
		t.Errorf("%d 304s", up.notModified)
	}
	jar2 := []byte("PK\x03\x04 lib 2.0")
	up.set(func() { up.maven["org/example/lib"]["2.0"] = jar2; up.tamper = true })
	m.want("tampered", m.do(dave, "GET", "org/example/lib/2.0/lib-2.0.jar", nil), 502)
	if n := o.count(`SELECT count(*) FROM proxy_pkg_files WHERE filename = '2.0/lib-2.0.jar'`); n != 0 {
		t.Fatalf("a tampered jar cached: %d", n)
	}
	up.set(func() { up.tamper = false; up.down = true })
	o.advance(11 * time.Minute)
	mustHave(t, "stale metadata", m.want("stale", m.do(dave, "GET", "org/example/lib/maven-metadata.xml", nil), 200).body, "<version>1.0</version>")
	m.want("a cached jar, upstream down", m.do(dave, "GET", "org/example/lib/1.0/lib-1.0.jar", nil), 200)
	m.want("never fetched, upstream down", m.do(dave, "GET", "org/example/lib/2.0/lib-2.0.jar", nil), 503)
}

// TestPackageProxyConfusion: a name the org has is never served from an
// upstream, not even a version only the upstream has, whoever asks and
// whatever they may read; nor is npm's @acme scope, here or not; nor a
// name the org had and deleted; nor what an upstream's blocklist names.
func TestPackageProxyConfusion(t *testing.T) {
	t.Parallel()
	o := newPkgProxyRig(t, 0)
	up := o.up
	bob, dave := fixture.TokenBob, fixture.TokenDave
	evil := npmTarball(t, map[string]any{"name": "@acme/widgets", "version": "9.9.9"})
	up.set(func() {
		up.npm["@acme/widgets"] = map[string][]byte{"9.9.9": evil}
		up.npm["@acme/ghost"] = map[string][]byte{"1.0.0": evil}
		up.npm["evil-pkg"] = map[string][]byte{"1.0.0": evil}
		up.pypi["acme-widgets"] = map[string][]byte{"acme_widgets-9.9-py3-none-any.whl": pyWheel(t, "acme-widgets", "9.9", "py3-none-any")}
		up.pypi["acme-gone"] = map[string][]byte{"acme_gone-9.9.tar.gz": pySdist(t, "acme-gone", "9.9")}
		up.maven["com/acme/widgets"] = map[string][]byte{"2.0": []byte("PK evil")}
	})
	o.upstream("npm", "npmjs.org", client.SetPackageUpstream{Enabled: true, Blocked: &[]string{"evil-*"}})
	o.upstream("pypi", "pypi.org", client.SetPackageUpstream{Enabled: true})
	o.upstream("maven", "maven-central", client.SetPackageUpstream{Enabled: true})

	// npm: the org's scope, whether or not the org has the name.
	o.want("@acme/ghost", o.get(bob, "npm", "@acme%2fghost"), 404)
	o.want("@acme/ghost's tarball", o.get(bob, "npm", "@acme/ghost/-/ghost-1.0.0.tgz"), 404)
	o.npm().publish(bob, "@acme/widgets", "1.0.0", "latest", widgetsRepo, 201)
	doc := o.want("@acme/widgets", o.get(bob, "npm", "@acme%2fwidgets"), 200).json(t)
	if vs := versionsOf(doc); !slices.Equal(vs, []string{"1.0.0"}) {
		t.Errorf("versions %v", vs)
	}
	o.want("a version only upstream has", o.get(bob, "npm", "@acme/widgets/-/widgets-9.9.9.tgz"), 404)
	o.want("a member who can't read it", o.get(dave, "npm", "@acme%2fwidgets"), 404)
	o.want("blocked", o.get(dave, "npm", "evil-pkg"), 404)
	if n := up.count("/npm/@acme") + up.count("/npm/evil"); n != 0 {
		t.Fatalf("the upstream was asked for the org's scope: %v", up.hits)
	}

	// PyPI: a project the org has, in a private repo.
	p := o.pypi()
	p.upload(bob, p.dist("acme-widgets", "1.0", "py3-none-any", widgetsSource), 200)
	if page := p.project(bob, "acme-widgets"); len(page.Files) != 1 || page.Files[0].Filename != "acme_widgets-1.0-py3-none-any.whl" {
		t.Errorf("page: %+v", page)
	}
	p.get(bob, "files/acme-widgets/acme_widgets-9.9-py3-none-any.whl", "", 404)
	p.get(dave, "simple/acme-widgets/", "", 404)
	p.get(dave, "files/acme-widgets/acme_widgets-9.9-py3-none-any.whl", "", 404)
	// One it had: deleted, it's still the org's name.
	p.upload(bob, p.dist("acme-gone", "1.0", "sdist", widgetsSource), 200)
	d, err := o.as(fixture.TokenAlice).DeleteLibraryWithResponse(ctx, "acme", "widgets", "pypi", "acme-gone", nil)
	want(t, "delete acme-gone", d, err, 204)
	p.get(bob, "simple/acme-gone/", "", 404)
	p.get(bob, "files/acme-gone/acme_gone-9.9.tar.gz", "", 404)
	if n := up.count("/pypi/simple/acme-") + up.count("files:/f/acme-"); n != 0 {
		t.Fatalf("the upstream was asked for the org's projects: %v", up.hits)
	}

	// Maven: an artifact the org has.
	m := o.maven()
	m.release(bob, "1.0", widgetsSCM)
	md := m.want("metadata", m.do(bob, "GET", "com/acme/widgets/maven-metadata.xml", nil), 200)
	if strings.Contains(string(md.body), "2.0") {
		t.Errorf("metadata: %s", md.body)
	}
	m.want("a version only upstream has", m.do(bob, "GET", "com/acme/widgets/2.0/widgets-2.0.jar", nil), 404)
	m.want("its checksum", m.do(bob, "GET", "com/acme/widgets/2.0/widgets-2.0.jar.sha1", nil), 404)
	m.want("a member who can't read it", m.do(dave, "GET", "com/acme/widgets/2.0/widgets-2.0.jar", nil), 404)
	if n := up.count("/maven/com/acme"); n != 0 {
		t.Fatalf("the upstream was asked for the org's artifact: %v", up.hits)
	}
	// And Postgres refuses it too, past the door: the cache's functions
	// check the name themselves.
	if n := o.count(`SELECT count(*) FROM proxy_pkg_docs WHERE name LIKE '@acme/%' OR name LIKE 'acme-%' OR name LIKE 'com.acme:%'`); n != 0 {
		t.Fatalf("%d of the org's names cached", n)
	}
	st := &store.Store{Pool: o.harness.srv.DB.App}
	tx, _, err := st.Tx(ctx, store.Caller{PrincipalID: fixture.Dave}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var uid string
	if err := o.harness.srv.DB.Super.QueryRow(ctx, `SELECT id::text FROM package_upstreams WHERE format = 'pypi'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	put := `SELECT hagane_proxy_put_doc($1::uuid, $2, 'simple', '\x7b7d', '', '', '', 1000000, now())`
	if _, err := tx.Exec(ctx, put, uid, "someone-elses"); err != nil {
		t.Fatalf("hagane_proxy_put_doc of another name, as dave: %v", err)
	}
	if _, err := tx.Exec(ctx, put, uid, "acme-widgets"); !store.IsCode(err, "42501") {
		t.Errorf("hagane_proxy_put_doc of the org's name, as dave: %v", err)
	}
}

// TestPackageProxyWho: nobody signed in never makes Hagane fetch, not on
// an org whose repos are public either; nor does someone not in the org;
// a member's token without packages:read is refused, saying so.
func TestPackageProxyWho(t *testing.T) {
	t.Parallel()
	o := newPkgProxyRig(t, 0)
	up := o.up
	tgz := npmTarball(t, map[string]any{"name": "left-pad", "version": "1.0.0"})
	up.set(func() {
		up.npm["left-pad"] = map[string][]byte{"1.0.0": tgz}
		up.pypi["tiny-up"] = map[string][]byte{"tiny_up-1.0.tar.gz": pySdist(t, "tiny-up", "1.0")}
		up.maven["org/example/lib"] = map[string][]byte{"1.0": []byte("PK lib")}
	})
	for _, f := range []string{"npm", "pypi", "maven"} {
		o.upstream(f, map[string]string{"npm": "npmjs.org", "pypi": "pypi.org", "maven": "maven-central"}[f], client.SetPackageUpstream{Enabled: true})
	}
	for _, c := range []struct {
		who, token string
		npm, pypi, maven int
	}{
		{"nobody", "", 404, 404, 401},
		{"carol, not in acme", fixture.TokenCarol, 404, 404, 404},
		{"bob's token without packages:read", fixture.TokenBobReadOnly, 403, 403, 403},
	} {
		o.want(c.who+", npm", o.get(c.token, "npm", "left-pad"), c.npm)
		o.want(c.who+", npm's tarball", o.get(c.token, "npm", "left-pad/-/left-pad-1.0.0.tgz"), c.npm)
		o.want(c.who+", pypi", o.get(c.token, "pypi", "simple/tiny-up/"), c.pypi)
		o.want(c.who+", pypi's file", o.get(c.token, "pypi", "files/tiny-up/tiny_up-1.0.tar.gz"), c.pypi)
		o.want(c.who+", maven", o.get(c.token, "maven", "org/example/lib/1.0/lib-1.0.jar"), c.maven)
		o.want(c.who+", maven's metadata", o.get(c.token, "maven", "org/example/lib/maven-metadata.xml"), c.maven)
	}
	up.mu.Lock()
	hits := slices.Clone(up.hits)
	up.mu.Unlock()
	if len(hits) != 0 {
		t.Fatalf("the upstream was asked: %v", hits)
	}
	if a := o.get(fixture.TokenBobReadOnly, "npm", "left-pad"); !strings.Contains(string(a.body), "packages:read") {
		t.Errorf("the 403 doesn't say why: %s", a.body)
	}
	// Once a member has fetched it, nobody signed in still gets nothing.
	o.want("a member", o.get(fixture.TokenDave, "npm", "left-pad/-/left-pad-1.0.0.tgz"), 200)
	o.want("nobody, cached", o.get("", "npm", "left-pad/-/left-pad-1.0.0.tgz"), 404)
	o.want("carol, cached", o.get(fixture.TokenCarol, "npm", "left-pad/-/left-pad-1.0.0.tgz"), 404)
	// An upstream turned off serves nothing, its cache included.
	o.upstream("npm", "npmjs.org", client.SetPackageUpstream{Enabled: false})
	o.want("off", o.get(fixture.TokenDave, "npm", "left-pad/-/left-pad-1.0.0.tgz"), 404)
}

// TestPackageProxyExpiry: what nobody reads for the upstream's cache_days
// goes, its bytes to the collector; past the org's quota, files are
// served and not kept.
func TestPackageProxyExpiry(t *testing.T) {
	t.Parallel()
	o := newPkgProxyRig(t, 0)
	up := o.up
	tgz := npmTarball(t, map[string]any{"name": "left-pad", "version": "1.0.0"})
	up.set(func() {
		up.npm["left-pad"] = map[string][]byte{"1.0.0": tgz}
		up.npm["right-pad"] = map[string][]byte{"1.0.0": tgz}
		up.pypi["tiny-up"] = map[string][]byte{"tiny_up-1.0.tar.gz": pySdist(t, "tiny-up", "1.0")}
	})
	o.upstream("npm", "npmjs.org", client.SetPackageUpstream{Enabled: true, CacheDays: ptr(7)})
	o.upstream("pypi", "pypi.org", client.SetPackageUpstream{Enabled: true})
	dave := fixture.TokenDave
	o.want("left-pad", o.get(dave, "npm", "left-pad/-/left-pad-1.0.0.tgz"), 200)
	o.want("tiny-up", o.get(dave, "pypi", "files/tiny-up/tiny_up-1.0.tar.gz"), 200)
	o.advance(5 * 24 * time.Hour)
	o.want("right-pad", o.get(dave, "npm", "right-pad/-/right-pad-1.0.0.tgz"), 200)
	o.advance(3 * 24 * time.Hour) // left-pad unread for 8 days, right-pad for 3, tiny-up for 8 of its 30
	if _, err := o.srv.RetainPackages(ctx); err != nil {
		t.Fatal(err)
	}
	if n := o.count(`SELECT count(*) FROM proxy_pkg_files WHERE name = 'left-pad'`) + o.count(`SELECT count(*) FROM proxy_pkg_docs WHERE name = 'left-pad'`); n != 0 {
		t.Errorf("left-pad kept: %d", n)
	}
	if o.count(`SELECT count(*) FROM proxy_pkg_files WHERE name IN ('right-pad', 'tiny-up')`) != 2 {
		t.Error("right-pad or tiny-up went")
	}
	if n := o.count(`SELECT count(*) FROM blob_garbage WHERE key LIKE 'proxy/npm/%'`); n != 1 {
		t.Errorf("%d blobs for the collector", n)
	}
	// Fetched again, as a cache's miss.
	o.want("left-pad again", o.get(dave, "npm", "left-pad/-/left-pad-1.0.0.tgz"), 200)

	small := newPkgProxyRig(t, 64)
	small.up.set(func() { small.up.npm["left-pad"] = map[string][]byte{"1.0.0": tgz} })
	small.upstream("npm", "npmjs.org", client.SetPackageUpstream{Enabled: true})
	for range 2 {
		if b := small.want("over quota", small.get(dave, "npm", "left-pad/-/left-pad-1.0.0.tgz"), 200).body; string(b) != string(tgz) {
			t.Fatal("over quota, not the upstream's")
		}
	}
	if n := small.count(`SELECT count(*) FROM proxy_pkg_files`) + small.count(`SELECT count(*) FROM proxy_pkg_docs`); n != 0 {
		t.Errorf("%d kept over the quota", n)
	}
	if small.up.count("/npm/left-pad/-/") != 2 {
		t.Errorf("passed through %d times", small.up.count("/npm/left-pad/-/"))
	}
}
