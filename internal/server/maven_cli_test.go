package server_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// mavenTools is a JDK that runs, or a skip.
func mavenTools(t *testing.T, tool string) string {
	t.Helper()
	bin, err := exec.LookPath(tool)
	if err != nil {
		t.Skip(tool + " isn't on the PATH")
	}
	if out, err := exec.Command("java", "-version").CombinedOutput(); err != nil {
		t.Skipf("%s is on the PATH, but no JDK runs: %s", tool, strings.TrimSpace(string(out)))
	}
	return bin
}

func mavenServer(t *testing.T) (string, *harness) {
	t.Helper()
	h := newHarness(t)
	mux := http.NewServeMux()
	mux.Handle(server.PackagesPrefix, h.srv.Packages())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts.URL + "/api/packages/acme/maven/", h
}

// cachedPlugin is the newest version of a plugin in the user's local
// repository, which the test reads but never writes; "" for none.
func cachedPlugin(m2, artifact string) string {
	dir := filepath.Join(m2, "org", "apache", "maven", "plugins", artifact)
	entries, _ := os.ReadDir(dir)
	var vs []string
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(dir, e.Name(), artifact+"-"+e.Name()+".jar")); err == nil {
			vs = append(vs, e.Name())
		}
	}
	sort.Strings(vs)
	if len(vs) == 0 {
		return ""
	}
	return vs[len(vs)-1]
}

// TestMavenCLI runs the real Maven against the test server: deploy-file
// a tiny jar, then dependency:get it into an empty local repository. Every
// repository is mirrored to the test server, so nothing reaches Central;
// the plugins come from the user's local repository, read as a tail and
// never written. It's skipped without mvn and a JDK, or without the
// plugins cached.
func TestMavenCLI(t *testing.T) {
	t.Parallel()
	mvn := mavenTools(t, "mvn")
	home, _ := os.UserHomeDir()
	m2 := filepath.Join(home, ".m2", "repository")
	deployV, getV := cachedPlugin(m2, "maven-deploy-plugin"), cachedPlugin(m2, "maven-dependency-plugin")
	if deployV == "" || getV == "" {
		t.Skip("Maven can't run offline from Central: maven-deploy-plugin and maven-dependency-plugin aren't in ~/.m2/repository")
	}
	repo, h := mavenServer(t)
	dir := t.TempDir()
	settings := filepath.Join(dir, "settings.xml")
	write(t, settings, `<settings>
  <mirrors><mirror><id>hagane</id><mirrorOf>*</mirrorOf><url>`+repo+`</url></mirror></mirrors>
  <servers><server><id>hagane</id><username>token</username><password>`+fixture.TokenBob+`</password></server></servers>
</settings>
`)
	jar := filepath.Join(dir, "cli-1.0.jar")
	write(t, jar, "PK\x03\x04 a tiny jar")
	pom := filepath.Join(dir, "pom.xml")
	write(t, pom, string(mavenPOMOf("com.acme", "cli", "1.0", widgetsSCM)))
	run := func(local string, args ...string) {
		t.Helper()
		cmd := exec.Command(mvn, append([]string{"-B", "-s", settings, "-Dmaven.repo.local=" + local, "-Dmaven.repo.local.tail=" + m2}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "MAVEN_OPTS=-Djava.net.useSystemProxies=false")
		out, err := cmd.CombinedOutput()
		if err != nil {
			if s := string(out); strings.Contains(s, "Could not resolve") && strings.Contains(s, "plugin") || strings.Contains(s, "Plugin") && strings.Contains(s, "could not be resolved") {
				t.Skipf("Maven can't run offline from Central here:\n%s", out)
			}
			t.Fatalf("mvn %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run(filepath.Join(dir, "deploying"), "org.apache.maven.plugins:maven-deploy-plugin:"+deployV+":deploy-file",
		"-Dfile="+jar, "-DpomFile="+pom, "-Durl="+repo, "-DrepositoryId=hagane")
	m := newMaven(t, h)
	md := m.want("metadata", m.do(fixture.TokenBob, "GET", "com/acme/cli/maven-metadata.xml", nil), 200)
	mustHave(t, "metadata", md.body, "<release>1.0</release>")

	local := filepath.Join(dir, "resolving")
	run(local, "org.apache.maven.plugins:maven-dependency-plugin:"+getV+":get", "-Dartifact=com.acme:cli:1.0", "-Dtransitive=false")
	got, err := os.ReadFile(filepath.Join(local, "com", "acme", "cli", "1.0", "cli-1.0.jar"))
	if err != nil || string(got) != "PK\x03\x04 a tiny jar" {
		t.Fatalf("dependency:get: %q %v", got, err)
	}
	t.Logf("ran %s: deploy-file (maven-deploy-plugin %s) and dependency:get (maven-dependency-plugin %s)", mvn, deployV, getV)
}

// TestGradleCLI is TestMavenCLI with Gradle: maven-publish publishes a
// jar, and another build resolves it, offline from everything else.
func TestGradleCLI(t *testing.T) {
	t.Parallel()
	gradle := mavenTools(t, "gradle")
	repo, h := mavenServer(t)
	dir := t.TempDir()
	repoBlock := `repositories { maven { url = uri("` + repo + `"); isAllowInsecureProtocol = true
    credentials { username = "token"; password = "` + fixture.TokenBob + `" } } }`
	pub := filepath.Join(dir, "pub")
	write(t, filepath.Join(pub, "settings.gradle.kts"), `rootProject.name = "gradle-cli"`+"\n")
	write(t, filepath.Join(pub, "lib.jar"), "PK\x03\x04 a gradle jar")
	write(t, filepath.Join(pub, "build.gradle.kts"), `plugins { `+"`maven-publish`"+` }
publishing {
  publications { create<MavenPublication>("lib") {
    groupId = "com.acme"; artifactId = "gradle-cli"; version = "1.0"
    artifact(file("lib.jar")) { extension = "jar" }
    pom { scm { url.set("`+widgetsSCM+`") } }
  } }
  `+repoBlock+`
}
`)
	use := filepath.Join(dir, "use")
	write(t, filepath.Join(use, "settings.gradle.kts"), `rootProject.name = "use"`+"\n")
	write(t, filepath.Join(use, "build.gradle.kts"), repoBlock+`
val lib by configurations.creating
dependencies { lib("com.acme:gradle-cli:1.0") }
tasks.register<Copy>("fetch") { from(lib); into(layout.buildDirectory.dir("got")) }
`)
	run := func(cwd string, args ...string) {
		t.Helper()
		cmd := exec.Command(gradle, append([]string{"--no-daemon", "-q", "-g", filepath.Join(dir, "gradle-home")}, args...)...)
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("gradle %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run(pub, "publish")
	m := newMaven(t, h)
	mustHave(t, "metadata", m.want("metadata", m.do(fixture.TokenBob, "GET", "com/acme/gradle-cli/maven-metadata.xml", nil), 200).body, "<release>1.0</release>")
	run(use, "fetch")
	got, err := os.ReadFile(filepath.Join(use, "build", "got", "gradle-cli-1.0.jar"))
	if err != nil || string(got) != "PK\x03\x04 a gradle jar" {
		t.Fatalf("resolved: %q %v", got, err)
	}
	t.Logf("ran %s: publish and a resolve", gradle)
}
