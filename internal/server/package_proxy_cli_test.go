package server_test

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestPackageProxyNpmCLI: the real npm installs a package that only the
// fake upstream has, through the org's registry, as a member. npm's
// registry is Hagane's alone, so nothing reaches registry.npmjs.org.
// Skipped where npm isn't on the PATH.
func TestPackageProxyNpmCLI(t *testing.T) {
	t.Parallel()
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("npm isn't on the PATH")
	}
	o := newPkgProxyRig(t, 0)
	tgz := npmTarball(t, map[string]any{"name": "tiny-up", "version": "1.0.0", "main": "index.js"})
	o.up.set(func() { o.up.npm["tiny-up"] = map[string][]byte{"1.0.0": tgz} })
	o.upstream("npm", "npmjs.org", client.SetPackageUpstream{Enabled: true})

	dir := t.TempDir()
	rc := filepath.Join(dir, ".npmrc")
	host := strings.TrimPrefix(o.ts.URL, "http://")
	// The packument's tarballs are on HAGANE_BASE_URL (https://hagane.test);
	// replace-registry-host has npm fetch them from the registry's host.
	write(t, rc, strings.Join([]string{
		"registry=" + o.ts.URL + "/api/packages/acme/npm/",
		"//" + host + "/api/packages/acme/npm/:_authToken=" + fixture.TokenDave,
		"replace-registry-host=always",
		"audit=false", "fund=false", "update-notifier=false", "progress=false", "",
	}, "\n"))
	app := filepath.Join(dir, "app")
	write(t, filepath.Join(app, "package.json"), `{"name": "app", "version": "1.0.0", "private": true}`)
	cmd := exec.Command(npm, "install", "tiny-up@1.0.0")
	cmd.Dir = app
	cmd.Env = append(os.Environ(), "HOME="+dir, "npm_config_userconfig="+rc, "npm_config_cache="+filepath.Join(dir, "cache"),
		"npm_config_globalconfig="+filepath.Join(dir, "global-npmrc"), "NO_COLOR=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("npm install: %v\n%s", err, out)
	}
	var pj struct{ Version string }
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(app, "node_modules", "tiny-up", "package.json"))), &pj); err != nil || pj.Version != "1.0.0" {
		t.Fatalf("installed %+v %v", pj, err)
	}
	if o.up.count("/npm/tiny-up/-/") != 1 || o.count(`SELECT count(*) FROM proxy_pkg_files WHERE name = 'tiny-up'`) != 1 {
		t.Errorf("fetched %d times, cached %d", o.up.count("/npm/tiny-up/-/"), o.count(`SELECT count(*) FROM proxy_pkg_files WHERE name = 'tiny-up'`))
	}
	out, _ := exec.Command(npm, "--version").Output()
	t.Logf("ran npm %s install through the proxy", strings.TrimSpace(string(out)))
}

// TestPackageProxyPipCLI: the real pip installs a wheel that only the fake
// upstream has, through the org's index. pip reads no configuration, and
// its proxy is an address nothing listens at, so nothing reaches pypi.org.
// Skipped where python3 with venv and pip isn't there.
func TestPackageProxyPipCLI(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 isn't on the PATH")
	}
	if out, err := exec.Command(python, "-I", "-m", "pip", "--version").CombinedOutput(); err != nil {
		t.Skipf("python3 has no pip: %s", out)
	}
	o := newPkgProxyRig(t, 0)
	dir := t.TempDir()
	env := append(os.Environ(), "HOME="+dir, "PIP_CONFIG_FILE=/dev/null", "PIP_DISABLE_PIP_VERSION_CHECK=1", "PIP_NO_CACHE_DIR=1",
		"PIP_NO_INPUT=1", "PYTHONNOUSERSITE=1", "HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1")
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	script := filepath.Join(dir, "build.py")
	write(t, script, pyBuild)
	dist := filepath.Join(dir, "dist")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		t.Fatal(err)
	}
	run(python, "-I", script, dist, "tiny-up", "1.0")
	whl, err := os.ReadFile(filepath.Join(dist, "tiny_up-1.0-py3-none-any.whl"))
	if err != nil {
		t.Fatal(err)
	}
	sdist, err := os.ReadFile(filepath.Join(dist, "tiny_up-1.0.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	o.up.set(func() { o.up.pypi["tiny-up"] = map[string][]byte{"tiny_up-1.0-py3-none-any.whl": whl, "tiny_up-1.0.tar.gz": sdist} })
	o.upstream("pypi", "pypi.org", client.SetPackageUpstream{Enabled: true})

	venv := filepath.Join(dir, "venv")
	run(python, "-I", "-m", "venv", venv)
	vpy := filepath.Join(venv, "bin", "python")
	u, _ := url.Parse(o.ts.URL + "/api/packages/acme/pypi/simple/")
	u.User = url.UserPassword("__token__", fixture.TokenDave)
	run(vpy, "-I", "-m", "pip", "install", "--no-deps", "--index-url", u.String(), "--only-binary", ":all:", "tiny-up==1.0")
	if v := strings.TrimSpace(run(vpy, "-I", "-c", "import tiny_up; print(tiny_up.VERSION)")); v != "1.0" {
		t.Fatalf("installed %s", v)
	}
	if o.up.count("files:/f/tiny-up/tiny_up-1.0-py3-none-any.whl") != 1 ||
		o.count(`SELECT count(*) FROM proxy_pkg_files WHERE name = 'tiny-up' AND filename = 'tiny_up-1.0-py3-none-any.whl'`) != 1 {
		t.Errorf("the wheel was fetched %d times", o.up.count("files:/f/tiny-up/tiny_up-1.0-py3-none-any.whl"))
	}
	// Without a token, pip gets nothing, and the upstream isn't asked.
	before := o.up.count("/pypi/")
	cmd := exec.Command(vpy, "-I", "-m", "pip", "download", "--no-deps", "-d", filepath.Join(dir, "got"), "--index-url", o.ts.URL+"/api/packages/acme/pypi/simple/", "tiny-up")
	cmd.Dir, cmd.Env = dir, env
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("downloaded without a token: %s", out)
	}
	if o.up.count("/pypi/") != before {
		t.Error("the upstream was asked for nobody")
	}
	t.Logf("ran %s through the proxy", strings.TrimSpace(run(vpy, "-I", "-m", "pip", "--version")))
}
