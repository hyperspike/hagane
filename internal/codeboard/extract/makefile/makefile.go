// Package makefile extracts Makefiles (GNU make, including Kbuild) into
// the code graph: a `target` node per explicit target, keyed by file
// (`Makefile::test`), with prerequisites and `$(MAKE) x` recipes as calls
// between targets, includes as imports, and references to the files,
// scripts, Go packages, Dockerfiles, environment variables and Kconfig
// symbols the rules name. Recipes are shell; only extract.CommandTargets
// reads them. See docs/decisions/extraction-coverage.md.
package makefile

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

// Extractor is the Make extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "make" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// IsMakefile reports whether a file name is a Makefile: Makefile,
// makefile, GNUmakefile, Kbuild, or *.mk and *.make.
func IsMakefile(name string) bool {
	switch name {
	case "Makefile", "makefile", "GNUmakefile", "Kbuild":
		return true
	}
	e := path.Ext(name)
	return e == ".mk" || e == ".make"
}

// maxFile bounds a Makefile's size; larger ones are generated.
const maxFile = 4 << 20

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, IsMakefile, func(rel string) error {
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

// line is a logical line: backslash continuations joined.
type line struct {
	text   string
	n      int // first physical line
	recipe bool
}

func logicalLines(src string) []line {
	var out []line
	phys := strings.Split(src, "\n")
	for i := 0; i < len(phys); i++ {
		start := i
		text := strings.TrimSuffix(phys[i], "\r")
		recipe := strings.HasPrefix(text, "\t")
		for continued(text) && i+1 < len(phys) {
			i++
			text = text[:len(text)-1] + " " + strings.TrimSpace(strings.TrimSuffix(phys[i], "\r"))
		}
		out = append(out, line{text: text, n: start + 1, recipe: recipe})
	}
	return out
}

// continued reports a line ending in an odd number of backslashes.
func continued(s string) bool {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// stripComment drops a # comment (not \#) and returns it separately.
func stripComment(s string) (code, comment string) {
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && (i == 0 || s[i-1] != '\\') {
			return s[:i], s[i:]
		}
	}
	return s, ""
}

var (
	assignRe = regexp.MustCompile(`^((?:(?:override|export|private)\s+)*)((?:[A-Za-z0-9_.\-]|\$\([A-Za-z0-9_]+\))+)\s*(:::=|::=|:=|\?=|\+=|!=|=)\s*(.*)$`)
	varRefRe = regexp.MustCompile(`\$[({]([A-Za-z0-9_.\-]+)[)}]`)
	// $$NAME and $${NAME} (also $${NAME:-default}) in a recipe. Only
	// upper-case names: lower-case ones are the recipe's shell variables.
	envReadRe = regexp.MustCompile(`\$\$(?:\{([A-Z_][A-Z0-9_]*)[}:]|([A-Z_][A-Z0-9_]*)\b)`)
	makeRe    = regexp.MustCompile(`^(?:\$\(MAKE\)|\$\{MAKE\}|make|gmake)$`)
	configRe  = regexp.MustCompile(`\bCONFIG_([A-Za-z0-9_]+)\b`)
	kbuildVar = regexp.MustCompile(`^(?:[A-Za-z0-9_]+)-(?:y|m|objs|\$\(CONFIG_([A-Za-z0-9_]+)\))$`)
	// special are GNU make's special targets, which are not targets.
	special = map[string]bool{".PHONY": true, ".SUFFIXES": true, ".DEFAULT": true, ".PRECIOUS": true,
		".INTERMEDIATE": true, ".NOTINTERMEDIATE": true, ".SECONDARY": true, ".SECONDEXPANSION": true,
		".DELETE_ON_ERROR": true, ".IGNORE": true, ".LOW_RESOLUTION_TIME": true, ".SILENT": true,
		".EXPORT_ALL_VARIABLES": true, ".NOTPARALLEL": true, ".ONESHELL": true, ".POSIX": true, ".DEFAULT_GOAL": true}
)

type rule struct {
	idx     int // the first target's node
	targets []string
	prereqs []prereq
	recipes []line
}

type prereq struct {
	name string
	n    int
}

type parser struct {
	fsys     fs.FS
	rel, dir string
	vars     map[string]string // variables with literal values
	file     codegraph.File
	targets  map[string]int // target -> index in file.Nodes
	rules    []*rule
	phony    map[string]bool
	refs     []extract.Ref
	edges    map[[3]string]bool
	kbuild   bool
}

func parse(fsys fs.FS, rel, src string) (codegraph.File, []extract.Ref) {
	lines := logicalLines(src)
	p := &parser{fsys: fsys, rel: rel, dir: path.Dir(rel), vars: map[string]string{}, targets: map[string]int{},
		phony: map[string]bool{}, edges: map[[3]string]bool{}, kbuild: path.Base(rel) == "Kbuild"}
	p.file = codegraph.File{Path: rel, Language: "make", Nodes: []codegraph.Node{{Key: rel, Kind: "file",
		Name: path.Base(rel), StartLine: 1, EndLine: max(len(strings.Split(strings.TrimRight(src, "\n"), "\n")), 1)}}}
	var cur *rule
	var comments []string // the comment block directly above
	inDefine := 0
	for _, ln := range lines {
		if inDefine > 0 {
			switch strings.TrimSpace(ln.text) {
			case "endef":
				inDefine--
			}
			if strings.HasPrefix(strings.TrimSpace(ln.text), "define ") {
				inDefine++
			}
			continue
		}
		if ln.recipe && cur != nil {
			cur.recipes = append(cur.recipes, ln)
			p.file.Nodes[cur.idx].EndLine = ln.n
			continue
		}
		code, comment := stripComment(ln.text)
		trimmed := strings.TrimSpace(code)
		if trimmed == "" {
			if comment != "" && strings.TrimSpace(ln.text) == strings.TrimSpace(comment) {
				comments = append(comments, cleanComment(comment))
			} else {
				comments = nil
			}
			continue
		}
		above := comments
		comments = nil
		word, rest, _ := strings.Cut(trimmed, " ")
		switch word {
		case "define":
			inDefine = 1
			cur = nil
			continue
		case "include", "-include", "sinclude":
			for _, w := range strings.Fields(rest) {
				if t, ok := p.path(p.expand(w)); ok {
					p.ref(extract.Ref{Src: rel, Kind: "imports", Line: ln.n, Path: t})
				}
			}
			cur = nil
			continue
		case "ifeq", "ifneq", "ifdef", "ifndef", "else", "endif":
			p.configs(rel, trimmed, ln.n)
			continue
		case "export", "unexport":
			if !strings.ContainsAny(rest, "=:") {
				if word == "export" {
					for _, name := range strings.Fields(rest) {
						p.env(rel, name, "configures", ln.n)
					}
				}
				continue
			}
		case "vpath", "undefine", "load":
			continue
		}
		if m := assignRe.FindStringSubmatch(trimmed); m != nil {
			p.assign(m, ln)
			cur = nil
			continue
		}
		if r := p.rule(code, comment, above, ln); r != nil {
			cur = r
			if code, recipe, ok := strings.Cut(code, ";"); ok && strings.Contains(code, ":") {
				cur.recipes = append(cur.recipes, line{text: recipe, n: ln.n, recipe: true})
			}
			continue
		}
		cur = nil
	}
	p.finish()
	return p.file, p.refs
}

func cleanComment(c string) string {
	return strings.TrimSpace(strings.TrimLeft(c, "#"))
}

// expand substitutes variables with literal values; ok is false when a
// reference remains.
func (p *parser) expand(s string) string {
	for range 5 {
		if !strings.Contains(s, "$") {
			return s
		}
		s = varRefRe.ReplaceAllStringFunc(s, func(m string) string {
			name := varRefRe.FindStringSubmatch(m)[1]
			if v, ok := p.vars[name]; ok {
				return v
			}
			return m
		})
	}
	return s
}

// path joins a word naming a file to the Makefile's directory; ok is false
// for words with variables, patterns or globs, and paths leaving the
// repository.
func (p *parser) path(w string) (string, bool) {
	w = strings.Trim(w, `"'`)
	if w == "" || strings.ContainsAny(w, "$%*?[") || path.IsAbs(w) {
		return "", false
	}
	t := path.Join(p.dir, w)
	if t == ".." || strings.HasPrefix(t, "../") {
		return "", false
	}
	return t, true
}

func (p *parser) ref(r extract.Ref) {
	p.refs = append(p.refs, r)
}

func (p *parser) edge(src, dst, kind string, n int) {
	if src == dst || p.edges[[3]string{src, dst, kind}] {
		return
	}
	p.edges[[3]string{src, dst, kind}] = true
	p.file.Edges = append(p.file.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind,
		Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: n})
}

func (p *parser) env(src, name, kind string, n int) {
	if extract.EnvName(name) {
		p.edge(src, extract.EnvKey(name), kind, n)
	}
}

// configs references the Kconfig symbols a line names (CONFIG_FOO).
func (p *parser) configs(src, s string, n int) {
	for _, m := range configRe.FindAllStringSubmatch(s, -1) {
		p.ref(extract.Ref{Src: src, Kind: "references", Line: n, NodeKind: "config", Name: m[1]})
	}
}

// assign records a variable: its literal value, an exported variable, and
// Kbuild object lists.
func (p *parser) assign(m []string, ln line) {
	mods, name, op, value := m[1], m[2], m[3], strings.TrimSpace(m[4])
	value, _ = stripComment(value)
	value = strings.TrimSpace(value)
	if strings.Contains(mods, "export") {
		p.env(p.rel, name, "configures", ln.n)
	}
	switch op {
	case "=", ":=", "::=", ":::=", "?=":
		if _, set := p.vars[name]; op != "?=" || !set {
			if !strings.Contains(value, "$") {
				p.vars[name] = value
			} else if v := p.expand(value); !strings.Contains(v, "$") {
				p.vars[name] = v
			} else {
				delete(p.vars, name)
			}
		}
	case "+=":
		if v, ok := p.vars[name]; ok && !strings.Contains(value, "$") {
			p.vars[name] = strings.TrimSpace(v + " " + value)
		}
	}
	p.configs(p.rel, name+" "+value, ln.n)
	// Kbuild: obj-$(CONFIG_FOO) += foo.o bar/
	if km := kbuildVar.FindStringSubmatch(name); km != nil {
		for _, w := range strings.Fields(p.expand(value)) {
			switch {
			case strings.HasSuffix(w, "/"):
				for _, mk := range []string{"Makefile", "Kbuild"} {
					if t, ok := p.path(w + mk); ok {
						p.ref(extract.Ref{Src: p.rel, Kind: "references", Line: ln.n, Path: t})
					}
				}
			case strings.HasSuffix(w, ".o"):
				for _, ext := range []string{".c", ".S", ".rs"} {
					if t, ok := p.path(strings.TrimSuffix(w, ".o") + ext); ok {
						p.ref(extract.Ref{Src: p.rel, Kind: "references", Line: ln.n, Path: t})
					}
				}
			}
		}
	}
}

// rule records a rule line's targets and prerequisites; nil when the line
// is not a rule.
func (p *parser) rule(code, comment string, above []string, ln line) *rule {
	colon := -1
	for i := 0; i < len(code); i++ {
		if code[i] == ':' && (i+1 >= len(code) || code[i+1] != '=') {
			colon = i
			break
		}
	}
	if colon < 0 {
		return nil
	}
	left := code[:colon]
	right := strings.TrimPrefix(code[colon+1:], ":") // double-colon rules
	right, _, _ = strings.Cut(right, ";")
	r := &rule{}
	for _, t := range strings.Fields(p.expand(left)) {
		if strings.ContainsAny(t, "$%") {
			continue
		}
		r.targets = append(r.targets, t)
	}
	if len(r.targets) == 0 {
		return nil
	}
	if r.targets[0] == ".PHONY" {
		for _, w := range strings.Fields(p.expand(right)) {
			p.phony[w] = true
		}
		return nil
	}
	if special[r.targets[0]] {
		return nil
	}
	// Target-specific variables (t: X = y) and static pattern rules
	// (t: %.o: %.c) have no plain prerequisites.
	if !strings.ContainsAny(right, "=:") {
		for _, w := range strings.Fields(p.expand(strings.Replace(right, "|", " ", 1))) {
			if !strings.ContainsAny(w, "$%") {
				r.prereqs = append(r.prereqs, prereq{w, ln.n})
			}
		}
	} else if strings.Contains(right, "=") {
		return nil
	}
	summary := ""
	if _, doc, ok := strings.Cut(comment, "##"); ok {
		summary = strings.TrimSpace(doc)
	} else if len(above) > 0 {
		summary = strings.TrimSpace(strings.Join(above, "\n"))
	}
	sig := resolveFlatten(strings.TrimSpace(code))
	for _, t := range r.targets {
		i, ok := p.targets[t]
		if !ok {
			p.file.Nodes = append(p.file.Nodes, codegraph.Node{Key: p.rel + "::" + t, Kind: "target", Name: t,
				StartLine: ln.n, EndLine: ln.n, Signature: clip(sig, 400), Summary: clip(summary, 2000)})
			p.targets[t] = len(p.file.Nodes) - 1
		} else if p.file.Nodes[i].Summary == "" {
			p.file.Nodes[i].Summary = clip(summary, 2000)
		}
	}
	r.idx = p.targets[r.targets[0]]
	p.rules = append(p.rules, r)
	return r
}

// finish links prerequisites and recipes now that every target is known.
func (p *parser) finish() {
	for i := range p.file.Nodes {
		if n := &p.file.Nodes[i]; n.Kind == "target" && p.phony[n.Name] {
			n.Attrs = map[string]any{"phony": true}
		}
	}
	for _, r := range p.rules {
		for _, t := range r.targets {
			src := p.rel + "::" + t
			p.edge(p.rel, src, "contains", 0)
			for _, pr := range r.prereqs {
				if _, ok := p.targets[pr.name]; ok {
					p.edge(src, p.rel+"::"+pr.name, "calls", pr.n)
				} else if f, ok := p.path(pr.name); ok {
					p.ref(extract.Ref{Src: src, Kind: "references", Line: pr.n, Path: f})
				}
			}
			for _, rc := range r.recipes {
				p.recipe(src, rc)
			}
		}
	}
	slices.SortFunc(p.file.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(p.file.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		if x := strings.Compare(a.Dst, b.Dst); x != 0 {
			return x
		}
		return strings.Compare(a.Kind, b.Kind)
	})
}

// recipe links a recipe line: sub-makes, scripts, packages, Dockerfiles
// and environment reads.
func (p *parser) recipe(src string, ln line) {
	text := strings.TrimLeft(strings.TrimSpace(ln.text), "@-+")
	for _, m := range envReadRe.FindAllStringSubmatch(text, -1) {
		p.env(src, m[1]+m[2], "references", ln.n)
	}
	text = p.expand(text)
	for _, cmd := range strings.FieldsFunc(text, func(r rune) bool { return r == ';' || r == '&' || r == '|' }) {
		f := strings.Fields(cmd)
		if len(f) == 0 || !makeRe.MatchString(f[0]) {
			continue
		}
		dir, file := "", ""
		var goals []string
		for i := 1; i < len(f); i++ {
			switch a := f[i]; {
			case (a == "-C" || a == "--directory") && i+1 < len(f):
				dir = f[i+1]
				i++
			case strings.HasPrefix(a, "-C") && len(a) > 2:
				dir = a[2:]
			case (a == "-f" || a == "--file") && i+1 < len(f):
				file = f[i+1]
				i++
			case strings.HasPrefix(a, "-") || strings.Contains(a, "="):
			default:
				goals = append(goals, a)
			}
		}
		if dir == "" && file == "" {
			for _, g := range goals {
				if _, ok := p.targets[g]; ok {
					p.edge(src, p.rel+"::"+g, "calls", ln.n)
				}
			}
			continue
		}
		mk := p.subMakefile(dir, file)
		if mk == "" {
			continue
		}
		if len(goals) == 0 {
			p.ref(extract.Ref{Src: src, Kind: "calls", Line: ln.n, Path: mk})
		}
		for _, g := range goals {
			p.ref(extract.Ref{Src: src, Kind: "calls", Line: ln.n, Path: mk, Fragment: g})
		}
	}
	p.ref(extract.Ref{Src: src, Kind: "references", Line: ln.n, Command: text})
	for _, t := range extract.CommandTargets(text) {
		if f, ok := p.path(t.Path); ok {
			p.ref(extract.Ref{Src: src, Kind: "references", Line: ln.n, Path: f})
			if c, ok := p.path(t.Context); ok && t.Context != "" {
				p.ref(extract.Ref{Src: src, Path: f, Context: c})
			}
			for _, img := range t.Images {
				p.ref(extract.Ref{Src: src, Path: f, Image: img})
			}
		}
	}
}

// subMakefile is the Makefile `make -C dir -f file` reads.
func (p *parser) subMakefile(dir, file string) string {
	base := p.dir
	if dir != "" {
		d, ok := p.path(dir)
		if !ok {
			return ""
		}
		base = d
	}
	if file != "" {
		if strings.ContainsAny(file, "$%*") || path.IsAbs(file) {
			return ""
		}
		return path.Join(base, file)
	}
	// Names from the directory, not Stat: on a case-insensitive
	// filesystem Stat("makefile") finds Makefile under the wrong name.
	entries, err := fs.ReadDir(p.fsys, base)
	if err != nil {
		return ""
	}
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		for _, e := range entries {
			if e.Name() == name && e.Type().IsRegular() {
				return path.Join(base, name)
			}
		}
	}
	return ""
}

func resolveFlatten(s string) string { return strings.Join(strings.Fields(s), " ") }

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
