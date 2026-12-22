// Package just extracts justfiles (justfile, Justfile, .justfile, *.just)
// into the code graph: a `recipe` node per recipe (`justfile::test`) with
// its parameters in the signature and its `[doc]` attribute or comment as
// summary, dependencies and `just x` lines as calls, `import` and `mod` as
// imports, and recipe commands read by the shared command recogniser, as
// for Make. See docs/decisions/extraction-coverage.md.
package just

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the Just extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "just" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// IsJustfile reports justfile, Justfile, .justfile and *.just.
func IsJustfile(name string) bool {
	switch strings.ToLower(name) {
	case "justfile", ".justfile":
		return true
	}
	return strings.HasSuffix(name, ".just")
}

const maxFile = 1 << 20

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, IsJustfile, func(rel string) error {
		paths = append(paths, rel)
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	var (
		files    []codegraph.File
		refs     []extract.Ref
		warnings []string
	)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		src, err := fs.ReadFile(fsys, p)
		if err != nil {
			warnings = append(warnings, p+": "+err.Error())
			continue
		}
		if len(src) > maxFile {
			warnings = append(warnings, p+": skipped: too large")
			continue
		}
		f, r := parse(fsys, p, string(src))
		files = append(files, f)
		refs = append(refs, r...)
	}
	return files, refs, warnings, nil
}

var (
	assignRe   = regexp.MustCompile(`^(export\s+)?([A-Za-z_][A-Za-z0-9_-]*)\s*:=\s*(.*)$`)
	headerRe   = regexp.MustCompile(`^@?([A-Za-z_][A-Za-z0-9_-]*)\b`)
	attrRe     = regexp.MustCompile(`^\[(.*)\]\s*$`)
	docRe      = regexp.MustCompile(`\bdoc\(\s*(?:'([^']*)'|"((?:[^"\\]|\\.)*)")\s*\)`)
	envCallRe  = regexp.MustCompile(`\benv(?:_var(?:_or_default)?)?\(\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]`)
	interpRe   = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)
	shellEnvRe = regexp.MustCompile(`\$(?:\{([A-Z_][A-Z0-9_]*)[}:]|([A-Z_][A-Z0-9_]*)\b)`)
	keywords   = map[string]bool{"set": true, "alias": true, "export": true, "import": true, "mod": true, "unexport": true}
)

type recipe struct {
	idx   int // index in file.Nodes
	deps  []dep
	body  []bodyLine
	shell bool // a shebang recipe
}

type dep struct {
	name string
	line int
}

type bodyLine struct {
	text string
	line int
}

type parser struct {
	fsys     fs.FS
	rel, dir string
	f        codegraph.File
	refs     []extract.Ref
	vars     map[string]string
	exported map[string]bool
	setExp   bool
	recipes  map[string]*recipe
	order    []*recipe
	edges    map[[3]string]bool
}

func parse(fsys fs.FS, rel, src string) (codegraph.File, []extract.Ref) {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	p := &parser{fsys: fsys, rel: rel, dir: path.Dir(rel), vars: map[string]string{}, exported: map[string]bool{},
		recipes: map[string]*recipe{}, edges: map[[3]string]bool{}}
	p.f = codegraph.File{Path: rel, Language: "just", Nodes: []codegraph.Node{{Key: rel, Kind: "file",
		Name: path.Base(rel), StartLine: 1, EndLine: max(len(strings.Split(strings.TrimRight(src, "\n"), "\n")), 1)}}}
	var (
		cur      *recipe
		comment  string
		attrs    []string
		assigned []struct {
			name string
			line int
		}
	)
	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		n := i + 1
		if cur != nil && (strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t") || strings.TrimSpace(raw) == "") {
			if t := strings.TrimSpace(raw); t != "" {
				if len(cur.body) == 0 && strings.HasPrefix(t, "#!") {
					cur.shell = true
				}
				cur.body = append(cur.body, bodyLine{t, n})
				p.f.Nodes[cur.idx].EndLine = n
			}
			continue
		}
		cur = nil
		line := strings.TrimSpace(raw)
		// Line continuations in assignments and headers.
		for strings.HasSuffix(line, "\\") && i+1 < len(lines) {
			i++
			line = strings.TrimSuffix(line, "\\") + " " + strings.TrimSpace(lines[i])
		}
		switch {
		case line == "":
			comment, attrs = "", nil
			continue
		case strings.HasPrefix(line, "#"):
			comment = strings.TrimSpace(strings.TrimLeft(line, "#"))
			continue
		case attrRe.MatchString(line):
			attrs = append(attrs, attrRe.FindStringSubmatch(line)[1])
			continue
		}
		word, rest, _ := strings.Cut(line, " ")
		rest = strings.TrimSpace(rest)
		switch {
		case word == "set":
			if rest == "export" || strings.HasPrefix(rest, "export ") && strings.Contains(rest, "true") {
				p.setExp = true
			}
		case word == "import" || word == "import?":
			if t, ok := p.path(unquote(rest)); ok {
				p.refs = append(p.refs, extract.Ref{Src: rel, Kind: "imports", Line: n, Path: t})
			}
		case word == "mod" || word == "mod?":
			p.mod(rest, n)
		case word == "alias", word == "unexport":
		case assignRe.MatchString(line):
			m := assignRe.FindStringSubmatch(line)
			if m[1] != "" {
				p.exported[m[2]] = true
				p.env(rel, m[2], "configures", n)
			}
			if v := unquote(m[3]); v != "" && !strings.ContainsAny(m[3], "`({") {
				p.vars[m[2]] = v
			}
			p.envCalls(rel, m[3], n)
			assigned = append(assigned, struct {
				name string
				line int
			}{m[2], n})
		case headerRe.MatchString(line) && !keywords[word] && colon(line) >= 0:
			cur = p.recipe(line, n, comment, attrs)
		}
		comment, attrs = "", nil
	}
	if p.setExp {
		for _, a := range assigned {
			p.env(rel, a.name, "configures", a.line)
		}
	}
	p.finish()
	return p.f, p.refs
}

// colon is the index of the colon ending a recipe header: outside quotes,
// parentheses and {{ }}, and not part of :=.
func colon(s string) int {
	var quote byte
	depth := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '(' || c == '{':
			depth++
		case c == ')' || c == '}':
			depth--
		case c == ':' && depth == 0:
			if i+1 < len(s) && s[i+1] == '=' {
				return -1
			}
			return i
		}
	}
	return -1
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, " #"); i >= 0 && s[0] != '\'' && s[0] != '"' {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) >= 2 && (s[0] == '\'' || s[0] == '"') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

// path joins a literal path to the justfile's directory.
func (p *parser) path(w string) (string, bool) {
	if w == "" || strings.ContainsAny(w, "$*?[{`") || path.IsAbs(w) {
		return "", false
	}
	t := path.Join(p.dir, w)
	if t == ".." || strings.HasPrefix(t, "../") {
		return "", false
	}
	return t, true
}

func (p *parser) exists(t string) bool {
	st, err := fs.Stat(p.fsys, t)
	return err == nil && st.Mode().IsRegular()
}

// mod imports a submodule: `mod name` (name.just, name/mod.just,
// name/justfile, name/.justfile) or `mod name 'path'`.
func (p *parser) mod(rest string, n int) {
	name, file, _ := strings.Cut(rest, " ")
	if file = unquote(file); file != "" {
		if t, ok := p.path(file); ok {
			p.refs = append(p.refs, extract.Ref{Src: p.rel, Kind: "imports", Line: n, Path: t})
		}
		return
	}
	for _, c := range []string{name + ".just", name + "/mod.just", name + "/justfile", name + "/Justfile", name + "/.justfile"} {
		if t, ok := p.path(c); ok && p.exists(t) {
			p.refs = append(p.refs, extract.Ref{Src: p.rel, Kind: "imports", Line: n, Path: t})
			return
		}
	}
}

// recipe records a recipe header: name, parameters, dependencies.
func (p *parser) recipe(line string, n int, comment string, attrs []string) *recipe {
	c := colon(line)
	head, deps := strings.TrimSpace(line[:c]), strings.TrimSpace(line[c+1:])
	name := headerRe.FindStringSubmatch(head)[1]
	r := &recipe{}
	if prev := p.recipes[name]; prev != nil {
		return prev // duplicate (allowed with set allow-duplicate-recipes): the first
	}
	summary := comment
	private := strings.HasPrefix(name, "_")
	for _, a := range attrs {
		if m := docRe.FindStringSubmatch(a); m != nil {
			summary = m[1] + m[2]
		}
		for _, part := range strings.Split(a, ",") {
			if strings.TrimSpace(part) == "private" {
				private = true
			}
		}
	}
	nd := codegraph.Node{Key: p.rel + "::" + name, Kind: "recipe", Name: name, StartLine: n, EndLine: n,
		Signature: strings.Join(strings.Fields(strings.TrimPrefix(head, "@")), " "), Summary: summary}
	if private {
		nd.Attrs = map[string]any{"private": true}
	}
	p.f.Nodes = append(p.f.Nodes, nd)
	r.idx = len(p.f.Nodes) - 1
	p.recipes[name] = r
	p.order = append(p.order, r)
	p.envCalls(nd.Key, head, n)
	// Dependencies: name, (name args), and subsequent ones after &&.
	deps = strings.ReplaceAll(deps, "&&", " ")
	for _, tok := range depTokens(deps) {
		r.deps = append(r.deps, dep{tok, n})
	}
	return r
}

// depTokens are the recipe names in a dependency list.
func depTokens(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		switch s[i] {
		case ' ', '\t':
			i++
		case '#':
			return out
		case '(':
			j := strings.IndexByte(s[i:], ')')
			if j < 0 {
				j = len(s) - i - 1
			}
			if f := strings.Fields(s[i+1 : i+j]); len(f) > 0 {
				out = append(out, f[0])
			}
			i += j + 1
		default:
			j := i
			for j < len(s) && s[j] != ' ' && s[j] != '\t' && s[j] != '(' {
				j++
			}
			out = append(out, s[i:j])
			i = j
		}
	}
	return out
}

func (p *parser) edge(src, dst, kind string, n int) {
	if src == dst || p.edges[[3]string{src, dst, kind}] {
		return
	}
	p.edges[[3]string{src, dst, kind}] = true
	p.f.Edges = append(p.f.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind,
		Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: n})
}

func (p *parser) env(src, name, kind string, n int) {
	if extract.EnvName(name) {
		p.edge(src, extract.EnvKey(name), kind, n)
	}
}

// envCalls links env("X") and env_var("X") to the variables they read.
func (p *parser) envCalls(src, s string, n int) {
	for _, m := range envCallRe.FindAllStringSubmatch(s, -1) {
		p.env(src, m[1], "references", n)
	}
}

// finish links dependencies and recipe bodies once every recipe is known.
func (p *parser) finish() {
	for _, r := range p.order {
		src := p.f.Nodes[r.idx].Key
		p.edge(p.rel, src, "contains", p.f.Nodes[r.idx].StartLine)
		for _, d := range r.deps {
			if _, ok := p.recipes[d.name]; ok {
				p.edge(src, p.rel+"::"+d.name, "calls", d.line)
			}
		}
		for _, b := range r.body {
			p.body(src, b)
		}
	}
	slices.SortFunc(p.f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(p.f.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		if x := strings.Compare(a.Dst, b.Dst); x != 0 {
			return x
		}
		return strings.Compare(a.Kind, b.Kind)
	})
}

// body links one recipe line: env reads, `just x` calls, and what it runs.
func (p *parser) body(src string, b bodyLine) {
	p.envCalls(src, b.text, b.line)
	text := strings.TrimLeft(b.text, "@-")
	for _, m := range shellEnvRe.FindAllStringSubmatch(text, -1) {
		if name := m[1] + m[2]; !p.exported[name] {
			p.env(src, name, "references", b.line)
		}
	}
	// Interpolations: literal variables expand, anything else is opaque.
	text = interpRe.ReplaceAllStringFunc(text, func(m string) string {
		inner := interpRe.FindStringSubmatch(m)[1]
		if inner == "just_executable()" {
			return "just"
		}
		if v, ok := p.vars[inner]; ok {
			return v
		}
		return "$"
	})
	for _, cmd := range strings.FieldsFunc(text, func(r rune) bool { return r == ';' || r == '&' || r == '|' }) {
		f := strings.Fields(cmd)
		if len(f) < 2 || f[0] != "just" {
			continue
		}
		for _, a := range f[1:] {
			if strings.HasPrefix(a, "-") || strings.Contains(a, "=") {
				break
			}
			if _, ok := p.recipes[a]; ok {
				p.edge(src, p.rel+"::"+a, "calls", b.line)
			}
			break
		}
	}
	p.refs = append(p.refs, extract.Ref{Src: src, Kind: "references", Line: b.line, Command: text})
	for _, t := range extract.CommandTargets(text) {
		if f, ok := p.path(t.Path); ok {
			p.refs = append(p.refs, extract.Ref{Src: src, Kind: "references", Line: b.line, Path: f})
			if c, ok := p.path(t.Context); ok && t.Context != "" {
				p.refs = append(p.refs, extract.Ref{Src: src, Path: f, Context: c})
			}
			for _, img := range t.Images {
				p.refs = append(p.refs, extract.Ref{Src: src, Path: f, Image: img})
			}
		}
	}
}
