package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// TestNpmCLI runs the real npm against the test server: publish, dist-tag,
// deprecate, install and unpublish. It's skipped where npm isn't on the
// PATH. npm's default registry is an address nothing listens at, so
// nothing reaches the public one.
func TestNpmCLI(t *testing.T) {
	t.Parallel()
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("npm isn't on the PATH")
	}
	h := newHarness(t)
	mux := http.NewServeMux()
	mux.Handle(server.PackagesPrefix, h.srv.Packages())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	host := strings.TrimPrefix(ts.URL, "http://")

	dir := t.TempDir()
	rc := filepath.Join(dir, ".npmrc")
	// The packument's tarball URLs are on HAGANE_BASE_URL (https://hagane.test);
	// replace-registry-host has npm fetch them from the registry's host.
	write(t, rc, strings.Join([]string{
		"registry=http://127.0.0.1:9/",
		"@acme:registry=" + ts.URL + "/api/packages/acme/npm/",
		"//" + host + "/api/packages/acme/npm/:_authToken=" + fixture.TokenBob,
		"replace-registry-host=always",
		"audit=false", "fund=false", "update-notifier=false", "progress=false", "",
	}, "\n"))
	run := func(cwd string, args ...string) string {
		t.Helper()
		cmd := exec.Command(npm, args...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "HOME="+dir, "npm_config_userconfig="+rc, "npm_config_cache="+filepath.Join(dir, "cache"),
			"npm_config_globalconfig="+filepath.Join(dir, "global-npmrc"), "NO_COLOR=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("npm %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	pkg := filepath.Join(dir, "pkg")
	publish := func(version string, args ...string) {
		t.Helper()
		write(t, filepath.Join(pkg, "package.json"), `{"name": "@acme/cli-pkg", "version": "`+version+`", "main": "index.js",
  "description": "Published by the npm CLI", "license": "MIT",
  "repository": {"type": "git", "url": "git+https://hagane.test/acme/widgets.git"}}`)
		write(t, filepath.Join(pkg, "index.js"), "module.exports = '"+version+"';\n")
		run(pkg, append([]string{"publish"}, args...)...)
	}
	publish("1.0.0")
	publish("1.1.0", "--tag", "beta")
	run(pkg, "dist-tag", "add", "@acme/cli-pkg@1.1.0", "latest")
	run(pkg, "deprecate", "@acme/cli-pkg@1.0.0", "use 1.1")

	var tags map[string]string
	if err := json.Unmarshal([]byte(run(pkg, "view", "@acme/cli-pkg", "dist-tags", "--json")), &tags); err != nil || tags["latest"] != "1.1.0" || tags["beta"] != "1.1.0" {
		t.Fatalf("dist-tags: %v %v", tags, err)
	}

	app := filepath.Join(dir, "app")
	write(t, filepath.Join(app, "package.json"), `{"name": "app", "version": "1.0.0", "private": true}`)
	out := run(app, "install", "@acme/cli-pkg@1.0.0")
	if !strings.Contains(out, "use 1.1") {
		t.Errorf("no deprecation warning: %s", out)
	}
	installed := func() string {
		b, err := os.ReadFile(filepath.Join(app, "node_modules", "@acme", "cli-pkg", "package.json"))
		if err != nil {
			t.Fatal(err)
		}
		var pj struct{ Version string }
		_ = json.Unmarshal(b, &pj)
		return pj.Version
	}
	if v := installed(); v != "1.0.0" {
		t.Fatalf("installed %s", v)
	}
	run(app, "install", "@acme/cli-pkg@latest")
	if v := installed(); v != "1.1.0" {
		t.Fatalf("installed %s", v)
	}

	// Unpublishing needs packages:delete; alice has it.
	write(t, rc, strings.Replace(readFile(t, rc), fixture.TokenBob, fixture.TokenAlice, 1))
	run(pkg, "unpublish", "@acme/cli-pkg@1.0.0")
	var versions []string
	if err := json.Unmarshal([]byte(run(pkg, "view", "@acme/cli-pkg", "versions", "--json")), &versions); err != nil ||
		len(versions) != 1 || versions[0] != "1.1.0" {
		t.Fatalf("versions: %v %v", versions, err)
	}
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
