package manifest

import (
	"bufio"
	"bytes"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Python manifests (docs/decisions/package-manifests.md): requirements
// files, pyproject.toml (PEP 621 [project], PEP 735 [dependency-groups],
// Poetry's tables), and uv.lock and poetry.lock. Distribution names are
// normalized as PEP 503 says, so "PyYAML", "pyyaml" and "py_yaml" are one
// dependency node, pypi:pyyaml.

// NormalizePyPI is a distribution name's PEP 503 normal form.
func NormalizePyPI(name string) string {
	return strings.ToLower(pypiSep.ReplaceAllString(strings.TrimSpace(name), "-"))
}

var (
	pypiSep = regexp.MustCompile(`[-_.]+`)
	// pep508 is a requirement's name, extras and version specifier.
	pep508 = regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9._-]*)\s*(\[[^\]]*\])?\s*(\(?\s*([<>=!~][^;@#]*?)\s*\)?)?\s*(;.*)?$`)
)

func isRequirements(name string) bool {
	return strings.HasSuffix(name, ".txt") && (strings.HasPrefix(name, "requirements") || strings.HasPrefix(name, "requires") ||
		strings.Contains(name, "-requirements") || strings.HasPrefix(name, "constraints"))
}

// parseRequirement splits a PEP 508 requirement; ok is false for URLs,
// paths and options.
func parseRequirement(s string) (name, spec string, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "-") || strings.Contains(s, "://") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "/") ||
		strings.Contains(s, " @ ") {
		return "", "", false
	}
	m := pep508.FindStringSubmatch(s)
	if m == nil {
		return "", "", false
	}
	return NormalizePyPI(m[1]), strings.TrimSpace(m[4]), true
}

// pinned is the version an exact specifier pins ("==1.2.3"), else "".
func pinned(spec string) string {
	v, ok := strings.CutPrefix(spec, "==")
	if !ok || strings.ContainsAny(v, ",*<>!~ ") {
		return ""
	}
	return strings.TrimSpace(v)
}

// requirements reads a requirements file: each requirement imports its
// dependency from the file, and an exact pin also locks it, with the
// sha256 of its first --hash.
func (s *state) requirements(rel string) {
	b, err := fs.ReadFile(s.fsys, rel)
	if err != nil {
		return
	}
	out := codegraph.File{Path: rel, Language: "text", Nodes: []codegraph.Node{fileNode(rel, b)}}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var logical strings.Builder
	start, line := 0, 0
	flush := func() {
		text := logical.String()
		logical.Reset()
		if i := strings.Index(text, " #"); i >= 0 {
			text = text[:i]
		}
		var hash string
		if i := strings.Index(text, "--hash=sha256:"); i >= 0 {
			hash = "sha256:" + strings.Fields(text[i+len("--hash=sha256:"):])[0]
		}
		if i := strings.Index(text, " --"); i >= 0 {
			text = text[:i]
		}
		name, spec, ok := parseRequirement(text)
		if !ok {
			return
		}
		s.declare(rel, start, extract.Dependency{Ecosystem: extract.EcoPyPI, Name: name, Manifest: rel, Version: spec})
		if v := pinned(spec); v != "" {
			s.locked(extract.Dependency{Ecosystem: extract.EcoPyPI, Name: name, Manifest: rel, Locked: v, Checksum: hash})
		}
	}
	for sc.Scan() {
		line++
		t := sc.Text()
		if strings.HasPrefix(strings.TrimSpace(t), "#") {
			continue
		}
		if logical.Len() == 0 {
			start = line
		}
		cont := strings.HasSuffix(strings.TrimRight(t, " \t"), "\\")
		logical.WriteString(strings.TrimSuffix(strings.TrimRight(t, " \t"), "\\"))
		logical.WriteByte(' ')
		if !cont {
			flush()
		}
	}
	flush()
	s.files = append(s.files, out)
}

// pyproject reads pyproject.toml: [project] gives the package a node that
// imports its dependencies, optional ones (extras) with scope "optional";
// [dependency-groups] and Poetry's dev groups with scope dev.
func (s *state) pyproject(rel string) {
	b, err := fs.ReadFile(s.fsys, rel)
	if err != nil {
		return
	}
	entries := parseTOML(b)
	out := codegraph.File{Path: rel, Language: "toml", Nodes: []codegraph.Node{fileNode(rel, b)}}
	src := rel
	for _, e := range entries {
		if p := e.path; len(p) == 2 && (p[0] == "project" || p[0] == "tool.poetry") && p[1] == "name" ||
			len(p) == 3 && p[0] == "tool" && p[1] == "poetry" && p[2] == "name" {
			if name := NormalizePyPI(e.str); name != "" && src == rel {
				src = rel + "::" + name
				out.Nodes = append(out.Nodes, codegraph.Node{Key: src, Kind: "package", Name: e.str, QualifiedName: name,
					StartLine: e.line, EndLine: e.line, Attrs: manifestAttrs()})
				out.Edges = append(out.Edges, edge(rel, src, "contains", e.line))
			}
		}
	}
	declare := func(req string, line int, scope string) {
		if name, spec, ok := parseRequirement(req); ok {
			s.declare(src, line, extract.Dependency{Ecosystem: extract.EcoPyPI, Name: name, Manifest: rel, Version: spec, Scope: scope})
		}
	}
	for _, e := range entries {
		p := e.path
		switch {
		case len(p) == 2 && p[0] == "project" && p[1] == "dependencies" && e.isArr:
			for _, r := range e.arr {
				declare(r, e.line, "")
			}
		case len(p) == 3 && p[0] == "project" && p[1] == "optional-dependencies" && e.isArr:
			for _, r := range e.arr {
				declare(r, e.line, "optional")
			}
		case len(p) == 2 && p[0] == "dependency-groups" && e.isArr:
			for _, r := range e.arr {
				declare(r, e.line, extract.ScopeDev)
			}
		case len(p) >= 4 && p[0] == "tool" && p[1] == "poetry" && (p[2] == "dependencies" || p[2] == "dev-dependencies"):
			fallthrough
		case len(p) >= 6 && p[0] == "tool" && p[1] == "poetry" && p[2] == "group" && p[4] == "dependencies":
			name := p[3]
			scope := ""
			if p[2] == "dev-dependencies" {
				scope = extract.ScopeDev
			}
			if p[2] == "group" {
				name, scope = p[5], extract.ScopeDev
			}
			last := p[len(p)-1]
			if strings.EqualFold(name, "python") || len(p) > 4 && p[2] != "group" && last != "version" ||
				p[2] == "group" && len(p) > 6 && last != "version" {
				continue
			}
			s.declare(src, e.line, extract.Dependency{Ecosystem: extract.EcoPyPI, Name: NormalizePyPI(name), Manifest: rel,
				Version: e.str, Scope: scope})
		}
	}
	s.files = append(s.files, out)
}

var lockDepName = regexp.MustCompile(`name\s*=\s*"([^"]+)"`)

// pythonLock reads uv.lock or poetry.lock: each [[package]]'s version and
// its dependencies, and, for uv, whether it comes from PyPI. The manifest
// is pyproject.toml beside it.
func (s *state) pythonLock(rel string) {
	b, err := fs.ReadFile(s.fsys, rel)
	if err != nil {
		return
	}
	type pkg struct {
		name, version, registry, hash string
		virtual                       bool
		deps                          []string
	}
	var pkgs []*pkg
	byIdx := map[string]*pkg{}
	for _, e := range parseTOML(b) {
		p := e.path
		if len(p) < 3 || p[0] != "package" || !strings.HasPrefix(p[1], "#") {
			continue
		}
		pk := byIdx[p[1]]
		if pk == nil {
			pk = &pkg{}
			byIdx[p[1]] = pk
			pkgs = append(pkgs, pk)
		}
		switch {
		case len(p) == 3 && p[2] == "name":
			pk.name = e.str
		case len(p) == 3 && p[2] == "version":
			pk.version = e.str
		case len(p) == 4 && p[2] == "source" && p[3] == "registry":
			pk.registry = e.str
		case len(p) == 4 && p[2] == "source" && (p[3] == "virtual" || p[3] == "editable" || p[3] == "path" || p[3] == "directory"):
			pk.virtual = true
		case len(p) == 3 && p[2] == "dependencies":
			// uv: an array of inline tables, which the reader skips; read
			// the value's own text, from its line to its closing bracket.
			for _, m := range lockDepName.FindAllStringSubmatch(arrayText(b, e.line), -1) {
				pk.deps = append(pk.deps, m[1])
			}
		case len(p) == 4 && p[2] == "dependencies":
			pk.deps = append(pk.deps, p[3]) // poetry: [package.dependencies]
		case len(p) == 4 && p[2] == "sdist" && p[3] == "hash" && pk.hash == "":
			pk.hash = e.str
		}
	}
	manifest := path.Join(path.Dir(rel), "pyproject.toml")
	for _, pk := range pkgs {
		if pk.name == "" || pk.version == "" || pk.virtual {
			continue
		}
		name := NormalizePyPI(pk.name)
		reg := ""
		switch {
		case strings.HasPrefix(pk.registry, "https://pypi.org/"):
			reg = "public"
		case pk.registry != "":
			reg = "private"
		}
		s.locked(extract.Dependency{Ecosystem: extract.EcoPyPI, Name: name, Manifest: manifest, Locked: pk.version,
			Checksum: pk.hash, Registry: reg})
		for _, d := range pk.deps {
			s.locked(extract.Dependency{Ecosystem: extract.EcoPyPI, Name: NormalizePyPI(d), Manifest: manifest, From: name})
		}
	}
}

// arrayText is the text of the array value starting on line (1-based),
// through its closing bracket.
func arrayText(b []byte, line int) string {
	lines := strings.Split(string(b), "\n")
	if line < 1 || line > len(lines) {
		return ""
	}
	var out strings.Builder
	depth, started := 0, false
	for _, l := range lines[line-1:] {
		if !started {
			i := strings.Index(l, "[")
			if i < 0 {
				return ""
			}
			l, started = l[i:], true
		}
		for i := 0; i < len(l); i++ {
			switch l[i] {
			case '[':
				depth++
			case ']':
				depth--
				if depth == 0 {
					out.WriteString(l[:i+1])
					return out.String()
				}
			}
		}
		out.WriteString(l)
		out.WriteByte('\n')
	}
	return out.String()
}
