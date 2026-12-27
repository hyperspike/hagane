package server_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1" //nolint:gosec // npm's shasum
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store"
)

// npmRig speaks npm's registry protocol to the harness's server, as the
// npm CLI does.
type npmRig struct {
	*harness
	t   *testing.T
	url string // the acme org's registry, with its slash
}

func newNpm(t *testing.T, h *harness) npmRig {
	mux := http.NewServeMux()
	mux.Handle(server.PackagesPrefix, h.srv.Packages())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return npmRig{h, t, ts.URL + "/api/packages/acme/npm/"}
}

type npmAnswer struct {
	code int
	body []byte
	h    http.Header
}

func (a npmAnswer) json(t *testing.T) map[string]any {
	t.Helper()
	m := map[string]any{}
	if err := json.Unmarshal(a.body, &m); err != nil {
		t.Fatalf("%d %s: %v", a.code, a.body, err)
	}
	return m
}

// do sends body (bytes as they are, anything else as JSON) to path below
// the registry, with token as npm's _authToken.
func (n npmRig) do(token, method, path string, body any, header ...string) npmAnswer {
	n.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	r, _ := http.NewRequest(method, n.url+path, rd)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		n.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return npmAnswer{res.StatusCode, b, res.Header}
}

func (n npmRig) want(what string, a npmAnswer, code int) npmAnswer {
	n.t.Helper()
	if a.code != code {
		n.t.Fatalf("%s: %d %s, want %d", what, a.code, a.body, code)
	}
	return a
}

// npmTarball is a package's tarball, as npm pack makes it.
func npmTarball(t *testing.T, pj map[string]any) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	tw := tar.NewWriter(z)
	j, _ := json.Marshal(pj)
	for name, b := range map[string][]byte{"package/package.json": j, "package/index.js": []byte("module.exports = 42;\n")} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(b)
	}
	_ = tw.Close()
	_ = z.Close()
	return buf.Bytes()
}

func sri(b []byte) string {
	s := sha512.Sum512(b)
	return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
}

func shasum(b []byte) string { s := sha1.Sum(b); return hex.EncodeToString(s[:]) } //nolint:gosec // npm's

// npmDoc is what npm publish PUTs. change, when given, changes the
// version's document after the tarball is made.
func npmDoc(t *testing.T, name, version, tag string, extra map[string]any, change func(v, doc map[string]any)) (map[string]any, []byte) {
	t.Helper()
	pj := map[string]any{"name": name, "version": version, "description": "A widget", "readme": "# " + name}
	for k, v := range extra {
		pj[k] = v
	}
	tgz := npmTarball(t, pj)
	short := name[strings.Index(name, "/")+1:]
	v := map[string]any{"_id": name + "@" + version, "dist": map[string]any{"integrity": sri(tgz), "shasum": shasum(tgz),
		"tarball": "http://ignored/" + short + "-" + version + ".tgz"}}
	for k, x := range pj {
		v[k] = x
	}
	doc := map[string]any{"_id": name, "name": name, "dist-tags": map[string]any{tag: version}, "versions": map[string]any{version: v},
		"_attachments": map[string]any{name + "-" + version + ".tgz": map[string]any{"content_type": "application/octet-stream",
			"data": base64.StdEncoding.EncodeToString(tgz), "length": len(tgz)}}}
	if change != nil {
		change(v, doc)
	}
	return doc, tgz
}

func escaped(name string) string { return strings.Replace(name, "/", "%2f", 1) }

func (n npmRig) publish(token, name, version, tag string, extra map[string]any, code int) []byte {
	n.t.Helper()
	doc, tgz := npmDoc(n.t, name, version, tag, extra, nil)
	n.want("publish "+name+"@"+version, n.do(token, "PUT", escaped(name), doc), code)
	return tgz
}

var widgetsRepo = map[string]any{"repository": map[string]any{"type": "git", "url": "git+https://hagane.test/acme/widgets.git"}}

func distTagsOf(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	d, _ := doc["dist-tags"].(map[string]any)
	return d
}

func versionsOf(doc map[string]any) []string {
	vs, _ := doc["versions"].(map[string]any)
	var out []string
	for v := range vs {
		out = append(out, v)
	}
	return out
}

// TestNpm: publishing and fetching as npm does, dist-tags, deprecation and
// unpublishing; what's refused; and who sees what.
func TestNpm(t *testing.T) {
	t.Parallel()
	n := newNpm(t, newHarness(t))
	alice, bob, carol, dave := fixture.TokenAlice, fixture.TokenBob, fixture.TokenCarol, fixture.TokenDave
	const w = "@acme/widgets"

	// Publish, and read it back.
	tgz := n.publish(bob, w, "1.0.0", "latest", widgetsRepo, 201)
	doc := n.want("packument", n.do(bob, "GET", escaped(w), nil), 200).json(t)
	if doc["name"] != w || distTagsOf(t, doc)["latest"] != "1.0.0" || doc["readme"] != "# "+w {
		t.Fatalf("packument: %v", doc)
	}
	v1 := doc["versions"].(map[string]any)["1.0.0"].(map[string]any)
	dist := v1["dist"].(map[string]any)
	if dist["integrity"] != sri(tgz) || dist["shasum"] != shasum(tgz) ||
		dist["tarball"] != "https://hagane.test/api/packages/acme/npm/@acme/widgets/-/widgets-1.0.0.tgz" {
		t.Fatalf("dist: %v", dist)
	}
	if u, _ := v1["_npmUser"].(map[string]any); u["name"] != "bob" {
		t.Errorf("_npmUser: %v", v1["_npmUser"])
	}
	// The unescaped name too.
	n.want("packument, unescaped", n.do(bob, "GET", w, nil), 200)
	small := n.want("abbreviated", n.do(bob, "GET", escaped(w), nil, "Accept", "application/vnd.npm.install-v1+json"), 200)
	if small.h.Get("Content-Type") != "application/vnd.npm.install-v1+json" || strings.Contains(string(small.body), "readme") {
		t.Errorf("abbreviated: %s %s", small.h.Get("Content-Type"), small.body)
	}
	n.want("not modified", n.do(bob, "GET", escaped(w), nil, "If-None-Match", small.h.Get("ETag")), 304)
	got := n.want("tarball", n.do(bob, "GET", "@acme/widgets/-/widgets-1.0.0.tgz", nil), 200)
	if !bytes.Equal(got.body, tgz) || sri(got.body) != dist["integrity"] {
		t.Fatal("the tarball isn't what was published")
	}

	// Versions are immutable.
	n.publish(bob, w, "1.0.0", "latest", widgetsRepo, 403)
	n.publish(bob, w, "1.1.0", "beta", nil, 201) // the link decides now, not the metadata
	doc = n.want("packument", n.do(bob, "GET", escaped(w), nil), 200).json(t)
	if dt := distTagsOf(t, doc); dt["latest"] != "1.0.0" || dt["beta"] != "1.1.0" {
		t.Fatalf("tags: %v", dt)
	}

	// Refused.
	n.publish("", w, "1.2.0", "latest", nil, 401)
	n.publish("nonsense", w, "1.2.0", "latest", nil, 401)
	n.publish(fixture.TokenBobReadOnly, w, "1.2.0", "latest", nil, 403) // no packages:write
	n.publish(carol, w, "1.2.0", "latest", widgetsRepo, 404)            // they can't know of the repo
	n.publish(dave, w, "1.2.0", "latest", widgetsRepo, 404)
	n.publish(bob, "@other/widgets", "1.0.0", "latest", widgetsRepo, 400)
	n.publish(bob, "widgets", "1.0.0", "latest", widgetsRepo, 400)
	n.publish(bob, "@acme/new", "1.0.0", "latest", nil, 400) // which repo?
	n.publish(bob, "@acme/new", "1.0.0", "latest", map[string]any{"repository": "https://elsewhere.test/acme/widgets"}, 400)
	n.publish(bob, "@acme/new", "1.0", "latest", widgetsRepo, 400)
	n.publish(bob, "@acme/new", "1.0.0+build", "latest", widgetsRepo, 400)
	bad, _ := npmDoc(t, "@acme/new", "1.0.0", "latest", widgetsRepo, func(v, _ map[string]any) {
		v["dist"].(map[string]any)["integrity"] = sri([]byte("other"))
	})
	n.want("wrong integrity", n.do(bob, "PUT", escaped("@acme/new"), bad), 400)
	bad, _ = npmDoc(t, "@acme/new", "1.0.0", "latest", widgetsRepo, func(_, d map[string]any) {
		d["versions"] = map[string]any{"2.0.0": map[string]any{"name": "@acme/new", "version": "2.0.0"}}
		d["dist-tags"] = map[string]any{"latest": "2.0.0"}
	})
	n.want("the tarball says 1.0.0", n.do(bob, "PUT", escaped("@acme/new"), bad), 400)
	n.publish(bob, "@acme/new", "1.0.0", "1.x", widgetsRepo, 400)

	// dist-tags.
	n.want("tags", n.do(bob, "GET", "-/package/"+escaped(w)+"/dist-tags", nil), 200)
	n.want("tag add", n.do(bob, "PUT", "-/package/"+escaped(w)+"/dist-tags/latest", "1.1.0"), 200)
	n.want("tag add, no version", n.do(bob, "PUT", "-/package/"+escaped(w)+"/dist-tags/next", "9.9.9"), 404)
	n.want("tag rm, a writer", n.do(bob, "DELETE", "-/package/"+escaped(w)+"/dist-tags/beta", nil), 403)
	n.want("tag rm", n.do(alice, "DELETE", "-/package/"+escaped(w)+"/dist-tags/beta", nil), 200)
	tags := n.want("tags", n.do(bob, "GET", "-/package/"+escaped(w)+"/dist-tags", nil), 200).json(t)
	if len(tags) != 1 || tags["latest"] != "1.1.0" {
		t.Fatalf("tags: %v", tags)
	}

	// npm deprecate: the packument, changed, PUT back.
	doc = n.want("for writing", n.do(bob, "GET", escaped(w)+"?write=true", nil), 200).json(t)
	doc["versions"].(map[string]any)["1.0.0"].(map[string]any)["deprecated"] = "use 1.1"
	n.want("deprecate", n.do(bob, "PUT", escaped(w), doc), 200)
	doc = n.want("packument", n.do(bob, "GET", escaped(w), nil), 200).json(t)
	if doc["versions"].(map[string]any)["1.0.0"].(map[string]any)["deprecated"] != "use 1.1" {
		t.Fatal("not deprecated")
	}
	doc["versions"].(map[string]any)["1.0.0"].(map[string]any)["deprecated"] = ""
	n.want("undeprecate", n.do(bob, "PUT", escaped(w), doc), 200)
	doc = n.want("packument", n.do(bob, "GET", escaped(w), nil), 200).json(t)
	if _, ok := doc["versions"].(map[string]any)["1.0.0"].(map[string]any)["deprecated"]; ok {
		t.Fatal("still deprecated")
	}

	// npm unpublish of a version: the packument without it, then its
	// tarball, at npm's doubled path.
	doc = n.want("for writing", n.do(alice, "GET", escaped(w)+"?write=true", nil), 200).json(t)
	rev := doc["_rev"].(string)
	delete(doc["versions"].(map[string]any), "1.0.0")
	n.want("unpublish, a writer", n.do(bob, "PUT", escaped(w)+"/-rev/"+rev, doc), 403)
	n.want("unpublish, stale", n.do(alice, "PUT", escaped(w)+"/-rev/1-stale", doc), 409)
	n.want("unpublish", n.do(alice, "PUT", escaped(w)+"/-rev/"+rev, doc), 200)
	rev = n.want("for writing", n.do(alice, "GET", escaped(w)+"?write=true", nil), 200).json(t)["_rev"].(string)
	n.want("its tarball", n.do(alice, "DELETE", "api/packages/acme/npm/@acme/widgets/-/widgets-1.0.0.tgz/-rev/"+rev, nil), 200)
	doc = n.want("packument", n.do(bob, "GET", escaped(w), nil), 200).json(t)
	if vs := versionsOf(doc); len(vs) != 1 || vs[0] != "1.1.0" {
		t.Fatalf("versions: %v", vs)
	}
	n.want("its tarball", n.do(bob, "GET", "@acme/widgets/-/widgets-1.0.0.tgz", nil), 404)
	n.publish(bob, w, "1.0.0", "old", nil, 403) // never again

	// Who sees what: a public repo's package is anyone's; a private one's
	// is no outsider's business.
	site := map[string]any{"repository": "https://hagane.test/acme/site"}
	n.publish(alice, "@acme/site-kit", "0.1.0", "latest", site, 201)
	n.want("anyone, public", n.do("", "GET", escaped("@acme/site-kit"), nil), 200)
	n.want("anyone, public tarball", n.do("", "GET", "@acme/site-kit/-/site-kit-0.1.0.tgz", nil), 200)
	n.publish(dave, "@acme/site-kit", "0.2.0", "latest", nil, 403) // a member who may only read
	n.want("anyone, private", n.do("", "GET", escaped(w), nil), 404)
	n.want("anyone, private tarball", n.do("", "GET", "@acme/widgets/-/widgets-1.1.0.tgz", nil), 404)
	n.want("an outsider", n.do(carol, "GET", escaped(w), nil), 404)
	n.want("a token without packages:", n.do(fixture.TokenBobReadOnly, "GET", escaped(w), nil), 403)
	n.want("another org", n.do(bob, "GET", "%40other%2fwidgets", nil), 404)
	found := n.want("search", n.do("", "GET", "-/v1/search?text=kit", nil), 200).json(t)
	if objs := found["objects"].([]any); len(objs) != 1 {
		t.Errorf("anyone's search: %v", found)
	}
	found = n.want("search", n.do(bob, "GET", "-/v1/search?text=", nil), 200).json(t)
	if objs := found["objects"].([]any); len(objs) != 2 {
		t.Errorf("bob's search: %v", found)
	}

	// npm login, and whoami.
	n.want("login, a password", n.do("", "PUT", "-/user/org.couchdb.user:bob", map[string]string{"name": "bob", "password": "hunter2"}), 401)
	in := n.want("login", n.do("", "PUT", "-/user/org.couchdb.user:bob", map[string]string{"name": "bob", "password": bob}), 201).json(t)
	if in["token"] != bob {
		t.Errorf("login: %v", in)
	}
	if me := n.want("whoami", n.do(bob, "GET", "-/whoami", nil), 200).json(t); me["username"] != "bob" {
		t.Errorf("whoami: %v", me)
	}
	n.want("whoami, no one", n.do("", "GET", "-/whoami", nil), 401)

	// The API and the audit log.
	l, err := n.as(bob).GetLibraryWithResponse(ctx, "acme", "widgets", "npm", "widgets")
	want(t, "the package", l, err, 200)
	if l.JSON200.Name != w || l.JSON200.Install != "npm install @acme/widgets" || l.JSON200.Latest != "1.1.0" ||
		l.JSON200.Registry != "https://hagane.test/api/packages/acme/npm/" {
		t.Errorf("%+v", l.JSON200)
	}
	vs, err := n.as(bob).ListLibraryVersionsWithResponse(ctx, "acme", "widgets", "npm", "widgets", nil)
	want(t, "versions", vs, err, 200)
	if len(vs.JSON200.Items) != 1 || vs.JSON200.Items[0].PublishedBy.Login != "bob" || vs.JSON200.Items[0].Files[0].Sha512 == "" {
		t.Errorf("%+v", vs.JSON200)
	}
	nope, err := n.as(bob).GetLibraryWithResponse(ctx, "acme", "site", "npm", "widgets")
	want(t, "another repo's", nope, err, 404)
	var events []string
	for _, a := range n.srv.Audit(t) {
		if strings.HasPrefix(a.Event, "package.") {
			events = append(events, a.Event+" "+a.Actor)
		}
	}
	for _, e := range []string{"package.published bob", "package.tagged bob", "package.deprecated bob", "package.untagged alice", "package.deleted alice"} {
		if !strings.Contains(strings.Join(events, ","), e) {
			t.Errorf("no %s in %v", e, events)
		}
	}

	// Unpublishing all of it.
	rev = n.want("for writing", n.do(alice, "GET", escaped("@acme/site-kit")+"?write=true", nil), 200).json(t)["_rev"].(string)
	n.want("unpublish all", n.do(alice, "DELETE", escaped("@acme/site-kit")+"/-rev/"+rev, nil), 200)
	n.want("gone", n.do(alice, "GET", escaped("@acme/site-kit"), nil), 404)
	n.publish(alice, "@acme/site-kit", "0.1.0", "latest", site, 403) // its versions stay spent
	n.publish(alice, "@acme/site-kit", "0.3.0", "latest", site, 201)

	// One quota for a repo's packages, images' and npm's.
	if _, err := n.srv.DB.Super.Exec(ctx, `UPDATE pkg_files SET size = 50::bigint << 30 WHERE filename = 'site-kit-0.3.0.tgz'`); err != nil {
		t.Fatal(err)
	}
	n.publish(alice, "@acme/site-kit", "0.4.0", "latest", site, 403)
	st, err := n.as(alice).GetPackageSettingsWithResponse(ctx, "acme", "site")
	want(t, "settings", st, err, 200)
	if st.JSON200.Used < 50<<30 {
		t.Errorf("used %d", st.JSON200.Used)
	}
}

// TestNpmAgents: an agent's publish is staged, listed only once a person
// releases it; an agent sets only agent-* tags.
func TestNpmAgents(t *testing.T) {
	t.Parallel()
	n := newNpm(t, newHarness(t))
	agent, bob := fixture.TokenAgentBob, fixture.TokenBob
	const w = "@acme/widgets"
	n.publish(bob, w, "1.0.0", "latest", widgetsRepo, 201)

	staged := n.want("an agent's publish", n.do(agent, "PUT", escaped(w), func() map[string]any {
		d, _ := npmDoc(t, w, "1.1.0", "latest", nil, nil)
		return d
	}()), 201).json(t)
	if staged["staged"] != true {
		t.Errorf("%v", staged)
	}
	doc := n.want("packument", n.do(bob, "GET", escaped(w), nil), 200).json(t)
	if vs := versionsOf(doc); len(vs) != 1 || distTagsOf(t, doc)["latest"] != "1.0.0" {
		t.Fatalf("a staged version is listed: %v %v", vs, doc["dist-tags"])
	}
	n.want("its tarball, by its URL", n.do(agent, "GET", "@acme/widgets/-/widgets-1.1.0.tgz", nil), 200)
	n.want("an agent's latest", n.do(agent, "PUT", "-/package/"+escaped(w)+"/dist-tags/latest", "1.0.0"), 403)
	n.want("an agent's own tag", n.do(agent, "PUT", "-/package/"+escaped(w)+"/dist-tags/agent-try", "1.0.0"), 200)
	n.publish(agent, w, "1.1.0", "latest", nil, 403) // staged is published

	vs, err := n.as(bob).ListLibraryVersionsWithResponse(ctx, "acme", "widgets", "npm", "widgets", nil)
	want(t, "versions", vs, err, 200)
	if v := vs.JSON200.Items[0]; v.Version != "1.1.0" || v.Released || len(v.StagedTags) != 1 || v.OnBehalfOf == nil || v.OnBehalfOf.Login != "bob" {
		t.Fatalf("%+v", v)
	}
	// The agent asks; a person must approve.
	asked, err := n.as(agent).ReleaseLibraryVersionWithResponse(ctx, "acme", "widgets", "npm", "widgets", "1.1.0", nil, client.ReleaseLibraryVersion{})
	want(t, "the agent's release", asked, err, 202)
	rel, err := n.as(bob).ReleaseLibraryVersionWithResponse(ctx, "acme", "widgets", "npm", "widgets", "1.1.0", nil, client.ReleaseLibraryVersion{})
	want(t, "bob's release", rel, err, 200)
	again, err := n.as(bob).ReleaseLibraryVersionWithResponse(ctx, "acme", "widgets", "npm", "widgets", "1.1.0", nil, client.ReleaseLibraryVersion{})
	want(t, "again", again, err, 409)
	doc = n.want("packument", n.do(bob, "GET", escaped(w), nil), 200).json(t)
	if vs := versionsOf(doc); len(vs) != 2 || distTagsOf(t, doc)["latest"] != "1.1.0" || distTagsOf(t, doc)["agent-try"] != "1.0.0" {
		t.Fatalf("released: %v %v", vs, doc["dist-tags"])
	}
	tag, err := n.as(agent).SetLibraryTagWithResponse(ctx, "acme", "widgets", "npm", "widgets", "latest", nil, client.SetLibraryTag{Version: "1.0.0"})
	want(t, "the agent's tag, by the API", tag, err, 202)
}

// TestNpmRepos: a rename keeps a repo's packages; moving one to another
// repo is for owners, and the link then decides who may publish; a legal
// hold keeps them.
func TestNpmRepos(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	n := newNpm(t, h)
	alice, bob := fixture.TokenAlice, fixture.TokenBob
	const w = "@acme/widgets"
	n.publish(bob, w, "1.0.0", "latest", widgetsRepo, 201)

	al := h.as(alice)
	g, err := al.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "get", g, err, 200)
	r, err := al.UpdateRepositoryWithResponse(ctx, "acme", "widgets", &client.UpdateRepositoryParams{IfMatch: ptr(g.HTTPResponse.Header.Get("ETag"))},
		client.UpdateRepository{Name: ptr("gadgets")})
	want(t, "rename", r, err, 200)
	n.want("renamed", n.do(bob, "GET", escaped(w), nil), 200)
	n.publish(bob, w, "1.1.0", "latest", nil, 201)
	l, err := h.as(bob).GetLibraryWithResponse(ctx, "acme", "gadgets", "npm", "widgets")
	want(t, "under the new name", l, err, 200)
	if l.JSON200.Repo != "gadgets" || l.JSON200.Latest != "1.1.0" {
		t.Errorf("%+v", l.JSON200)
	}

	mv, err := h.as(bob).MoveLibraryWithResponse(ctx, "acme", "npm", "widgets", client.MoveLibrary{Repo: "site"})
	want(t, "bob moves it", mv, err, 403)
	mv, err = al.MoveLibraryWithResponse(ctx, "acme", "npm", "widgets", client.MoveLibrary{Repo: "site"})
	want(t, "alice moves it", mv, err, 200)
	n.want("public now", n.do("", "GET", escaped(w), nil), 200)
	n.publish(bob, w, "1.2.0", "latest", widgetsRepo, 403) // bob can't write to site

	// A legal hold keeps them.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO legal_holds (enterprise_id, scope, org_id, reason, created_by, created_at)
		VALUES ($1, 'org', $2, 'test', $3, now())`, fixture.EnterpriseAcme, fixture.OrgAcme, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	d, err := al.DeleteLibraryVersionWithResponse(ctx, "acme", "site", "npm", "widgets", "1.0.0", nil)
	want(t, "held", d, err, 409)
}

// TestNpmJobs: a job's token publishes with packages: write, and links a
// new package to the job's repo.
func TestNpmJobs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	n := newNpm(t, h)
	jobs := runJobs(t, h, `on: push
jobs:
  reader:
    runs-on: linux
    steps: [{run: echo}]
  writer:
    runs-on: linux
    permissions: {packages: write}
    steps: [{run: echo}]
`, 2)
	n.publish(jobs["reader"], "@acme/built", "1.0.0", "latest", nil, 403) // packages: read
	n.publish(jobs["writer"], "@acme/built", "1.0.0", "latest", nil, 201)
	vs, err := n.as(fixture.TokenBob).ListLibraryVersionsWithResponse(ctx, "acme", "widgets", "npm", "built", nil)
	want(t, "versions", vs, err, 200)
	if v := vs.JSON200.Items[0]; v.Run == nil || v.Run.Number != 1 || v.Run.Workflow != ".github/workflows/ci.yml" {
		t.Fatalf("%+v", v)
	}
	n.want("the reader reads", n.do(jobs["reader"], "GET", escaped("@acme/built"), nil), 200)
}

// runJobs pushes workflow to widgets as bob, runs its n jobs on a runner,
// and gives each one's token.
func runJobs(t *testing.T, h *harness, workflow string, n int) map[string]string {
	t.Helper()
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	h.srv.Git.UserIDs = map[string]int64{"bob": 42}
	svc := actions.NewService(&store.Store{Pool: h.srv.DB.App}, actions.Options{URL: h.ts.URL, Now: func() time.Time { return fixture.Now }})
	drain := func() {
		t.Helper()
		if err := errors.Join(h.srv.Pushes(ctx), h.srv.TriggerActions(ctx, svc)); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	h.srv.Git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/ci.yml": workflow}, 42)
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
	for range n {
		req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
		req.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
		req.Header().Set("x-runner-token", reg.Msg.Runner.Token)
		res, err := rc.FetchTask(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if res.Msg.Task == nil {
			t.Fatal("no task")
		}
		f := res.Msg.Task.Context.Fields
		jobs[f["job"].GetStringValue()] = f["token"].GetStringValue()
	}
	return jobs
}
