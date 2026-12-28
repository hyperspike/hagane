package server_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/server"
)

// pyBuild makes a tiny project's wheel and sdist with nothing but the
// standard library, as a build backend would lay them out.
const pyBuild = `
import base64, hashlib, io, os, sys, tarfile, zipfile
out, name, version = sys.argv[1:4]
mod = name.replace("-", "_")
dist = mod + "-" + version
meta = ("Metadata-Version: 2.1\nName: %s\nVersion: %s\nSummary: A tiny tool\nRequires-Python: >=3.8\n"
        "Project-URL: Source, https://hagane.test/acme/widgets\n\n" % (name, version))
files = {
    mod + "/__init__.py": "VERSION = %r\n" % version,
    dist + ".dist-info/METADATA": meta,
    dist + ".dist-info/WHEEL": "Wheel-Version: 1.0\nGenerator: hagane-test\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
    dist + ".dist-info/top_level.txt": mod + "\n",
}
record = []
for p, b in files.items():
    d = base64.urlsafe_b64encode(hashlib.sha256(b.encode()).digest()).rstrip(b"=").decode()
    record.append("%s,sha256=%s,%d" % (p, d, len(b.encode())))
record.append(dist + ".dist-info/RECORD,,")
files[dist + ".dist-info/RECORD"] = "\n".join(record) + "\n"
with zipfile.ZipFile(os.path.join(out, dist + "-py3-none-any.whl"), "w", zipfile.ZIP_DEFLATED) as z:
    for p, b in files.items():
        z.writestr(p, b)
with tarfile.open(os.path.join(out, dist + ".tar.gz"), "w:gz") as t:
    for p, b in {"PKG-INFO": meta, mod + "/__init__.py": files[mod + "/__init__.py"],
                 "pyproject.toml": "[project]\nname = %r\nversion = %r\n" % (name, version)}.items():
        data = b.encode()
        info = tarfile.TarInfo(dist + "/" + p)
        info.size = len(data)
        t.addfile(info, io.BytesIO(data))
`

// TestPypiCLI runs the real Python tools against the test server: the
// files are built with python3's standard library; uploaded with twine,
// or uv, or where neither is on the PATH as twine's form from Go; and
// installed with pip into a new virtual environment, from this index
// alone. It's skipped where python3 with venv and pip isn't there. pip
// reads no configuration, and its proxy is an address nothing listens at,
// so nothing reaches pypi.org.
func TestPypiCLI(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 isn't on the PATH")
	}
	if out, err := exec.Command(python, "-I", "-m", "pip", "--version").CombinedOutput(); err != nil {
		t.Skipf("python3 has no pip: %s", out)
	}
	h := newHarness(t)
	var mu sync.Mutex
	var paths []string
	mux := http.NewServeMux()
	mux.Handle(server.PackagesPrefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		h.srv.Packages().ServeHTTP(w, r)
	}))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	p := pypiRig{h, t, ts.URL + "/api/packages/acme/pypi/"}

	dir := t.TempDir()
	env := append(os.Environ(), "HOME="+dir, "PIP_CONFIG_FILE=/dev/null", "PIP_DISABLE_PIP_VERSION_CHECK=1", "PIP_NO_CACHE_DIR=1",
		"PIP_NO_INPUT=1", "PYTHONNOUSERSITE=1", "HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1",
		"UV_NO_CACHE=1", "TWINE_NON_INTERACTIVE=1")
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
	var ran []string
	for _, version := range []string{"1.0", "1.1"} {
		out := filepath.Join(dir, "dist-"+version)
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		run(python, "-I", script, out, "tiny-tool", version)
		whl, sdist := filepath.Join(out, "tiny_tool-"+version+"-py3-none-any.whl"), filepath.Join(out, "tiny_tool-"+version+".tar.gz")
		upload := p.url + "legacy/"
		if twine, err := exec.LookPath("twine"); err == nil {
			run(twine, "upload", "--repository-url", upload, "-u", "__token__", "-p", fixture.TokenBob, "--disable-progress-bar", sdist, whl)
			ran = append(ran, "twine upload")
		} else if uv, err := exec.LookPath("uv"); err == nil {
			run(uv, "publish", "--publish-url", upload, "--username", "__token__", "--password", fixture.TokenBob, sdist, whl)
			ran = append(ran, "uv publish")
		} else {
			for _, f := range []string{sdist, whl} {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				kind := "py3-none-any"
				if strings.HasSuffix(f, ".tar.gz") {
					kind = "sdist"
				}
				d := p.dist("tiny-tool", version, kind, widgetsSource)
				d.filename, d.body = filepath.Base(f), b
				d.fields["sha256_digest"] = []string{sha256hex(b)}
				delete(d.fields, "md5_digest")
				p.upload(fixture.TokenBob, d, 200)
			}
			ran = append(ran, "twine's form from Go (neither twine nor uv is on the PATH)")
		}
	}

	venv := filepath.Join(dir, "venv")
	run(python, "-I", "-m", "venv", venv)
	ran = append(ran, "python3 -m venv")
	vpy := filepath.Join(venv, "bin", "python")
	// The repo is private: the token goes in the index's URL, which pip
	// sends to the files too.
	u, _ := url.Parse(p.url + "simple/")
	u.User = url.UserPassword("__token__", fixture.TokenBob)
	pip := func(args ...string) string {
		t.Helper()
		return run(vpy, append([]string{"-I", "-m", "pip", "install", "--no-deps", "--index-url", u.String(), "--only-binary", ":all:"}, args...)...)
	}
	installed := func() string {
		t.Helper()
		return strings.TrimSpace(run(vpy, "-I", "-c", "import tiny_tool; print(tiny_tool.VERSION)"))
	}
	pip("tiny-tool==1.0")
	ran = append(ran, "pip install")
	if v := installed(); v != "1.0" {
		t.Fatalf("installed %s", v)
	}
	// By another spelling of its name, the newest.
	pip("--upgrade", "Tiny_Tool")
	if v := installed(); v != "1.1" {
		t.Fatalf("installed %s", v)
	}
	mu.Lock()
	metadata := false
	for _, x := range paths {
		metadata = metadata || strings.HasSuffix(x, ".whl.metadata")
	}
	mu.Unlock()
	t.Logf("pip read the core metadata (PEP 658): %v", metadata)

	// Yanked, 1.1 isn't what an unpinned install picks, but pinned it is.
	msg := "broken"
	y, err := p.as(fixture.TokenBob).DeprecateLibraryVersionWithResponse(ctx, "acme", "widgets", "pypi", "tiny-tool", "1.1", client.DeprecateLibraryVersion{Message: &msg})
	want(t, "yank", y, err, 200)
	pip("--force-reinstall", "tiny-tool")
	if v := installed(); v != "1.0" {
		t.Fatalf("installed %s with 1.1 yanked", v)
	}
	if out := pip("--force-reinstall", "tiny-tool==1.1"); !strings.Contains(out, "yanked") {
		t.Errorf("no yank warning: %s", out)
	}
	if v := installed(); v != "1.1" {
		t.Fatalf("installed %s", v)
	}

	// Without the token, the private project isn't there.
	cmd := exec.Command(vpy, "-I", "-m", "pip", "download", "--no-deps", "-d", filepath.Join(dir, "got"), "--index-url", p.url+"simple/", "tiny-tool")
	cmd.Dir, cmd.Env = dir, env
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("installed without a token: %s", out)
	}
	t.Logf("ran: %s; %s", strings.Join(slices.Compact(ran), "; "), strings.TrimSpace(run(vpy, "-I", "-m", "pip", "--version")))
}
