package extract_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// Python external references (docs/decisions/reference-graphs.md): uses
// of modules from declared distributions by their dotted path, at the
// version the lockfile pins, and a package's __init__ re-exports.
func TestPythonExternalRefs(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pyproject.toml": "[project]\nname = \"App\"\ndependencies = [\n  \"requests>=2.31\",\n  \"PyYAML~=6.0\",\n]\n\n[dependency-groups]\ndev = [\"pytest>=8\"]\n",
		"uv.lock": "version = 1\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\nsource = { editable = \".\" }\n\n" +
			"[[package]]\nname = \"requests\"\nversion = \"2.32.3\"\nsource = { registry = \"https://pypi.org/simple\" }\ndependencies = [\n    { name = \"urllib3\" },\n]\n" +
			"sdist = { url = \"https://files.pythonhosted.org/x.tar.gz\", hash = \"sha256:aa\" }\n\n" +
			"[[package]]\nname = \"pyyaml\"\nversion = \"6.0.2\"\nsource = { registry = \"https://pypi.org/simple\" }\n\n" +
			"[[package]]\nname = \"urllib3\"\nversion = \"2.2.3\"\nsource = { registry = \"https://pypi.org/simple\" }\n",
		"app/__init__.py": "",
		"app/main.py": `import requests
import yaml as y
from requests.adapters import HTTPAdapter
import os

def fetch(url):
    s = requests.Session()
    s.mount("https://", HTTPAdapter())
    return y.safe_load(requests.get(url).text)
`,
		"requirements-dev.txt": "pytest==8.3.3 \\\n    --hash=sha256:bb\n-r requirements.txt\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	var got []string
	for _, f := range g.Files {
		for _, x := range f.ExternalRefs {
			got = append(got, strings.Join([]string{x.Src, x.Kind, x.Package, x.Version, x.Target}, " "))
		}
	}
	slices.Sort(got)
	for _, w := range []string{
		"app/main.py imports requests 2.32.3 requests.adapters.HTTPAdapter",
		"app/main.py::fetch calls requests 2.32.3 requests.Session",
		"app/main.py::fetch calls requests 2.32.3 requests.get",
		"app/main.py::fetch calls requests 2.32.3 requests.adapters.HTTPAdapter",
		"app/main.py::fetch calls pyyaml 6.0.2 yaml.safe_load",
	} {
		if !slices.Contains(got, w) {
			t.Errorf("missing %q in\n%s", w, strings.Join(got, "\n"))
		}
	}
	for _, x := range got {
		if strings.Contains(x, " os") {
			t.Errorf("the standard library is no dependency: %q", x)
		}
	}
	g.WantEdges(t, map[string]string{
		"pyproject.toml::app -imports-> dep:pypi:requests": codegraph.ProvenanceExtracted,
		"pyproject.toml::app -imports-> dep:pypi:pytest":   codegraph.ProvenanceExtracted,
		"dep:pypi:requests -imports-> dep:pypi:urllib3":    codegraph.ProvenanceExtracted,
		"requirements-dev.txt -imports-> dep:pypi:pytest":  codegraph.ProvenanceExtracted,
		"app/main.py -imports-> dep:pypi:requests":         codegraph.ProvenanceExtracted,
	})
	if a := g.Nodes["dep:pypi:pytest"].Attrs; a["locked"] == nil {
		t.Errorf("pytest's pin: %v", a)
	}
	if err := codegraph.Validate(codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40),
		Extractor: "codeboard/1", Full: true, Files: g.Files}); err != nil {
		t.Fatal(err)
	}

	lib := writeTree(t, map[string]string{
		"requests/__init__.py": "from .sessions import Session\nfrom .api import *\nfrom . import adapters\n",
		"requests/sessions.py": "class Session:\n    def mount(self, prefix, adapter): pass\n",
		"requests/api.py":      "def get(url): pass\n",
		"requests/adapters.py": "class HTTPAdapter: pass\n",
	})
	d := extracttest.RunAll(t, lib, languages.All()...)
	re, _ := d.Nodes["requests/__init__.py"].Attrs["reexports"].([]any)
	var pairs []string
	for _, p := range re {
		a := p.([]any)
		pairs = append(pairs, a[0].(string)+" -> "+a[1].(string))
	}
	slices.Sort(pairs)
	if want := []string{"requests.* -> requests.api.*", "requests.Session -> requests.sessions.Session"}; !slices.Equal(pairs, want) {
		t.Errorf("reexports %v, want %v", pairs, want)
	}
	if q := d.Nodes["requests/sessions.py::Session.mount"].QualifiedName; q != "requests.sessions.Session.mount" {
		t.Errorf("qualified name %q", q)
	}
}
