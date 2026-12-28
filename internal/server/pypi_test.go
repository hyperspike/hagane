package server_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/md5" //nolint:gosec // twine's md5_digest
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/crypto/blake2b"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// pypiRig speaks PyPI's protocols to the harness's server: the upload as
// twine sends it, and the simple index as pip reads it.
type pypiRig struct {
	*harness
	t   *testing.T
	url string // the acme org's index, with its slash
}

func newPypi(t *testing.T, h *harness) pypiRig {
	mux := http.NewServeMux()
	mux.Handle(server.PackagesPrefix, h.srv.Packages())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return pypiRig{h, t, ts.URL + "/api/packages/acme/pypi/"}
}

// pyDist is a distribution to upload: its file and the form's fields.
type pyDist struct {
	filename string
	body     []byte
	fields   map[string][]string
}

func pyMetadata(name, version string) string {
	return "Metadata-Version: 2.1\nName: " + name + "\nVersion: " + version + "\nSummary: A tool\nRequires-Python: >=3.8\n\nThe long description.\n"
}

// pyWheel is a wheel of name and version, for tag (py3-none-any).
func pyWheel(t *testing.T, name, version, tag string) []byte {
	t.Helper()
	dist := strings.ReplaceAll(name, "-", "_") + "-" + version
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	mod := strings.ToLower(strings.ReplaceAll(name, "-", "_"))
	for path, body := range map[string]string{
		mod + "/__init__.py":              "VERSION = '" + version + "'\n",
		dist + ".dist-info/METADATA":      pyMetadata(name, version),
		dist + ".dist-info/WHEEL":         "Wheel-Version: 1.0\nGenerator: test\nRoot-Is-Purelib: true\nTag: " + tag + "\n",
		dist + ".dist-info/top_level.txt": mod + "\n",
		dist + ".dist-info/RECORD":        "",
	} {
		w, err := z.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, body)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func pySdist(t *testing.T, name, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	dir := strings.ReplaceAll(name, "-", "_") + "-" + version
	for path, body := range map[string]string{dir + "/PKG-INFO": pyMetadata(name, version), dir + "/setup.py": "# setup\n"} {
		if err := tw.WriteHeader(&tar.Header{Name: path, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(tw, body)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func sha256hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// dist is a distribution of the project, with the fields twine sends;
// kind is "sdist" or a wheel's tag.
func (p pypiRig) dist(name, version, kind string, extra map[string][]string) pyDist {
	p.t.Helper()
	var d pyDist
	under := strings.ReplaceAll(name, "-", "_")
	if kind == "sdist" {
		d = pyDist{filename: under + "-" + version + ".tar.gz", body: pySdist(p.t, name, version)}
	} else {
		d = pyDist{filename: under + "-" + version + "-" + kind + ".whl", body: pyWheel(p.t, name, version, kind)}
	}
	ft := "bdist_wheel"
	if kind == "sdist" {
		ft = "sdist"
	}
	m := md5.Sum(d.body) //nolint:gosec // twine's
	d.fields = map[string][]string{":action": {"file_upload"}, "protocol_version": {"1"}, "metadata_version": {"2.1"}, "name": {name},
		"version": {version}, "filetype": {ft}, "pyversion": {"py3"}, "summary": {"A tool"}, "description": {"The long description."},
		"requires_python": {">=3.8"}, "sha256_digest": {sha256hex(d.body)}, "md5_digest": {hex.EncodeToString(m[:])},
		"classifiers": {"Programming Language :: Python :: 3", "License :: OSI Approved :: MIT License"}}
	if kind == "sdist" {
		d.fields["pyversion"] = []string{"source"}
	}
	for k, v := range extra {
		d.fields[k] = v
	}
	return d
}

var widgetsSource = map[string][]string{"project_urls": {"Documentation, https://docs.example/", "Source, https://hagane.test/acme/widgets"}}

// upload POSTs d as twine does, with token as the password of __token__.
func (p pypiRig) upload(token string, d pyDist, code int) string {
	p.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, vs := range d.fields {
		for _, v := range vs {
			_ = mw.WriteField(k, v)
		}
	}
	fw, _ := mw.CreateFormFile("content", d.filename)
	_, _ = fw.Write(d.body)
	_ = mw.Close()
	r, _ := http.NewRequest("POST", p.url+"legacy/", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		r.SetBasicAuth("__token__", token)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		p.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != code {
		p.t.Fatalf("upload %s: %d %s, want %d", d.filename, res.StatusCode, b, code)
	}
	return string(b)
}

// get fetches path below the index, with token by Basic auth.
func (p pypiRig) get(token, path, accept string, code int) npmAnswer {
	p.t.Helper()
	r, _ := http.NewRequest("GET", p.url+path, nil)
	if token != "" {
		r.SetBasicAuth("__token__", token)
	}
	if accept != "" {
		r.Header.Set("Accept", accept)
	}
	res, err := http.DefaultTransport.RoundTrip(r) // redirects aren't followed
	if err != nil {
		p.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != code {
		p.t.Fatalf("GET %s: %d %s, want %d", path, res.StatusCode, b, code)
	}
	return npmAnswer{res.StatusCode, b, res.Header}
}

type pyProject struct {
	Meta  map[string]string `json:"meta"`
	Name  string            `json:"name"`
	Files []struct {
		Filename       string            `json:"filename"`
		URL            string            `json:"url"`
		Hashes         map[string]string `json:"hashes"`
		RequiresPython string            `json:"requires-python"`
		CoreMetadata   any               `json:"core-metadata"`
		Yanked         any               `json:"yanked"`
		Size           int64             `json:"size"`
	} `json:"files"`
	Versions []string `json:"versions"`
}

func (p pypiRig) project(token, name string) pyProject {
	p.t.Helper()
	a := p.get(token, "simple/"+name+"/", "application/vnd.pypi.simple.v1+json", 200)
	if ct := a.h.Get("Content-Type"); ct != "application/vnd.pypi.simple.v1+json" {
		p.t.Fatalf("content type %q", ct)
	}
	var out pyProject
	if err := json.Unmarshal(a.body, &out); err != nil {
		p.t.Fatalf("%s: %v", a.body, err)
	}
	return out
}

// TestPypi: uploading an sdist and two wheels of a version, the simple
// index in HTML and JSON, files and their core metadata, yanking, names,
// and what's refused.
func TestPypi(t *testing.T) {
	t.Parallel()
	p := newPypi(t, newHarness(t))
	alice, bob, carol, dave := fixture.TokenAlice, fixture.TokenBob, fixture.TokenCarol, fixture.TokenDave

	// One version, three files: each upload joins it.
	sdist := p.dist("Foo_Bar", "1.0", "sdist", widgetsSource)
	linux := p.dist("Foo_Bar", "1.0", "cp312-cp312-manylinux_2_17_x86_64", nil)
	whl := p.dist("Foo_Bar", "1.0", "py3-none-any", nil)
	p.upload(bob, sdist, 200)
	p.upload(bob, linux, 200)
	b2 := blake2b.Sum256(whl.body)
	whl.fields["blake2_256_digest"] = []string{hex.EncodeToString(b2[:])}
	p.upload(bob, whl, 200)

	// The index, in JSON (PEP 691) and HTML (PEP 503).
	doc := p.project(bob, "foo-bar")
	if doc.Name != "foo-bar" || doc.Meta["api-version"] != "1.1" || len(doc.Files) != 3 || len(doc.Versions) != 1 || doc.Versions[0] != "1.0" {
		t.Fatalf("%+v", doc)
	}
	byName := map[string]int{}
	for i, f := range doc.Files {
		byName[f.Filename] = i
		if f.RequiresPython != ">=3.8" || f.Yanked != false || !strings.HasPrefix(f.URL, "../../files/foo-bar/") {
			t.Errorf("%+v", f)
		}
	}
	for _, d := range []pyDist{sdist, linux, whl} {
		i, ok := byName[d.filename]
		if !ok || doc.Files[i].Hashes["sha256"] != sha256hex(d.body) || doc.Files[i].Size != int64(len(d.body)) {
			t.Fatalf("%s: %+v", d.filename, doc.Files)
		}
	}
	if doc.Files[byName[sdist.filename]].CoreMetadata != false {
		t.Errorf("an sdist's core metadata: %v", doc.Files[byName[sdist.filename]].CoreMetadata)
	}
	cm, _ := doc.Files[byName[whl.filename]].CoreMetadata.(map[string]any)
	meta := pyMetadata("Foo_Bar", "1.0")
	if cm["sha256"] != sha256hex([]byte(meta)) {
		t.Fatalf("core metadata: %v", doc.Files[byName[whl.filename]].CoreMetadata)
	}
	page := p.get(bob, "simple/foo-bar/", "text/html", 200)
	if !strings.HasPrefix(page.h.Get("Content-Type"), "text/html") {
		t.Errorf("content type %q", page.h.Get("Content-Type"))
	}
	html := string(page.body)
	for _, d := range []pyDist{sdist, linux, whl} {
		if !strings.Contains(html, `href="../../files/foo-bar/`+d.filename+`#sha256=`+sha256hex(d.body)+`"`) {
			t.Errorf("no link to %s: %s", d.filename, html)
		}
	}
	for _, want := range []string{`data-requires-python="&gt;=3.8"`, `data-dist-info-metadata="sha256=` + sha256hex([]byte(meta)) + `"`,
		`data-core-metadata="sha256=` + sha256hex([]byte(meta)) + `"`, `<meta name="pypi:repository-version" content="1.1">`} {
		if !strings.Contains(html, want) {
			t.Errorf("no %s: %s", want, html)
		}
	}
	if strings.Contains(html, "data-yanked") {
		t.Errorf("yanked: %s", html)
	}
	// pip's own Accept prefers the JSON.
	pipAccept := "application/vnd.pypi.simple.v1+json, application/vnd.pypi.simple.v1+html; q=0.1, text/html; q=0.01"
	if a := p.get(bob, "simple/foo-bar/", pipAccept, 200); a.h.Get("Content-Type") != "application/vnd.pypi.simple.v1+json" {
		t.Errorf("pip's accept: %s", a.h.Get("Content-Type"))
	}
	if a := p.get(bob, "simple/foo-bar/", "application/vnd.pypi.simple.v1+html", 200); !strings.HasPrefix(a.h.Get("Content-Type"), "application/vnd.pypi.simple.v1+html") {
		t.Errorf("html v1: %s", a.h.Get("Content-Type"))
	}
	etag := page.h.Get("ETag")
	r, _ := http.NewRequest("GET", p.url+"simple/foo-bar/", nil)
	r.SetBasicAuth("__token__", bob)
	r.Header.Set("If-None-Match", etag)
	r.Header.Set("Accept", "text/html")
	if res, err := http.DefaultClient.Do(r); err != nil || res.StatusCode != 304 {
		t.Errorf("not modified: %v %v", res, err)
	} else {
		res.Body.Close()
	}

	// Names are normalized: every spelling is the one project.
	for _, n := range []string{"Foo_Bar", "foo.bar", "FOO--bar"} {
		a := p.get(bob, "simple/"+n+"/", "", 301)
		if a.h.Get("Location") != "/api/packages/acme/pypi/simple/foo-bar/" {
			t.Errorf("%s: %s", n, a.h.Get("Location"))
		}
	}
	p.get(bob, "simple/foo-bar", "", 301)
	if a := p.get(bob, "", "", 302); a.h.Get("Location") != "/api/packages/acme/pypi/simple/" {
		t.Errorf("the root: %s", a.h.Get("Location"))
	}
	p.upload(bob, p.dist("foo.bar", "1.1", "py3-none-any", nil), 200) // the project's, by its link
	if doc := p.project(bob, "foo-bar"); len(doc.Versions) != 2 || doc.Versions[1] != "1.1" {
		t.Fatalf("versions: %v", doc.Versions)
	}
	root := p.get(bob, "simple/", "application/vnd.pypi.simple.v1+json", 200)
	if !strings.Contains(string(root.body), `{"name":"foo-bar"}`) {
		t.Errorf("root: %s", root.body)
	}
	if root := p.get(bob, "simple/", "", 200); !strings.Contains(string(root.body), `<a href="foo-bar/">foo-bar</a>`) {
		t.Errorf("root: %s", root.body)
	}

	// Files, with their hashes; the wheel's core metadata (PEP 658).
	for _, d := range []pyDist{sdist, whl} {
		got := p.get(bob, "files/foo-bar/"+d.filename, "", 200)
		if sha256hex(got.body) != sha256hex(d.body) || got.h.Get("ETag") != `"`+sha256hex(d.body)+`"` {
			t.Fatalf("%s isn't what was uploaded", d.filename)
		}
	}
	if got := p.get(bob, "files/foo-bar/"+whl.filename+".metadata", "", 200); string(got.body) != meta {
		t.Fatalf("metadata: %q", got.body)
	}
	p.get(bob, "files/foo-bar/"+sdist.filename+".metadata", "", 404)

	// Refused.
	two := p.dist("Foo_Bar", "2.0", "py3-none-any", nil)
	p.upload("", two, 401)
	p.upload("nonsense", two, 401)
	p.upload(fixture.TokenBobReadOnly, two, 403)                                  // no packages:write
	p.upload(carol, p.dist("Foo_Bar", "2.0", "py3-none-any", widgetsSource), 404) // they can't know of the repo
	p.upload(dave, p.dist("site-kit", "1.0", "py3-none-any", map[string][]string{"home_page": {"https://hagane.test/acme/site"}}), 403)
	p.upload(bob, whl, 409)   // the same file again
	p.upload(bob, linux, 409) // whatever its bytes
	wrong := p.dist("Foo_Bar", "2.0", "py3-none-any", nil)
	wrong.fields["sha256_digest"] = []string{sha256hex([]byte("other"))}
	p.upload(bob, wrong, 400)
	wrong = p.dist("Foo_Bar", "2.0", "py3-none-any", nil)
	wrong.fields["md5_digest"] = []string{strings.Repeat("0", 32)}
	p.upload(bob, wrong, 400)
	wrong = p.dist("Foo_Bar", "2.0", "py3-none-any", nil)
	wrong.fields["blake2_256_digest"] = []string{strings.Repeat("0", 64)}
	p.upload(bob, wrong, 400)
	wrong = p.dist("Foo_Bar", "2.0", "py3-none-any", nil)
	delete(wrong.fields, "sha256_digest")
	p.upload(bob, wrong, 400)
	wrong = p.dist("Foo_Bar", "2.0", "py3-none-any", nil)
	wrong.fields["version"] = []string{"2.1"} // the file says 2.0
	p.upload(bob, wrong, 400)
	wrong = p.dist("Foo_Bar", "2.0", "py3-none-any", nil)
	wrong.body = []byte("not a zip")
	wrong.fields["sha256_digest"] = []string{sha256hex(wrong.body)}
	delete(wrong.fields, "md5_digest")
	p.upload(bob, wrong, 400)
	p.upload(bob, p.dist("Foo_Bar", "1.0+local", "py3-none-any", nil), 400)
	p.upload(bob, p.dist("Foo_Bar", "one", "py3-none-any", nil), 400)
	p.upload(bob, p.dist("new-tool", "1.0", "py3-none-any", nil), 400) // which repo?
	p.upload(bob, p.dist("new-tool", "1.0", "py3-none-any", map[string][]string{"home_page": {"https://elsewhere.test/acme/widgets"}}), 400)
	egg := p.dist("Foo_Bar", "2.0", "py3-none-any", nil)
	egg.filename = "Foo_Bar-2.0-py3.12.egg"
	p.upload(bob, egg, 400)

	// Yanking (PEP 592) is deprecating.
	msg := "broken on 3.12"
	y, err := p.as(bob).DeprecateLibraryVersionWithResponse(ctx, "acme", "widgets", "pypi", "foo-bar", "1.0", client.DeprecateLibraryVersion{Message: &msg})
	want(t, "yank", y, err, 200)
	doc = p.project(bob, "foo-bar")
	for _, f := range doc.Files {
		if strings.Contains(f.Filename, "-1.0") && f.Yanked != msg || strings.Contains(f.Filename, "-1.1") && f.Yanked != false {
			t.Errorf("%s yanked %v", f.Filename, f.Yanked)
		}
	}
	if html := string(p.get(bob, "simple/foo-bar/", "", 200).body); strings.Count(html, `data-yanked="broken on 3.12"`) != 3 {
		t.Errorf("yanks: %s", html)
	}

	// Who sees what: a public repo's project is anyone's; a private one's
	// is no outsider's business.
	site := map[string][]string{"project_urls": {"Homepage, https://hagane.test/acme/site/"}}
	kit := p.dist("site-kit", "0.1", "py3-none-any", site)
	p.upload(alice, kit, 200)
	p.get("", "simple/site-kit/", "", 200)
	p.get("", "files/site-kit/"+kit.filename, "", 200)
	p.get("", "simple/foo-bar/", "", 404)
	p.get("", "files/foo-bar/"+whl.filename, "", 404)
	p.get(carol, "simple/foo-bar/", "", 404)
	p.get(carol, "files/foo-bar/"+whl.filename, "", 404)
	p.get(fixture.TokenBobReadOnly, "simple/foo-bar/", "", 403)
	p.get(dave, "simple/foo-bar/", "", 404) // a member of the org, not of the repo
	if root := string(p.get("", "simple/", "", 200).body); strings.Contains(root, "foo-bar") || !strings.Contains(root, "site-kit") {
		t.Errorf("anyone's root: %s", root)
	}
	p.get(bob, "simple/nothing/", "", 404)

	// The API: the version's files, and its claims.
	l, err := p.as(bob).GetLibraryWithResponse(ctx, "acme", "widgets", "pypi", "foo-bar")
	want(t, "the project", l, err, 200)
	if l.JSON200.Install != "pip install foo-bar" || l.JSON200.Registry != "https://hagane.test/api/packages/acme/pypi/" || l.JSON200.Description != "A tool" {
		t.Errorf("%+v", l.JSON200)
	}
	v, err := p.as(bob).GetLibraryVersionWithResponse(ctx, "acme", "widgets", "pypi", "foo-bar", "1.0")
	want(t, "the version", v, err, 200)
	if len(v.JSON200.Files) != 5 || v.JSON200.Claims["repository"] != "https://hagane.test/acme/widgets" || v.JSON200.Deprecated == nil {
		t.Errorf("%+v", v.JSON200)
	}
	for _, f := range v.JSON200.Files {
		if f.Url != "https://hagane.test/api/packages/acme/pypi/files/foo-bar/"+f.Filename {
			t.Errorf("url %s", f.Url)
		}
	}

	// Deleting a version: its files are spent.
	d, err := p.as(bob).DeleteLibraryVersionWithResponse(ctx, "acme", "widgets", "pypi", "foo-bar", "1.1", nil)
	want(t, "a writer deletes", d, err, 403)
	d, err = p.as(alice).DeleteLibraryVersionWithResponse(ctx, "acme", "widgets", "pypi", "foo-bar", "1.1", nil)
	want(t, "delete", d, err, 204)
	if doc := p.project(bob, "foo-bar"); len(doc.Versions) != 1 {
		t.Errorf("versions: %v", doc.Versions)
	}
	p.upload(bob, p.dist("foo.bar", "1.1", "py3-none-any", nil), 400) // never again
	p.upload(bob, p.dist("foo.bar", "1.1", "py2.py3-none-any", nil), 200)

	var events []string
	for _, a := range p.srv.Audit(t) {
		if strings.HasPrefix(a.Event, "package.") {
			events = append(events, a.Event+" "+a.Actor+" "+a.Operation)
		}
	}
	for _, e := range []string{"package.published bob pypiUpload", "package.deprecated bob", "package.deleted alice"} {
		if !strings.Contains(strings.Join(events, ","), e) {
			t.Errorf("no %s in %v", e, events)
		}
	}
}

// TestPypiAgents: an agent's upload is staged, out of the index until a
// person releases it, though its file is fetched by its URL.
func TestPypiAgents(t *testing.T) {
	t.Parallel()
	p := newPypi(t, newHarness(t))
	agent, bob := fixture.TokenAgentBob, fixture.TokenBob
	p.upload(bob, p.dist("tool", "1.0", "py3-none-any", widgetsSource), 200)

	staged := p.dist("tool", "1.1", "py3-none-any", nil)
	if out := p.upload(agent, staged, 200); !strings.Contains(out, "Staged") {
		t.Errorf("%s", out)
	}
	p.upload(agent, p.dist("tool", "1.1", "sdist", nil), 200) // its files join the staged version
	if doc := p.project(bob, "tool"); len(doc.Versions) != 1 || len(doc.Files) != 1 {
		t.Fatalf("a staged version is listed: %+v", doc)
	}
	p.get(agent, "files/tool/"+staged.filename, "", 200)
	p.upload(agent, p.dist("tool", "1.0", "sdist", nil), 403) // a released version's

	asked, err := p.as(agent).ReleaseLibraryVersionWithResponse(ctx, "acme", "widgets", "pypi", "tool", "1.1", nil, client.ReleaseLibraryVersion{})
	want(t, "the agent's release", asked, err, 202)
	rel, err := p.as(bob).ReleaseLibraryVersionWithResponse(ctx, "acme", "widgets", "pypi", "tool", "1.1", nil, client.ReleaseLibraryVersion{})
	want(t, "bob's release", rel, err, 200)
	if doc := p.project(bob, "tool"); len(doc.Versions) != 2 || len(doc.Files) != 3 {
		t.Fatalf("released: %+v", doc)
	}
}

// TestPypiJobs: a job's token uploads with packages: write, by Basic auth
// as twine sends it, and links a new project to the job's repo.
func TestPypiJobs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	p := newPypi(t, h)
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
	p.upload(jobs["reader"], p.dist("built", "1.0", "py3-none-any", nil), 403)
	p.upload(jobs["writer"], p.dist("built", "1.0", "py3-none-any", nil), 200)
	vs, err := p.as(fixture.TokenBob).ListLibraryVersionsWithResponse(ctx, "acme", "widgets", "pypi", "built", nil)
	want(t, "versions", vs, err, 200)
	if v := vs.JSON200.Items[0]; v.Run == nil || v.Run.Number != 1 {
		t.Fatalf("%+v", v)
	}
	p.get(jobs["reader"], "simple/built/", "", 200)
}
