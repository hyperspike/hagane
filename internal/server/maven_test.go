package server_test

import (
	"bytes"
	"crypto/md5"  //nolint:gosec // Maven's
	"crypto/sha1" //nolint:gosec // Maven's
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// mavenRig speaks Maven's repository protocol to the harness's server, as
// Maven's resolver and Gradle do: a PUT a file, Basic auth with a token as
// the password.
type mavenRig struct {
	*harness
	t   *testing.T
	url string // the acme org's repository, with its slash
}

func newMaven(t *testing.T, h *harness) mavenRig {
	mux := http.NewServeMux()
	mux.Handle(server.PackagesPrefix, h.srv.Packages())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return mavenRig{h, t, ts.URL + "/api/packages/acme/maven/"}
}

// do sends body to path below the repository, with token as Basic's
// password (any username), or with "Bearer " before it as a bearer token.
func (m mavenRig) do(token, method, path string, body []byte) npmAnswer {
	m.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	r, _ := http.NewRequest(method, m.url+path, rd)
	switch {
	case strings.HasPrefix(token, "Bearer "):
		r.Header.Set("Authorization", token)
	case token != "":
		r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("deployer:"+token)))
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		m.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return npmAnswer{res.StatusCode, b, res.Header}
}

func (m mavenRig) want(what string, a npmAnswer, code int) npmAnswer {
	m.t.Helper()
	if a.code != code {
		m.t.Fatalf("%s: %d %s, want %d", what, a.code, a.body, code)
	}
	return a
}

func hexSum(b []byte, alg string) string {
	switch alg {
	case "sha1":
		s := sha1.Sum(b) //nolint:gosec // Maven's
		return hex.EncodeToString(s[:])
	case "md5":
		s := md5.Sum(b) //nolint:gosec // Maven's
		return hex.EncodeToString(s[:])
	case "sha256":
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	s := sha512.Sum512(b)
	return hex.EncodeToString(s[:])
}

// deploy PUTs a file and then its .sha1 and .md5, as Maven does.
func (m mavenRig) deploy(token, path string, body []byte, code int) {
	m.t.Helper()
	m.want("deploy "+path, m.do(token, "PUT", path, body), code)
	if code == 201 {
		m.want(path+".sha1", m.do(token, "PUT", path+".sha1", []byte(hexSum(body, "sha1"))), 201)
		m.want(path+".md5", m.do(token, "PUT", path+".md5", []byte(hexSum(body, "md5"))), 201)
	}
}

func mavenPOMOf(group, artifact, version, scm string) []byte {
	s := ""
	if scm != "" {
		s = "<scm><url>" + scm + "</url><connection>scm:git:" + scm + ".git</connection></scm>"
	}
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>` + group + `</groupId>
  <artifactId>` + artifact + `</artifactId>
  <version>` + version + `</version>
  <packaging>jar</packaging>
  <description>A widget, in Java</description>
  <licenses><license><name>MIT</name></license></licenses>
  ` + s + `
</project>
`)
}

const widgetsSCM = "https://hagane.test/acme/widgets"

// release deploys a release's jar, POM and sources, in Maven's order, and
// its metadata.
func (m mavenRig) release(token, version, scm string) (jar []byte) {
	m.t.Helper()
	dir := "com/acme/widgets/" + version + "/"
	jar = []byte("PK\x03\x04 widgets " + version)
	m.deploy(token, dir+"widgets-"+version+".jar", jar, 201)
	m.deploy(token, dir+"widgets-"+version+".pom", mavenPOMOf("com.acme", "widgets", version, scm), 201)
	m.deploy(token, dir+"widgets-"+version+"-sources.jar", []byte("PK\x03\x04 sources "+version), 201)
	m.want("metadata", m.do(token, "PUT", "com/acme/widgets/maven-metadata.xml", []byte("<metadata/>")), 201)
	m.want("metadata.sha1", m.do(token, "PUT", "com/acme/widgets/maven-metadata.xml.sha1", []byte("0000")), 201)
	return jar
}

// snapshot deploys a SNAPSHOT build's jar and POM.
func (m mavenRig) snapshot(token, version, stamp string, n int) []byte {
	m.t.Helper()
	dir := "com/acme/widgets/" + version + "/"
	build := strings.TrimSuffix(version, "SNAPSHOT") + stamp + fmt.Sprintf("-%d", n)
	jar := []byte("PK\x03\x04 widgets " + build)
	m.deploy(token, dir+"widgets-"+build+".jar", jar, 201)
	m.deploy(token, dir+"widgets-"+build+".pom", mavenPOMOf("com.acme", "widgets", version, widgetsSCM), 201)
	m.want("snapshot metadata", m.do(token, "PUT", dir+"maven-metadata.xml", []byte("<metadata/>")), 201)
	return jar
}

func mustHave(t *testing.T, what string, body []byte, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(string(body), p) {
			t.Fatalf("%s: no %s in\n%s", what, p, body)
		}
	}
}

// TestMaven: deploying a release and SNAPSHOTs as Maven does, the metadata
// Hagane builds, downloads and their checksums; what's refused; and who
// sees what.
func TestMaven(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	m := newMaven(t, h)
	alice, bob, carol, dave := fixture.TokenAlice, fixture.TokenBob, fixture.TokenCarol, fixture.TokenDave
	const dir = "com/acme/widgets/1.0/"

	// The jar comes first, and waits for its POM.
	jar := []byte("PK\x03\x04 widgets 1.0")
	m.deploy(bob, dir+"widgets-1.0.jar", jar, 201)
	m.want("before its POM", m.do(bob, "GET", dir+"widgets-1.0.jar", nil), 404)
	m.want("its checksum, wrong", m.do(bob, "PUT", dir+"widgets-1.0.jar.sha1", []byte(strings.Repeat("0", 40))), 400)
	pom := mavenPOMOf("com.acme", "widgets", "1.0", widgetsSCM)
	m.deploy(bob, dir+"widgets-1.0.pom", pom, 201)
	m.deploy("Bearer "+bob, dir+"widgets-1.0-sources.jar", []byte("PK sources"), 201)
	m.deploy(bob, dir+"widgets-1.0.jar.asc", []byte("-----BEGIN PGP SIGNATURE-----"), 201)
	m.want("metadata", m.do(bob, "PUT", "com/acme/widgets/maven-metadata.xml", []byte("<metadata/>")), 201)

	md := m.want("metadata", m.do(bob, "GET", "com/acme/widgets/maven-metadata.xml", nil), 200)
	mustHave(t, "metadata", md.body, "<groupId>com.acme</groupId>", "<artifactId>widgets</artifactId>", "<latest>1.0</latest>",
		"<release>1.0</release>", "<version>1.0</version>", "<lastUpdated>")
	for _, alg := range []string{"sha1", "md5", "sha256", "sha512"} {
		if s := m.want("metadata."+alg, m.do(bob, "GET", "com/acme/widgets/maven-metadata.xml."+alg, nil), 200); string(s.body) != hexSum(md.body, alg) {
			t.Errorf("maven-metadata.xml.%s: %s", alg, s.body)
		}
	}
	got := m.want("the jar", m.do(bob, "GET", dir+"widgets-1.0.jar", nil), 200)
	if !bytes.Equal(got.body, jar) || got.h.Get("Content-Type") != "application/java-archive" {
		t.Fatalf("the jar: %q %s", got.body, got.h.Get("Content-Type"))
	}
	for _, alg := range []string{"sha1", "md5", "sha256", "sha512"} {
		if s := m.want("jar."+alg, m.do(bob, "GET", dir+"widgets-1.0.jar."+alg, nil), 200); string(s.body) != hexSum(jar, alg) {
			t.Errorf("jar.%s: %s", alg, s.body)
		}
	}
	m.want("the POM", m.do(bob, "HEAD", dir+"widgets-1.0.pom", nil), 200)
	m.want("no javadoc", m.do(bob, "GET", dir+"widgets-1.0-javadoc.jar", nil), 404)

	// A release is immutable: the same bytes again are taken, others not.
	m.want("again, the same", m.do(bob, "PUT", dir+"widgets-1.0.jar", jar), 200)
	m.want("again, other bytes", m.do(bob, "PUT", dir+"widgets-1.0.jar", []byte("PK other")), 409)
	m.want("its POM again", m.do(bob, "PUT", dir+"widgets-1.0.pom", mavenPOMOf("com.acme", "widgets", "1.0", "")), 409)
	m.want("a SNAPSHOT without a timestamp", m.do(bob, "PUT", "com/acme/widgets/1.1-SNAPSHOT/widgets-1.1-SNAPSHOT.jar", jar), 400)
	m.want("a POM of another version", m.do(bob, "PUT", "com/acme/widgets/1.1/widgets-1.1.pom", pom), 400)
	m.want("not the layout", m.do(bob, "PUT", dir+"gadgets-1.0.jar", jar), 400)

	// A second release, and SNAPSHOT builds.
	m.release(bob, "1.10", "")
	m.release(bob, "1.9", "")
	m.snapshot(bob, "2.0-SNAPSHOT", "20261227.101010", 1)
	jar2 := m.snapshot(bob, "2.0-SNAPSHOT", "20261227.111111", 2)
	md = m.want("metadata", m.do(bob, "GET", "com/acme/widgets/maven-metadata.xml", nil), 200)
	mustHave(t, "metadata", md.body, "<latest>2.0-SNAPSHOT</latest>", "<release>1.10</release>",
		"<version>1.0</version>\n      <version>1.9</version>\n      <version>1.10</version>\n      <version>2.0-SNAPSHOT</version>")
	snap := m.want("the SNAPSHOT's metadata", m.do(bob, "GET", "com/acme/widgets/2.0-SNAPSHOT/maven-metadata.xml", nil), 200)
	mustHave(t, "the SNAPSHOT's metadata", snap.body, `modelVersion="1.1.0"`, "<version>2.0-SNAPSHOT</version>",
		"<timestamp>20261227.111111</timestamp>", "<buildNumber>2</buildNumber>", "<lastUpdated>20261227111111</lastUpdated>",
		"<extension>jar</extension>\n          <value>2.0-20261227.111111-2</value>", "<extension>pom</extension>\n          <value>2.0-20261227.111111-2</value>")
	if s := m.want("its sha1", m.do(bob, "GET", "com/acme/widgets/2.0-SNAPSHOT/maven-metadata.xml.sha1", nil), 200); string(s.body) != hexSum(snap.body, "sha1") {
		t.Errorf("the SNAPSHOT's metadata's sha1: %s", s.body)
	}
	m.want("build 1", m.do(bob, "GET", "com/acme/widgets/2.0-SNAPSHOT/widgets-2.0-20261227.101010-1.jar", nil), 200)
	if b := m.want("the plain name", m.do(bob, "GET", "com/acme/widgets/2.0-SNAPSHOT/widgets-2.0-SNAPSHOT.jar", nil), 200); !bytes.Equal(b.body, jar2) {
		t.Errorf("the plain name is %q, not the newest build", b.body)
	}
	m.want("a build again", m.do(bob, "PUT", "com/acme/widgets/2.0-SNAPSHOT/widgets-2.0-20261227.101010-1.jar", []byte("other")), 409)

	// Refused.
	m.want("no token", m.do("", "PUT", "com/acme/widgets/3.0/widgets-3.0.jar", jar), 401)
	if a := m.do("", "PUT", "com/acme/widgets/3.0/widgets-3.0.pom", pom); !strings.HasPrefix(a.h.Get("WWW-Authenticate"), "Basic") {
		t.Errorf("no Basic challenge: %v", a.h)
	}
	m.want("not a token", m.do("nonsense", "PUT", "com/acme/widgets/3.0/widgets-3.0.jar", jar), 401)
	m.want("no packages:write", m.do(fixture.TokenBobReadOnly, "PUT", "com/acme/widgets/3.0/widgets-3.0.jar", jar), 403)
	m.want("an outsider's POM", m.do(carol, "PUT", "com/acme/gadgets/1.0/gadgets-1.0.pom", mavenPOMOf("com.acme", "gadgets", "1.0", widgetsSCM)), 404)
	m.want("an outsider's jar", m.do(carol, "PUT", "com/acme/gadgets/1.0/gadgets-1.0.jar", jar), 403)
	m.want("which repo?", m.do(bob, "PUT", "com/acme/gadgets/1.0/gadgets-1.0.pom", mavenPOMOf("com.acme", "gadgets", "1.0", "")), 400)
	m.want("another forge's", m.do(bob, "PUT", "com/acme/gadgets/1.0/gadgets-1.0.pom",
		mavenPOMOf("com.acme", "gadgets", "1.0", "https://elsewhere.test/acme/widgets")), 400)

	// Who sees what: a public repo's package is anyone's; a private one's
	// is a 404 to an outsider, and a challenge to someone not signed in, as
	// a name that isn't here is.
	kit := "com/acme/site-kit/0.1/"
	m.deploy(alice, kit+"site-kit-0.1.jar", jar, 201)
	m.deploy(alice, kit+"site-kit-0.1.pom", mavenPOMOf("com.acme", "site-kit", "0.1", "https://hagane.test/acme/site"), 201)
	m.want("anyone, public", m.do("", "GET", "com/acme/site-kit/maven-metadata.xml", nil), 200)
	m.want("anyone, public jar", m.do("", "GET", kit+"site-kit-0.1.jar", nil), 200)
	m.want("anyone, public sha1", m.do("", "GET", kit+"site-kit-0.1.jar.sha1", nil), 200)
	m.want("a member who may only read", m.do(dave, "PUT", "com/acme/site-kit/0.2/site-kit-0.2.pom",
		mavenPOMOf("com.acme", "site-kit", "0.2", "https://hagane.test/acme/site")), 403)
	m.want("a member who may only read, a jar", m.do(dave, "PUT", "com/acme/site-kit/0.2/site-kit-0.2.jar", jar), 403)
	priv := m.want("anyone, private", m.do("", "GET", "com/acme/widgets/maven-metadata.xml", nil), 401)
	none := m.want("anyone, nothing", m.do("", "GET", "com/acme/nothing/maven-metadata.xml", nil), 401)
	if string(priv.body) != string(none.body) || priv.h.Get("WWW-Authenticate") != `Basic realm="Hagane"` {
		t.Errorf("a private package's answer isn't a missing one's: %q %q", priv.body, none.body)
	}
	m.want("anyone, private jar", m.do("", "GET", dir+"widgets-1.0.jar", nil), 401)
	m.want("an outsider", m.do(carol, "GET", "com/acme/widgets/maven-metadata.xml", nil), 404)
	m.want("an outsider's jar", m.do(carol, "GET", dir+"widgets-1.0.jar", nil), 404)
	m.want("a token without packages:", m.do(fixture.TokenBobReadOnly, "GET", "com/acme/widgets/maven-metadata.xml", nil), 403)

	// The API: the package, its versions with their files, and deleting.
	l, err := m.as(bob).GetLibraryWithResponse(ctx, "acme", "widgets", "maven", "com.acme:widgets")
	want(t, "the package", l, err, 200)
	if l.JSON200.Name != "com.acme:widgets" || l.JSON200.Registry != "https://hagane.test/api/packages/acme/maven/" ||
		!strings.HasPrefix(l.JSON200.Install, "com.acme:widgets:") || l.JSON200.Description != "A widget, in Java" {
		t.Errorf("%+v", l.JSON200)
	}
	v, err := m.as(bob).GetLibraryVersionWithResponse(ctx, "acme", "widgets", "maven", "com.acme:widgets", "1.0")
	want(t, "1.0", v, err, 200)
	if len(v.JSON200.Files) != 4 || v.JSON200.Files[0].Url != "https://hagane.test/api/packages/acme/maven/com/acme/widgets/1.0/widgets-1.0-sources.jar" ||
		v.JSON200.Claims["repository"] != "acme/widgets" || v.JSON200.Claims["license"] != "MIT" || v.JSON200.PublishedBy.Login != "bob" {
		t.Errorf("%+v", v.JSON200)
	}
	d, err := m.as(bob).DeleteLibraryVersionWithResponse(ctx, "acme", "widgets", "maven", "com.acme:widgets", "1.0", nil)
	want(t, "bob deletes", d, err, 403)
	d, err = m.as(alice).DeleteLibraryVersionWithResponse(ctx, "acme", "widgets", "maven", "com.acme:widgets", "1.0", nil)
	want(t, "alice deletes", d, err, 204)
	m.want("deleted", m.do(bob, "GET", dir+"widgets-1.0.jar", nil), 404)
	m.want("never again", m.do(bob, "PUT", dir+"widgets-1.0.pom", pom), 409)
	md = m.want("metadata", m.do(bob, "GET", "com/acme/widgets/maven-metadata.xml", nil), 200)
	if strings.Contains(string(md.body), "<version>1.0</version>") {
		t.Errorf("1.0 is listed still: %s", md.body)
	}

	var events []string
	for _, a := range m.srv.Audit(t) {
		if strings.HasPrefix(a.Event, "package.") {
			events = append(events, a.Event+" "+a.Actor+" "+a.Operation)
		}
	}
	for _, e := range []string{"package.published bob mavenDeploy", "package.deleted alice"} {
		if !strings.Contains(strings.Join(events, ","), e) {
			t.Errorf("no %s in %v", e, events)
		}
	}
}

// TestMavenSnapshots: a SNAPSHOT keeps its newest builds, and the older
// ones go, unless a legal hold keeps them.
func TestMavenSnapshots(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.srv.SetMavenSnapshotBuilds(2)
	m := newMaven(t, h)
	bob := fixture.TokenBob
	const dir = "com/acme/widgets/1.0-SNAPSHOT/"
	for n := 1; n <= 4; n++ {
		m.snapshot(bob, "1.0-SNAPSHOT", fmt.Sprintf("20261227.10101%d", n), n)
	}
	for n, code := range map[int]int{1: 404, 2: 404, 3: 200, 4: 200} {
		m.want(fmt.Sprintf("build %d", n), m.do(bob, "GET", fmt.Sprintf("%swidgets-1.0-20261227.10101%d-%d.jar", dir, n, n), nil), code)
	}
	snap := m.want("metadata", m.do(bob, "GET", dir+"maven-metadata.xml", nil), 200)
	mustHave(t, "metadata", snap.body, "<buildNumber>4</buildNumber>", "<value>1.0-20261227.101014-4</value>")
	m.want("a pruned build again", m.do(bob, "PUT", dir+"widgets-1.0-20261227.101011-1.jar", []byte("again")), 409)
	v, err := m.as(bob).GetLibraryVersionWithResponse(ctx, "acme", "widgets", "maven", "com.acme:widgets", "1.0-SNAPSHOT")
	want(t, "the version", v, err, 200)
	if len(v.JSON200.Files) != 4 {
		t.Errorf("files: %+v", v.JSON200.Files)
	}

	// A legal hold keeps every build.
	if _, err := h.srv.DB.Super.Exec(ctx, `INSERT INTO legal_holds (enterprise_id, scope, org_id, reason, created_by, created_at)
		VALUES ($1, 'org', $2, 'test', $3, now())`, fixture.EnterpriseAcme, fixture.OrgAcme, fixture.Alice); err != nil {
		t.Fatal(err)
	}
	m.snapshot(bob, "1.0-SNAPSHOT", "20261227.101015", 5)
	m.want("build 3, held", m.do(bob, "GET", dir+"widgets-1.0-20261227.101013-3.jar", nil), 200)
}

// TestMavenAgents: an agent's deploy is staged, listed only once a person
// releases it.
func TestMavenAgents(t *testing.T) {
	t.Parallel()
	m := newMaven(t, newHarness(t))
	agent, bob := fixture.TokenAgentBob, fixture.TokenBob
	m.release(bob, "1.0", widgetsSCM)

	dir := "com/acme/widgets/1.1/"
	m.deploy(agent, dir+"widgets-1.1.jar", []byte("PK agent"), 201)
	staged := m.want("an agent's POM", m.do(agent, "PUT", dir+"widgets-1.1.pom", mavenPOMOf("com.acme", "widgets", "1.1", "")), 201)
	if !strings.Contains(string(staged.body), "Staged") {
		t.Errorf("%s", staged.body)
	}
	md := m.want("metadata", m.do(bob, "GET", "com/acme/widgets/maven-metadata.xml", nil), 200)
	if strings.Contains(string(md.body), "1.1") {
		t.Fatalf("a staged version is listed: %s", md.body)
	}
	m.want("its jar, by its path", m.do(agent, "GET", dir+"widgets-1.1.jar", nil), 200)
	m.want("adding to a released version", m.do(agent, "PUT", "com/acme/widgets/1.0/widgets-1.0-javadoc.jar", []byte("PK")), 403)

	rel, err := m.as(bob).ReleaseLibraryVersionWithResponse(ctx, "acme", "widgets", "maven", "com.acme:widgets", "1.1", nil, client.ReleaseLibraryVersion{})
	want(t, "bob's release", rel, err, 200)
	md = m.want("metadata", m.do(bob, "GET", "com/acme/widgets/maven-metadata.xml", nil), 200)
	mustHave(t, "metadata", md.body, "<release>1.1</release>")
}

// TestMavenJobs: a job's token deploys with packages: write, and links a
// new package to the job's repo, whatever its POM says.
func TestMavenJobs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	m := newMaven(t, h)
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
	dir := "com/acme/built/1.0/"
	m.want("packages: read", m.do(jobs["reader"], "PUT", dir+"built-1.0.pom", mavenPOMOf("com.acme", "built", "1.0", "")), 403)
	m.deploy(jobs["writer"], dir+"built-1.0.jar", []byte("PK built"), 201)
	m.deploy(jobs["writer"], dir+"built-1.0.pom", mavenPOMOf("com.acme", "built", "1.0", ""), 201)
	vs, err := m.as(fixture.TokenBob).ListLibraryVersionsWithResponse(ctx, "acme", "widgets", "maven", "com.acme:built", nil)
	want(t, "versions", vs, err, 200)
	if v := vs.JSON200.Items[0]; v.Run == nil || v.Run.Number != 1 || len(v.Files) != 2 {
		t.Fatalf("%+v", v)
	}
	m.want("the reader reads", m.do(jobs["reader"], "GET", dir+"built-1.0.jar", nil), 200)
}
