package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/attest/attestkey"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

const distributionConfig = `version: 0.1
storage:
  filesystem: {rootdirectory: /var/lib/registry}
  delete: {enabled: true}
http: {addr: ":5000", relativeurls: true, secret: test}
auth:
  token:
    realm: http://unused.invalid/
    service: distribution
    issuer: hagane-registry
    jwks: /jwks.json
    signingalgorithms: [ES256]
`

// faults breaks the door's requests to the storage registry.
type faults struct {
	http.RoundTripper
	mu sync.Mutex
	// after, when set, sees each answer; its error is the door's.
	after func(*http.Request, *http.Response) error
}

func (f *faults) set(after func(*http.Request, *http.Response) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.after = after
}

func (f *faults) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := f.RoundTripper.RoundTrip(r)
	f.mu.Lock()
	after := f.after
	f.mu.Unlock()
	if err == nil && after != nil {
		if err := after(r, res); err != nil {
			_ = res.Body.Close()
			return nil, err
		}
	}
	return res, err
}

// ociRig is a server with CNCF distribution behind its door.
type ociRig struct {
	*harness
	t       *testing.T
	url     string
	srv     *server.Server
	storage *url.URL
	keys    *issuer.Issuer
	faults  *faults
}

func newOCI(t *testing.T, h *harness, quota int64) *ociRig {
	t.Helper()
	return newOCIWith(t, h, quota, "")
}

// newOCIWith is newOCI with distribution's storage in bucket, a directory
// here, when it isn't "": the collector's (R4), which deletes there.
func newOCIWith(t *testing.T, h *harness, quota int64, bucket string) *ociRig {
	t.Helper()
	return newOCIOpts(t, h, quota, bucket, nil)
}

// newOCIKeys is newOCIWith whose server signs attestations with keys
// (attest_test.go), when they aren't nil.
func newOCIKeys(t *testing.T, h *harness, quota int64, bucket string, attestKeys *attestkey.Keyring) *ociRig {
	return newOCIOpts(t, h, quota, bucket, func(o *server.Options) { o.Attest = attestKeys })
}

// newOCIOpts is newOCIWith whose server's options also changes.
func newOCIOpts(t *testing.T, h *harness, quota int64, bucket string, also func(*server.Options)) *ociRig {
	t.Helper()
	// Storage checks the door's tokens by the real clock.
	keys := issuer.New(h.srv.DB.App, issuer.Options{URL: server.RegistryIssuer, Trail: true,
		Keys: issuer.NewDBKeysFor(h.srv.DB.App, nil, issuer.PurposeRegistry, "ES256")})
	if err := keys.Init(ctx); err != nil {
		t.Fatal(err)
	}
	set, err := keys.JWKS(ctx)
	if err != nil {
		t.Fatal(err)
	}
	jwks, _ := json.Marshal(set)
	image := os.Getenv("HAGANE_TEST_REGISTRY_IMAGE")
	if image == "" {
		image = "registry:3.1.5"
	}
	opts := []testcontainers.ContainerCustomizer{}
	if bucket != "" {
		// As this user, so that the files it writes are ours to delete.
		opts = append(opts, testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.Binds = append(hc.Binds, bucket+":/var/lib/registry")
		}), testcontainers.WithConfigModifier(func(c *container.Config) { c.User = fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()) }))
	}
	ctr, err := testcontainers.Run(ctx, image, append(opts, testcontainers.WithCmd("serve", "/config.yml"),
		testcontainers.WithFiles(
			testcontainers.ContainerFile{Reader: strings.NewReader(distributionConfig), ContainerFilePath: "/config.yml", FileMode: 0o644},
			testcontainers.ContainerFile{Reader: bytes.NewReader(jwks), ContainerFilePath: "/jwks.json", FileMode: 0o644}),
		testcontainers.WithExposedPorts("5000/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/").WithPort("5000/tcp").WithStartupTimeout(2*time.Minute)))...)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("distribution: %v", err)
		}
		t.Skipf("no distribution: %v", err)
	}
	ep, err := ctr.PortEndpoint(ctx, "5000/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	storage, err := url.Parse(ep)
	if err != nil {
		t.Fatal(err)
	}
	is := issuer.New(h.srv.DB.App, issuer.Options{URL: "https://hagane.test", Now: func() time.Time { return fixture.Now }})
	if err := is.Init(ctx); err != nil {
		t.Fatal(err)
	}
	f := &faults{RoundTripper: &http.Transport{DisableCompression: true}}
	var dir blobstore.Store
	if bucket != "" {
		if dir, err = blobstore.NewDir(bucket); err != nil {
			t.Fatal(err)
		}
	}
	o := &ociRig{harness: h, t: t, storage: storage, keys: keys, faults: f}
	mux := http.NewServeMux()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.srv.ServesRegistry(r) {
			o.srv.Registry().ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	o.url = ts.URL
	so := server.Options{Now: func() time.Time { return fixture.Now }, BaseURL: ts.URL,
		Issuer: is, Registry: server.RegistryOptions{Storage: storage, Keys: keys, Quota: quota, Transport: f, Bucket: dir, CollectGrace: -1}}
	if also != nil {
		also(&so)
	}
	o.srv = server.NewServer(&store.Store{Pool: h.srv.DB.App}, h.srv.Git, so)
	mux.Handle(server.RegistryTokenPath, o.srv.RegistryToken())
	mux.Handle(server.AttestationKeysPath, o.srv.AttestationKeys())
	mux.Handle("/api/", checkPerms(t, h.srv.DB, newConformance(t).wrap(server.New(o.srv))))
	return o
}

type ociAnswer struct {
	code int
	body string
	head http.Header
}

// send makes a request with bearer (a registry token), following nothing.
func (o *ociRig) send(bearer, method, path, contentType, body string) ociAnswer {
	o.t.Helper()
	r, err := http.NewRequest(method, o.url+path, strings.NewReader(body))
	if err != nil {
		o.t.Fatal(err)
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(r)
	if err != nil {
		o.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		o.t.Fatal(err)
	}
	return ociAnswer{res.StatusCode, string(b), res.Header}
}

// login trades secret for a registry token; code is the answer's.
func (o *ociRig) login(secret string, scopes ...string) (token string, code int) {
	o.t.Helper()
	r, _ := http.NewRequest("GET", o.url+server.RegistryTokenPath+"?"+url.Values{"service": {"x"}, "scope": scopes}.Encode(), nil)
	if secret != "" {
		r.SetBasicAuth("whoever", secret)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		o.t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Token   string
		Expires int `json:"expires_in"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	if res.StatusCode == 200 && out.Expires != 900 {
		o.t.Fatalf("expires_in %d", out.Expires)
	}
	return out.Token, res.StatusCode
}

func pushTo(name string) string { return "repository:" + name + ":pull,push" }

// tok is login that has to work.
func (o *ociRig) tok(secret string, scopes ...string) string {
	o.t.Helper()
	t, code := o.login(secret, scopes...)
	if code != 200 {
		o.t.Fatalf("a token: %d", code)
	}
	return t
}

func (o *ociRig) want(what string, a ociAnswer, code int) ociAnswer {
	o.t.Helper()
	if a.code != code {
		o.t.Fatalf("%s: %d %s, want %d", what, a.code, a.body, code)
	}
	return a
}

func digestOf(s string) string {
	b := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(b[:])
}

// blob uploads content in two requests and gives the last one's answer.
func (o *ociRig) blob(bearer, name, content string) ociAnswer {
	o.t.Helper()
	a := o.send(bearer, "POST", "/v2/"+name+"/blobs/uploads/", "", "")
	if a.code != 202 {
		return a
	}
	loc := a.head.Get("Location")
	if !strings.HasPrefix(loc, "/v2/"+name+"/blobs/uploads/") {
		o.t.Fatalf("Location %q", loc)
	}
	half := len(content) / 2
	a = o.want("a chunk", o.send(bearer, "PATCH", loc, "application/octet-stream", content[:half]), 202)
	loc = a.head.Get("Location")
	return o.send(bearer, "PUT", loc+"&digest="+digestOf(content), "application/octet-stream", content[half:])
}

const (
	mtImage = "application/vnd.oci.image.manifest.v1+json"
	mtIndex = "application/vnd.oci.image.index.v1+json"
)

func imageOf(config string, layers ...string) string {
	d := func(s string) map[string]any {
		return map[string]any{"mediaType": "application/octet-stream", "digest": digestOf(s), "size": len(s)}
	}
	l := []any{}
	for _, x := range layers {
		l = append(l, d(x))
	}
	b, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mtImage, "config": d(config), "layers": l})
	return string(b)
}

// push pushes an image of one layer, and gives its manifest.
func (o *ociRig) push(bearer, name, ref, layer string) string {
	o.t.Helper()
	o.want("the config", o.blob(bearer, name, "{}"), 201)
	o.want("the layer", o.blob(bearer, name, layer), 201)
	m := imageOf("{}", layer)
	if ref == "" {
		ref = digestOf(m)
	}
	a := o.want("the manifest", o.send(bearer, "PUT", "/v2/"+name+"/manifests/"+ref, mtImage, m), 201)
	if a.head.Get("Docker-Content-Digest") != digestOf(m) {
		o.t.Fatalf("digest %q", a.head.Get("Docker-Content-Digest"))
	}
	return m
}

func (o *ociRig) n(query string, args ...any) (n int) {
	o.t.Helper()
	if err := o.harness.srv.DB.Super.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		o.t.Fatal(err)
	}
	return n
}

func (o *ociRig) exec(query string, args ...any) {
	o.t.Helper()
	if _, err := o.harness.srv.DB.Super.Exec(ctx, query, args...); err != nil {
		o.t.Fatal(err)
	}
}

// credential is a token of p's with scope's permissions.
func (o *ociRig) credential(p, secret string, perms []string) {
	o.t.Helper()
	o.exec(`INSERT INTO credentials (principal_id, kind, secret_hash, permissions) VALUES ($1, 'token', $2, $3)`, p, fixture.Hash(secret), perms)
}

// as is the API of the server with the registry.
func (o *ociRig) as(token string) *client.ClientWithResponses {
	o.t.Helper()
	c, err := client.NewClientWithResponses(o.url+"/api/v1", client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+token)
		return nil
	}))
	if err != nil {
		o.t.Fatal(err)
	}
	return c
}

// stored is what the storage registry itself answers for a manifest.
func (o *ociRig) stored(inner, ref string) int {
	o.t.Helper()
	tok, _, err := o.keys.Sign(ctx, issuer.Token{Subject: "hagane", Audience: server.RegistryStorageAudience, TTL: time.Minute,
		Claims: map[string]any{"access": []any{map[string]any{"type": "repository", "name": inner, "actions": []string{"pull"}}}}})
	if err != nil {
		o.t.Fatal(err)
	}
	r, _ := http.NewRequest("GET", o.storage.String()+"/v2/"+inner+"/manifests/"+ref, nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header["Accept"] = []string{mtImage, mtIndex}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		o.t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

const (
	ociW = "acme/widgets" // private
	ociS = "acme/site"    // public
)

// TestRegistry: a push and a pull, by those who may, and nobody else.
func TestRegistry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	alice, bob, carol, dave := fixture.TokenAlice, fixture.TokenBob, fixture.TokenCarol, fixture.TokenDave
	o.credential(fixture.Bob, "bob-rw", specmeta.Scopes["packages:write"])
	o.credential(fixture.Bob, "bob-r", specmeta.Scopes["packages:read"])
	o.credential(fixture.Bob, "bob-code", specmeta.Scopes["repo:write"])

	// Without a token, where to get one.
	a := o.want("no token", o.send("", "GET", "/v2/", "", ""), 401)
	if c := a.head.Get("WWW-Authenticate"); c != `Bearer realm="`+o.url+`/api/registry/token",service="hagane-registry"` {
		t.Fatalf("challenge %s", c)
	}
	a = o.want("no token", o.send("", "GET", "/v2/"+ociW+"/manifests/latest", "", ""), 401)
	if c := a.head.Get("WWW-Authenticate"); !strings.Contains(c, `scope="repository:acme/widgets:pull"`) {
		t.Fatalf("challenge %s", c)
	}
	missing := o.want("no token, no repo", o.send("", "GET", "/v2/acme/nothing/manifests/latest", "", ""), 401)
	if missing.body != a.body {
		t.Error("a repo that isn't there looks different")
	}
	o.want("a login", o.send(o.tok("bob-rw"), "GET", "/v2/", "", ""), 200)
	for what, secret := range map[string]string{"a wrong password": "nope", "a session": "sess-alice", "a gitdb token": "gdb_x"} {
		if _, code := o.login(secret, pushTo(ociW)); code != 401 {
			t.Errorf("%s: %d", what, code)
		}
	}
	res, err := http.Post(o.url+server.RegistryTokenPath, "application/x-www-form-urlencoded", strings.NewReader("grant_type=password"))
	if err != nil || res.StatusCode != 405 {
		t.Errorf("POST for a token: %v %v", res, err)
	}

	w := o.tok("bob-rw", pushTo(ociW))
	m := o.push(w, ociW, "v1", strings.Repeat("layer one ", 1000))
	d := digestOf(m)
	for _, ref := range []string{"v1", d} {
		a = o.want("pull "+ref, o.send(o.tok("bob-r", pushTo(ociW)), "GET", "/v2/"+ociW+"/manifests/"+ref, "", ""), 200)
		if a.body != m || a.head.Get("Docker-Content-Digest") != d || a.head.Get("Content-Type") != mtImage {
			t.Fatalf("pulled %v", a)
		}
	}
	layer := digestOf(strings.Repeat("layer one ", 1000))
	if a = o.want("a layer", o.send(w, "GET", "/v2/"+ociW+"/blobs/"+layer, "", ""), 200); digestOf(a.body) != layer {
		t.Error("other bytes")
	}
	if n := o.n(`SELECT size FROM package_blobs WHERE digest = $1`, layer); n != 10000 {
		t.Errorf("a size of %d", n)
	}
	o.want("a layer that isn't there", o.send(w, "HEAD", "/v2/"+ociW+"/blobs/"+digestOf("x"), "", ""), 404)
	o.want("a tag that isn't there", o.send(w, "GET", "/v2/"+ociW+"/manifests/v2", "", ""), 404)

	// Who may what. A token has what was asked for and allowed; and the
	// door asks for more than the token.
	reader := o.tok("bob-r", pushTo(ociW))
	o.want("a push, read only", o.send(reader, "POST", "/v2/"+ociW+"/blobs/uploads/", "", ""), 403)
	o.want("a manifest, read only", o.send(reader, "PUT", "/v2/"+ociW+"/manifests/v1", mtImage, m), 403)
	o.want("code's scope isn't packages'", o.send(o.tok("bob-code", pushTo(ociW)), "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 403)
	narrow := o.tok("bob-rw", "repository:"+ociW+":pull")
	a = o.want("a token for less", o.send(narrow, "POST", "/v2/"+ociW+"/blobs/uploads/", "", ""), 401)
	if c := a.head.Get("WWW-Authenticate"); !strings.Contains(c, `error="insufficient_scope"`) || !strings.Contains(c, "pull,push") {
		t.Errorf("challenge %s", c)
	}
	for who, secret := range map[string]string{"carol": carol, "dave": dave} {
		o.want(who+" and a private repo", o.send(o.tok(secret, pushTo(ociW)), "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 404)
	}
	o.want("no one and a private repo", o.send(o.tok("", pushTo(ociW)), "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 401)

	// Public.
	o.push(o.tok(alice, pushTo(ociS+"/web/app")), ociS+"/web/app", "latest", "public")
	anyone := o.tok("", pushTo(ociS+"/web/app"))
	o.want("anyone pulls", o.send(anyone, "GET", "/v2/"+ociS+"/web/app/manifests/latest", "", ""), 200)
	o.want("anyone pushes", o.send(anyone, "PUT", "/v2/"+ociS+"/web/app/manifests/latest", mtImage, m), 401)
	o.want("dave pushes", o.send(o.tok(dave, pushTo(ociS)), "PUT", "/v2/"+ociS+"/manifests/latest", mtImage, m), 403)

	// The audit log and the outbox have both pushes, and an unchanged one
	// adds nothing.
	audits := func() (out []string) {
		for _, x := range h.srv.Audit(t) {
			if strings.HasPrefix(x.Event, "package.") {
				out = append(out, x.Event+" "+x.Actor)
			}
		}
		return out
	}
	wantAudit := []string{"package.published bob", "package.tagged bob", "package.published alice", "package.tagged alice"}
	if got := audits(); !slices.Equal(got, wantAudit) {
		t.Errorf("audit %v", got)
	}
	o.push(w, ociW, "v1", strings.Repeat("layer one ", 1000))
	if got := audits(); !slices.Equal(got, wantAudit) {
		t.Errorf("audit, unchanged %v", got)
	}
	if n := o.n(`SELECT count(*) FROM events WHERE type LIKE 'package.%' AND perm = 'repo.packages.read'`); n != 4 {
		t.Errorf("%d events", n)
	}
	// A tag that moves says from where.
	o.push(w, ociW, "v1", "layer two")
	if last := h.srv.Last(t); last.Event != "package.tagged" || last.Detail["previous"] != d {
		t.Errorf("moved: %+v", last)
	}

	// Its state changes under a token that's still good.
	al := h.as(alice)
	up := func(name string, c client.UpdateRepository) {
		t.Helper()
		g, err := al.GetRepositoryWithResponse(ctx, "acme", name)
		want(t, "get", g, err, 200)
		r, err := al.UpdateRepositoryWithResponse(ctx, "acme", name, &client.UpdateRepositoryParams{IfMatch: ptr(g.HTTPResponse.Header.Get("ETag"))}, c)
		want(t, "update", r, err, 200)
	}
	up("widgets", client.UpdateRepository{Archived: ptr(true)})
	o.want("a push, archived", o.send(w, "POST", "/v2/"+ociW+"/blobs/uploads/", "", ""), 403)
	o.want("a pull, archived", o.send(w, "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 200)
	up("widgets", client.UpdateRepository{Archived: ptr(false)})

	// A rename keeps the images, and whoever takes the name gets none.
	up("widgets", client.UpdateRepository{Name: ptr("gadgets")})
	g := o.tok(bob, pushTo("acme/gadgets"))
	o.want("under the new name", o.send(g, "GET", "/v2/acme/gadgets/manifests/v1", "", ""), 200)
	c, err := al.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateRepository{Name: "widgets"})
	want(t, "the old name", c, err, 201)
	at := o.tok(alice, pushTo(ociW), pushTo("acme/gadgets"))
	o.want("the new repo's image", o.send(at, "GET", "/v2/"+ociW+"/manifests/"+d, "", ""), 404)
	o.want("the new repo's layer", o.send(at, "GET", "/v2/"+ociW+"/blobs/"+layer, "", ""), 404)
	o.want("the new repo's tags", o.send(at, "GET", "/v2/"+ociW+"/tags/list", "", ""), 404)

	// Revoked, a token stops at the next request.
	o.exec(`UPDATE credentials SET revoked_at = $2 WHERE secret_hash = $1`, fixture.Hash("bob-rw"), fixture.Now)
	o.want("revoked", o.send(o.tok("bob-r"), "GET", "/v2/", "", ""), 200)
	o.want("revoked", o.send(w, "GET", "/v2/", "", ""), 401)
	o.want("revoked", o.send(w, "GET", "/v2/acme/gadgets/manifests/v1", "", ""), 401)
	// Deleted, a repo has nothing.
	dl, err := al.DeleteRepositoryWithResponse(ctx, "acme", "gadgets")
	want(t, "delete", dl, err, 204)
	o.want("deleted", o.send(at, "GET", "/v2/acme/gadgets/manifests/v1", "", ""), 404)
}

// TestRegistryPaths: no path reaches another repo's packages, at the door
// or, with its check gone, at the storage registry.
func TestRegistryPaths(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	secretLayer := "a layer of widgets"
	m := o.push(o.tok(fixture.TokenBob, pushTo(ociW)), ociW, "v1", secretLayer)
	inner := "/v2/r/" + fixture.RepoWidgets
	c := o.tok(fixture.TokenCarol, pushTo(ociS), pushTo(ociW), "repository:r/"+fixture.RepoWidgets+":pull", "registry:catalog:*")
	for _, p := range []string{
		"/v2/_catalog", "/v2/" + ociW + "/manifests/v1", "/v2/ACME/widgets/manifests/v1", "/v2/acme%2Fwidgets/manifests/v1",
		"/v2/acme/site/../widgets/manifests/v1", "/v2/acme/site/%2e%2e/widgets/manifests/v1", "/v2//acme/widgets/manifests/v1",
		"/v2/acme/site/manifests/../../widgets/manifests/v1", "/v2/acme/site/manifests/..%2F..%2Fwidgets%2Fmanifests%2Fv1",
		inner + "/manifests/v1", inner + "/manifests/" + digestOf(m), inner + "/manifests/m-" + digestOf(m)[7:],
		inner + "/blobs/" + digestOf(secretLayer), "/v2/acme/site/blobs/" + digestOf(secretLayer), "/v2/acme/site/manifests/" + digestOf(m),
		"/v2/acme/site/manifests/m-" + digestOf(m)[7:], "/v2/acme/site/blobs/uploads/..%2f..%2f..%2fmanifests",
	} {
		if a := o.send(c, "GET", p, "", ""); a.code < 400 || strings.Contains(a.body, digestOf(secretLayer)) {
			t.Errorf("%s: %d %s", p, a.code, a.body)
		}
	}
	// The private tag isn't one of the repo's.
	b := o.tok(fixture.TokenBob, pushTo(ociW))
	o.want("the private tag", o.send(b, "GET", "/v2/"+ociW+"/manifests/m-"+digestOf(m)[7:], "", ""), 404)
	if a := o.want("tags", o.send(b, "GET", "/v2/"+ociW+"/tags/list", "", ""), 200); !strings.Contains(a.body, `"tags":["v1"]`) {
		t.Error(a.body)
	}

	// A token of the door's for one repo gets nowhere else.
	tok, _, err := o.keys.Sign(ctx, issuer.Token{Subject: "hagane", Audience: server.RegistryStorageAudience, TTL: time.Minute,
		Claims: map[string]any{"access": []any{map[string]any{"type": "repository", "name": "r/" + fixture.RepoSite, "actions": []string{"pull", "push"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	at := func(bearer, method, path string) int {
		r, _ := http.NewRequest(method, o.storage.String()+path, nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if code := at(tok, "GET", "/v2/r/"+fixture.RepoSite+"/tags/list"); code != 404 {
		t.Errorf("its own: %d", code) // let in: there's just nothing there
	}
	for _, x := range [][2]string{{"GET", inner + "/tags/list"}, {"GET", inner + "/manifests/" + digestOf(m)}, {"GET", "/v2/_catalog"},
		{"DELETE", "/v2/r/" + fixture.RepoSite + "/manifests/" + digestOf(m)}, {"POST", inner + "/blobs/uploads/"}} {
		if code := at(tok, x[0], x[1]); code != 401 {
			t.Errorf("%s %s: %d", x[0], x[1], code)
		}
		if code := at(b, x[0], x[1]); code != 401 {
			t.Errorf("a client's token, %s %s: %d", x[0], x[1], code)
		}
	}
}

// TestRegistryMounts: a layer is taken from another repo only by who may
// pull it there, and a refusal looks like a layer that isn't there.
func TestRegistryMounts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	layer := "a private layer"
	o.push(o.tok(fixture.TokenBob, pushTo(ociW)), ociW, "v1", layer)
	o.credential(fixture.Alice, "alice-site", specmeta.Scopes["packages:write"])
	mount := func(bearer, from, digest string) ociAnswer {
		t.Helper()
		return o.send(bearer, "POST", "/v2/"+ociS+"/blobs/uploads/?mount="+digest+"&from="+from, "", "")
	}
	shape := func(a ociAnswer) string {
		var keys []string
		for k := range a.head {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		loc, _, _ := strings.Cut(a.head.Get("Location"), "uploads/")
		return fmt.Sprint(a.code, a.body, keys, loc)
	}
	only := o.tok("alice-site", pushTo(ociS)) // may pull widgets, but this token wasn't asked to
	ref := shape(mount(only, ociW, digestOf("nothing")))
	for what, a := range map[string]ociAnswer{"not in the token": mount(only, ociW, digestOf(layer)), "no such repo": mount(only, "acme/none", digestOf(layer)),
		"not a name": mount(only, "../x", digestOf(layer))} {
		if got := shape(a); a.code != 202 || got != ref {
			t.Errorf("%s: %s, want %s", what, got, ref)
		}
	}
	o.want("not mounted", o.send(only, "HEAD", "/v2/"+ociS+"/blobs/"+digestOf(layer), "", ""), 404)
	both := o.tok("alice-site", pushTo(ociS), "repository:"+ociW+":pull")
	o.want("mounted", mount(both, ociW, digestOf(layer)), 201)
	o.want("there", o.send(only, "HEAD", "/v2/"+ociS+"/blobs/"+digestOf(layer), "", ""), 200)
	if n := o.n(`SELECT size FROM package_blobs WHERE repo_id = $1`, fixture.RepoSite); n != len(layer) {
		t.Errorf("a size of %d", n)
	}
}

// TestRegistryListings: tags by the page, an index and its manifests, and
// referrers.
func TestRegistryListings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	name := ociW + "/api"
	b := o.tok(fixture.TokenBob, pushTo(name))
	m := o.push(b, name, "c", "layer")
	for _, tag := range []string{"a", "B", "d"} {
		o.want(tag, o.send(b, "PUT", "/v2/"+name+"/manifests/"+tag, mtImage, m), 201)
	}
	a := o.want("tags", o.send(b, "GET", "/v2/"+name+"/tags/list?n=3", "", ""), 200)
	if !strings.Contains(a.body, `"tags":["B","a","c"]`) || a.head.Get("Link") != `</v2/acme/widgets/api/tags/list?last=c&n=3>; rel="next"` {
		t.Errorf("%s %s", a.body, a.head.Get("Link"))
	}
	a = o.want("more", o.send(b, "GET", "/v2/"+name+"/tags/list?last=c&n=3", "", ""), 200)
	if !strings.Contains(a.body, `"tags":["d"]`) || a.head.Get("Link") != "" {
		t.Errorf("%s %s", a.body, a.head.Get("Link"))
	}
	o.want("bad n", o.send(b, "GET", "/v2/"+name+"/tags/list?n=x", "", ""), 400)

	index := func(d string) string {
		return fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[{"mediaType":%q,"digest":%q,"size":%d}]}`, mtIndex, mtImage, d, len(m))
	}
	o.want("an index", o.send(b, "PUT", "/v2/"+name+"/manifests/multi", mtIndex, index(digestOf(m))), 201)
	o.want("an index of nothing", o.send(b, "PUT", "/v2/"+name+"/manifests/multi", mtIndex, index(digestOf("x"))), 400)
	o.want("another image's", o.send(o.tok(fixture.TokenBob, pushTo(ociW)), "PUT", "/v2/"+ociW+"/manifests/multi", mtIndex, index(digestOf(m))), 400)

	sig := strings.TrimSuffix(m, "}") + fmt.Sprintf(`,"artifactType":"application/x.sig","annotations":{"k":"v"},"subject":{"mediaType":%q,"digest":%q,"size":%d}}`,
		mtImage, digestOf(m), len(m))
	a = o.want("a signature", o.send(b, "PUT", "/v2/"+name+"/manifests/"+digestOf(sig), mtImage, sig), 201)
	if a.head.Get("OCI-Subject") != digestOf(m) {
		t.Errorf("OCI-Subject %q", a.head.Get("OCI-Subject"))
	}
	for query, n := range map[string]int{"": 1, "?artifactType=application/x.sig": 1, "?artifactType=other": 0} {
		a = o.want("referrers", o.send(b, "GET", "/v2/"+name+"/referrers/"+digestOf(m)+query, "", ""), 200)
		var out struct {
			Manifests []struct {
				Digest, ArtifactType string
				Annotations          map[string]string
			}
		}
		if err := json.Unmarshal([]byte(a.body), &out); err != nil || len(out.Manifests) != n || a.head.Get("Content-Type") != mtIndex {
			t.Fatalf("referrers%s: %s", query, a.body)
		}
		if n == 1 && (out.Manifests[0].Digest != digestOf(sig) || out.Manifests[0].Annotations["k"] != "v") {
			t.Errorf("%s", a.body)
		}
	}

	// Clients read 4 MiB: a page of big ones is short, and says there's more.
	for i := range 6 {
		big := strings.Replace(sig, `"v"`, fmt.Sprintf(`"%d%s"`, i, strings.Repeat("x", 500<<10)), 1)
		o.want("a big one", o.send(b, "PUT", "/v2/"+name+"/manifests/"+digestOf(big), mtImage, big), 201)
	}
	seen, path := 0, "/v2/"+name+"/referrers/"+digestOf(m)
	for pages := 0; path != ""; pages++ {
		a = o.want("a page", o.send(b, "GET", path, "", ""), 200)
		if len(a.body) > 4<<20 || pages > 6 {
			t.Fatalf("page %d of %d bytes", pages, len(a.body))
		}
		seen += strings.Count(a.body, `"digest"`)
		path, _, _ = strings.Cut(strings.TrimPrefix(a.head.Get("Link"), "<"), ">")
	}
	if seen != 7 {
		t.Errorf("%d referrers", seen)
	}
	big := strings.Replace(sig, `"v"`, `"`+strings.Repeat("x", 513<<10)+`"`, 1)
	o.want("too many annotations", o.send(b, "PUT", "/v2/"+name+"/manifests/"+digestOf(big), mtImage, big), 400)

	for what, x := range map[string][3]string{
		"a digest that isn't its own":   {digestOf("x"), mtImage, m},
		"not JSON":                      {"t", mtImage, "{"},
		"a type that isn't an image's":  {"t", "text/plain", m},
		"another type inside":           {"t", mtIndex, m},
		"a layer that wasn't uploaded":  {"t", mtImage, imageOf("{}", "never sent")},
		"a digest of another algorithm": {"t", mtImage, strings.Replace(m, "sha256:", "sha512:", 1)},
		"not a tag":                     {"-t", mtImage, m},
	} {
		if a := o.send(b, "PUT", "/v2/"+name+"/manifests/"+x[0], x[1], x[2]); a.code != 400 {
			t.Errorf("%s: %d %s", what, a.code, a.body)
		}
	}
	o.want("too big", o.send(b, "PUT", "/v2/"+name+"/manifests/t", mtImage, strings.Repeat(" ", 4<<20)+m), 413)
	o.want("deleting", o.send(b, "DELETE", "/v2/"+name+"/manifests/c", "", ""), 405)
}

// TestRegistryQuota: no upload passes the quota, however it's sent, and an
// image that's here may be tagged with none left.
func TestRegistryQuota(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 2000)
	b := o.tok(fixture.TokenBob, pushTo(ociW))
	m := o.push(b, ociW, "v1", strings.Repeat("a", 900)) // some 1300, with the manifest
	past := strings.Repeat("b", 900)
	o.want("past it in the last request", o.blob(b, ociW, past), 403)
	loc := o.want("an upload", o.send(b, "POST", "/v2/"+ociW+"/blobs/uploads/", "", ""), 202).head.Get("Location")
	o.want("past it in one", o.send(b, "PATCH", loc, "application/octet-stream", past), 403)
	r, _ := http.NewRequest("PATCH", o.url+loc, io.MultiReader(strings.NewReader(past), strings.NewReader(past))) // no Content-Length
	r.Header.Set("Authorization", "Bearer "+b)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 403 {
		t.Errorf("past it, of a length not told: %d", res.StatusCode)
	}
	if n := o.n(`SELECT count(*) FROM package_blobs WHERE digest = $1`, digestOf(past)); n != 0 {
		t.Error("it was recorded")
	}

	fits := strings.Repeat("c", 690-len(m)+400)
	o.want("one that fits", o.blob(b, ociW, fits), 201)
	o.want("its manifest doesn't", o.send(b, "PUT", "/v2/"+ociW+"/manifests/v2", mtImage, imageOf("{}", fits)), 403)
	o.want("a tag", o.send(b, "PUT", "/v2/"+ociW+"/manifests/v1.0", mtImage, m), 201)
	o.want("a pull", o.send(b, "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 200)

	// The operator forgets what no image has, a day on.
	forget := func(at time.Time) int64 {
		n, err := db.New(h.srv.DB.Super).PackageForgetBlobs(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := forget(fixture.Now.Add(time.Hour)); n != 0 {
		t.Errorf("forgot %d at once", n)
	}
	if n := forget(fixture.Now.Add(25 * time.Hour)); n != 1 {
		t.Errorf("forgot %d", n)
	}
	o.want("a pull", o.send(b, "GET", "/v2/"+ociW+"/blobs/"+digestOf(strings.Repeat("a", 900)), "", ""), 200)
}

// TestRegistryUploads: an upload can be asked about, and cancelled.
func TestRegistryUploads(t *testing.T) {
	t.Parallel()
	o := newOCI(t, newHarness(t), 0)
	b := o.tok(fixture.TokenBob, pushTo(ociW))
	loc := o.want("start", o.send(b, "POST", "/v2/"+ociW+"/blobs/uploads/", "", ""), 202).head.Get("Location")
	loc = o.want("a chunk", o.send(b, "PATCH", loc, "application/octet-stream", "12345"), 202).head.Get("Location")
	if a := o.want("how far", o.send(b, "GET", loc, "", ""), 204); a.head.Get("Range") != "0-4" {
		t.Errorf("Range %q", a.head.Get("Range"))
	}
	o.want("a reader cancels", o.send(o.tok(fixture.TokenDave, pushTo(ociW)), "DELETE", loc, "", ""), 404)
	o.want("cancel", o.send(b, "DELETE", loc, "", ""), 204)
	o.want("gone", o.send(b, "PATCH", loc, "application/octet-stream", "6"), 404)
}

// TestRegistryPurge: a purged repo's manifests go from the storage
// registry, private tags and all, so that its collector frees the rest.
func TestRegistryPurge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	name := ociW + "/api"
	b := o.tok(fixture.TokenBob, pushTo(name))
	m := o.push(b, name, "v1", "one")
	o.push(b, name, "v2", "two")
	inner := "r/" + fixture.RepoWidgets + "/api"
	stored := func(path string) int { return o.stored(inner, path) }
	if stored("m-"+digestOf(m)[7:]) != 200 {
		t.Fatal("it isn't under its private tag")
	}
	if err := o.srv.PackageGarbage(ctx); err != nil {
		t.Fatal(err)
	}
	o.exec(`UPDATE repos SET deleted_at = $2 WHERE id = $1`, fixture.RepoWidgets, fixture.Now)
	if ok := o.n(`SELECT hagane_purge_repo($1, $2)::int`, fixture.RepoWidgets, fixture.Now); ok != 1 {
		t.Fatal("not purged")
	}
	if n := o.n(`SELECT count(*) FROM package_garbage`); n != 2 {
		t.Fatalf("%d to delete", n)
	}
	o.faults.set(func(*http.Request, *http.Response) error { return errors.New("away") })
	if o.srv.PackageGarbage(ctx) == nil {
		t.Error("deleted with the storage registry away")
	}
	o.faults.set(nil)
	o.exec(`UPDATE package_garbage SET due_at = '-infinity'`) // it waits ten minutes
	if err := o.srv.PackageGarbage(ctx); err != nil {
		t.Fatal(err)
	}
	if n := o.n(`SELECT count(*) FROM package_garbage`); n != 0 || stored(digestOf(m)) != 404 || stored("m-"+digestOf(m)[7:]) != 404 {
		t.Errorf("%d left, and the manifest's %d, its tag's %d", n, stored(digestOf(m)), stored("m-"+digestOf(m)[7:]))
	}
}

// TestRegistryBroken: the door failing at any step of a push leaves
// nothing half there, and the client's retry works.
func TestRegistryBroken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	b := o.tok(fixture.TokenBob, pushTo(ociW))
	layer := "a layer"
	broken := errors.New("the door died")
	state := func() string {
		return fmt.Sprint(o.n(`SELECT count(*) FROM package_blobs`), o.n(`SELECT count(*) FROM package_manifests`), o.n(`SELECT count(*) FROM package_tags`),
			o.n(`SELECT count(*) FROM audit_log WHERE event LIKE 'package.%'`), o.n(`SELECT count(*) FROM events WHERE type LIKE 'package.%'`))
	}
	o.want("the config", o.blob(b, ociW, "{}"), 201)

	// Storage has the layer; Hagane never heard.
	o.faults.set(func(r *http.Request, _ *http.Response) error {
		if r.Method == "PUT" && strings.Contains(r.URL.Path, "/blobs/uploads/") {
			return broken
		}
		return nil
	})
	o.want("the layer, cut off", o.blob(b, ociW, layer), 502)
	o.want("the layer isn't there", o.send(b, "HEAD", "/v2/"+ociW+"/blobs/"+digestOf(layer), "", ""), 404)
	o.faults.set(nil)
	m := imageOf("{}", layer)
	o.want("nor may a manifest name it", o.send(b, "PUT", "/v2/"+ociW+"/manifests/v1", mtImage, m), 400)
	o.want("the layer again", o.blob(b, ociW, layer), 201)

	// Storage has the manifest.
	before := state()
	putting := func(r *http.Request) bool { return r.Method == "PUT" && strings.Contains(r.URL.Path, "/manifests/") }
	o.faults.set(func(r *http.Request, _ *http.Response) error {
		if putting(r) {
			return broken
		}
		return nil
	})
	o.want("the manifest, cut off", o.send(b, "PUT", "/v2/"+ociW+"/manifests/v1", mtImage, m), 502)
	if got := state(); got != before {
		t.Errorf("half a push: %s, was %s", got, before)
	}
	o.want("no one sees it", o.send(b, "GET", "/v2/"+ociW+"/manifests/"+digestOf(m), "", ""), 404)

	// The credential goes while Storage has the manifest.
	o.credential(fixture.Bob, "short", specmeta.Scopes["packages:write"])
	short := o.tok("short", pushTo(ociW))
	o.faults.set(func(r *http.Request, _ *http.Response) error {
		if putting(r) {
			o.exec(`UPDATE credentials SET revoked_at = $2 WHERE secret_hash = $1`, fixture.Hash("short"), fixture.Now)
		}
		return nil
	})
	o.want("revoked meanwhile", o.send(short, "PUT", "/v2/"+ociW+"/manifests/v1", mtImage, m), 401)
	if got := state(); got != before {
		t.Errorf("half a push: %s, was %s", got, before)
	}

	// The transaction fails at its last step: the events.
	o.faults.set(nil)
	o.exec(`CREATE FUNCTION broken() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'broken'; END $$;
		CREATE TRIGGER broken BEFORE INSERT ON events FOR EACH ROW EXECUTE FUNCTION broken()`)
	o.want("no event, no push", o.send(b, "PUT", "/v2/"+ociW+"/manifests/v1", mtImage, m), 502)
	if got := state(); got != before {
		t.Errorf("half a push: %s, was %s", got, before)
	}
	o.exec(`DROP TRIGGER broken ON events`)
	o.want("a retry", o.send(b, "PUT", "/v2/"+ociW+"/manifests/v1", mtImage, m), 201)
	o.want("a pull", o.send(b, "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 200)
}

// TestRegistryJobs: a job pushes with packages: write and only then, to its
// own repo; what it pushed says which run it was; and its token ends with
// it.
func TestRegistryJobs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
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
	head := h.srv.Git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/image.yml": `on: push
jobs:
  reader:
    runs-on: linux
    steps: [{run: echo}]
  writer:
    runs-on: linux
    permissions: {packages: write}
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
	jobs := map[string]string{}
	for range 2 {
		req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		req.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		req.Header().Set("x-runner-token", reg.Msg.Runner.Token)
		res, err := rc.FetchTask(ctx, req)
		if err != nil || res.Msg.Task == nil {
			t.Fatalf("fetch: %v %v", res, err)
		}
		f := res.Msg.Task.Context.Fields
		jobs[f["job"].GetStringValue()] = f["token"].GetStringValue()
	}

	w := o.tok(jobs["writer"], pushTo(ociW), pushTo(ociS))
	m := o.push(w, ociW, "v1", "built by a job")
	if n := o.n(`SELECT count(*) FROM package_manifests WHERE run_number = 1 AND workflow = '.github/workflows/image.yml' AND commit_sha = $1 AND task_id IS NOT NULL`, head); n != 1 {
		t.Error("the image doesn't say which run pushed it")
	}
	o.want("another repo", o.send(w, "PUT", "/v2/"+ociS+"/manifests/v1", mtImage, m), 403)
	r := o.tok(jobs["reader"], pushTo(ociW))
	o.want("the default pulls", o.send(r, "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 200)
	o.want("and doesn't push", o.send(r, "PUT", "/v2/"+ociW+"/manifests/v1", mtImage, m), 403)
	o.exec(`UPDATE workflow_runs SET trust = 'agent'`)
	o.want("an agent's run and a real tag", o.send(w, "PUT", "/v2/"+ociW+"/manifests/v2", mtImage, m), 403)
	o.want("an agent's run and its own", o.send(w, "PUT", "/v2/"+ociW+"/manifests/agent-1", mtImage, m), 201)
	// It's a bot to the API, which has no person approve what bots do.
	asked, err := o.as(jobs["writer"]).SetPackageTagWithResponse(ctx, "acme", "widgets", "v2", nil, client.SetPackageTag{Digest: digestOf(m)})
	if want(t, "an agent's run and the API", asked, err, 403); code(t, asked.Body) != "agent_denied" {
		t.Errorf("%s", asked.Body)
	}
	asked, err = o.as(jobs["writer"]).SetPackageTagWithResponse(ctx, "acme", "widgets", "agent-2", nil, client.SetPackageTag{Digest: digestOf(m)})
	want(t, "its own, by the API", asked, err, 200)
	o.exec(`UPDATE job_tasks SET status = 'success', stopped_at = $1`, fixture.Now)
	o.want("the job over", o.send(w, "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 401)
}

// TestRegistryKeys: a rotation's new key is published before anything is
// signed with it, as the storage registry learns of it only on a restart.
func TestRegistryKeys(t *testing.T) {
	t.Parallel()
	o := newOCI(t, newHarness(t), 0)
	b := o.tok(fixture.TokenBob, pushTo(ociW))
	o.push(b, ociW, "v1", "one")
	if err := o.keys.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	set, err := o.keys.JWKS(ctx)
	if err != nil || len(set.Keys) != 2 {
		t.Fatalf("published: %v %v", set, err)
	}
	o.push(b, ociW, "v2", "two") // storage hasn't been told of the new key
	if err := o.keys.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	// Rotated again without telling it: that's the operator's fault, and
	// not something to ask clients to sign in for.
	o.want("a key it doesn't know", o.send(b, "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 502)
}

// TestRegistryAddresses: an IP allowlist holds for a token fetched before
// it, or from inside it.
func TestRegistryAddresses(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	b := o.tok(fixture.TokenBob, pushTo(ociW))
	m := o.push(b, ociW, "v1", "layer")
	s, err := h.as(fixture.TokenAlice).SetOrgIPAllowlistWithResponse(ctx, "acme", client.IPAllowlist{Enabled: true,
		Entries: []client.IPAllowlistEntry{{Cidr: "127.0.0.1", Description: ptr("here")}}})
	want(t, "a list", s, err, 200)
	o.want("inside it", o.send(b, "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 200)
	o.exec(`UPDATE ip_allowlist_entries SET cidr = '10.0.0.0/8'`)
	a := o.want("outside it", o.send(b, "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 403)
	if !strings.Contains(a.body, "allowlist") {
		t.Errorf("why: %s", a.body)
	}
	o.want("a push", o.send(b, "PUT", "/v2/"+ociW+"/manifests/v2", mtImage, m), 403)
	o.want("a new token", o.send(o.tok(fixture.TokenBob, pushTo(ociW)), "GET", "/v2/"+ociW+"/manifests/v1", "", ""), 403)
}

// TestRegistryCollect: the collector deletes from distribution's bucket
// the blobs nothing names, and only those, while pushes of the same blobs
// go on (R4).
func TestRegistryCollect(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bucket := t.TempDir()
	o := newOCIWith(t, h, 0, bucket)
	alice := o.as(fixture.TokenAlice)
	name := ociW + "/gc"
	b := o.tok(fixture.TokenBob, pushTo(name))
	data := func(content string) string {
		hex := strings.TrimPrefix(digestOf(content), "sha256:")
		return bucket + "/docker/registry/v2/blobs/sha256/" + hex[:2] + "/" + hex + "/data"
	}
	there := func(content string) bool {
		_, err := os.Stat(data(content))
		return err == nil
	}
	// forget deletes m, as people do, and ages what it freed past the
	// collector's day.
	forget := func(m string) {
		t.Helper()
		r, err := alice.DeletePackageVersionWithResponse(ctx, "acme", "widgets", digestOf(m), &client.DeletePackageVersionParams{Image: imageParam("gc")})
		want(t, "delete", r, err, 204)
		o.exec(`UPDATE package_garbage SET due_at = due_at - interval '2 hours'`)
		if err := o.srv.PackageGarbage(ctx); err != nil {
			t.Fatal(err)
		}
		o.exec(`UPDATE package_blobs SET freed_at = freed_at - interval '2 days' WHERE freed_at IS NOT NULL`)
	}
	collect := func() server.Collected {
		t.Helper()
		c, err := o.srv.CollectStorage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	kept := o.push(b, name, "v1", "kept")
	gone := o.push(b, name, "", "gone")
	if !there("gone") || !there(gone) {
		t.Fatal("distribution's layout isn't what the collector reads")
	}
	if c := collect(); c.Deleted != 0 || c.Blobs < 4 {
		t.Fatalf("everything is named, yet %+v", c)
	}
	forget(gone)
	if c := collect(); c.Deleted != 2 {
		t.Fatalf("collected %+v, not the layer and the manifest", c)
	}
	if there("gone") || there(gone) || !there("kept") || !there(kept) || !there("{}") {
		t.Fatal("the wrong blobs went")
	}
	got := o.want("a pull", o.send(b, "GET", "/v2/"+name+"/blobs/"+digestOf("kept"), "", ""), 200)
	if got.body != "kept" {
		t.Fatalf("pulled %q", got.body)
	}
	// A push of the same image again stores it again.
	again := o.push(b, name, "", "gone")
	if !there("gone") || o.want("pulled", o.send(b, "GET", "/v2/"+name+"/blobs/"+digestOf("gone"), "", ""), 200).body != "gone" {
		t.Fatal("pushed again, but not there")
	}

	// The race at its worst: the collector runs just after distribution
	// has answered a push that reused the blob's bytes, before Hagane has
	// recorded it. The push's lease keeps the bytes.
	forget(again)
	var ran int
	o.faults.set(func(r *http.Request, res *http.Response) error {
		if r.Method == http.MethodPut && res.StatusCode == http.StatusCreated {
			ran++
			if _, err := o.srv.CollectStorage(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	again = o.push(b, name, "", "gone")
	o.faults.set(nil)
	if ran < 3 { // the config, the layer and the manifest
		t.Fatalf("the collector ran %d times", ran)
	}
	if !there("gone") || !there(again) {
		t.Fatal("collected while a push was recording it")
	}

	// And by timing: a blob nothing names is pushed again while the
	// collector runs. Whichever wins, a push that succeeded can be pulled whole.
	for i := range 12 {
		forget(again)
		var wg sync.WaitGroup
		var pushed string
		wg.Add(2)
		go func() {
			defer wg.Done()
			if a := o.blob(b, name, "{}"); a.code != 201 {
				return
			}
			if a := o.blob(b, name, "gone"); a.code != 201 {
				return
			}
			m := imageOf("{}", "gone")
			if a := o.send(b, "PUT", "/v2/"+name+"/manifests/"+digestOf(m), mtImage, m); a.code == 201 {
				pushed = m
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := o.srv.CollectStorage(ctx); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		if pushed == "" {
			t.Fatalf("round %d: the push failed", i)
		}
		for _, c := range []string{"gone", "{}"} {
			if a := o.send(b, "GET", "/v2/"+name+"/blobs/"+digestOf(c), "", ""); a.code != 200 || a.body != c {
				t.Fatalf("round %d: %q pulled %d %q", i, c, a.code, a.body)
			}
		}
		if a := o.send(b, "GET", "/v2/"+name+"/manifests/"+digestOf(pushed), "", ""); a.code != 200 {
			t.Fatalf("round %d: the manifest: %d %s", i, a.code, a.body)
		}
		again = pushed
	}
	if n := o.n(`SELECT count(*) FROM package_leases`); n != 0 {
		t.Errorf("%d leases left", n)
	}
}
