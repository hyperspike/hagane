// Package rego extracts Rego (Open Policy Agent) policies into the code
// graph with a hand-written scanner: a `package` node per file
// (`data.authz`), a `rule` per rule name and a `function` per function,
// keyed by file (`policy/authz.rego::allow`). Imports, references and
// calls within a package, and `data.` references across packages, are
// edges. Gatekeeper ConstraintTemplates embed Rego; the YAML extractor
// passes it to Embedded. See docs/decisions/extraction-coverage.md.
package rego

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

// Extractor is the Rego extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "rego" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

const maxFile = 4 << 20

// RuleKinds are the node kinds of rules and functions, for refs.
const RuleKinds = "rule|function"

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(n string) bool { return strings.HasSuffix(n, ".rego") },
		func(rel string) error {
			paths = append(paths, rel)
			return nil
		}); err != nil {
		return nil, nil, nil, err
	}
	var (
		mods     []*Module
		files    []codegraph.File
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
		lines := strings.Count(string(src), "\n")
		if len(src) > 0 && src[len(src)-1] != '\n' {
			lines++
		}
		file := codegraph.Node{Key: p, Kind: "file", Name: path.Base(p), StartLine: 1, EndLine: max(lines, 1)}
		if len(src) > maxFile {
			warnings = append(warnings, p+": skipped: too large")
			files = append(files, codegraph.File{Path: p, Language: "rego", Nodes: []codegraph.Node{file}})
			continue
		}
		m := Parse(p, p+"::", string(src), 0)
		m.test = strings.HasSuffix(p, "_test.rego")
		m.Nodes = append([]codegraph.Node{file}, m.Nodes...)
		mods = append(mods, m)
	}
	refs := Link(mods)
	for _, m := range mods {
		files = append(files, codegraph.File{Path: m.rel, Language: "rego", Nodes: m.Nodes, Edges: m.Edges})
	}
	return files, refs, warnings, nil
}

// Module is a parsed Rego module and what it emits.
type Module struct {
	rel, prefix, parent string
	Package             string // a.b, without data.
	pkgLine             int
	pkgDoc              string
	imports             map[string][]string // alias -> data path
	importLines         []importAt
	rules               map[string]*rule
	order               []string
	test                bool

	Nodes []codegraph.Node
	Edges []codegraph.Edge
	edges map[[3]string]bool
}

type importAt struct {
	path []string
	line int
}

type rule struct {
	name, sig, doc string
	fn             bool
	line, end      int
	toks           [][]token // each definition's tokens
}

// Parse reads a module. Keys are prefix + name; lineBase is added to
// lines (embedded Rego).
func Parse(rel, prefix, src string, lineBase int) *Module {
	m := &Module{rel: rel, prefix: prefix, parent: rel, imports: map[string][]string{}, rules: map[string]*rule{},
		edges: map[[3]string]bool{}}
	toks, coms := scan(src, lineBase)
	var last *rule
	for _, st := range statements(toks) {
		head := st[0]
		switch {
		case head.kind == tIdent && head.s == "package":
			p, _ := refPath(st[1:])
			m.Package = strings.Join(p, ".")
			m.pkgLine = head.line
			m.pkgDoc = docAbove(coms, head.line)
			continue
		case head.kind == tIdent && head.s == "import":
			p, n := refPath(st[1:])
			if len(p) < 2 || p[0] != "data" {
				continue
			}
			alias := p[len(p)-1]
			if n+2 < len(st) && st[1+n].s == "as" && st[2+n].kind == tIdent {
				alias = st[2+n].s
			}
			m.imports[alias] = p
			m.importLines = append(m.importLines, importAt{p, head.line})
			continue
		case head.kind == tIdent && head.s == "else":
			if last != nil {
				last.toks = append(last.toks, st)
				last.end = max(last.end, st[len(st)-1].line)
			}
			continue
		case head.kind != tIdent:
			continue
		}
		hs := st
		if head.s == "default" && len(st) > 1 {
			hs = st[1:]
		}
		parts, n := refPath(hs)
		if len(parts) == 0 {
			continue
		}
		name := strings.Join(parts, ".")
		r := m.rules[name]
		if r == nil {
			r = &rule{name: name, line: head.line, doc: docAbove(coms, head.line)}
			m.rules[name] = r
			m.order = append(m.order, name)
			r.sig = signature(hs)
		}
		if n < len(hs) && hs[n].s == "(" {
			r.fn = true
		}
		r.toks = append(r.toks, st)
		r.end = max(r.end, st[len(st)-1].line)
		last = r
	}
	return m
}

// continues are tokens after which a new line continues the statement.
var continues = map[string]bool{":=": true, "=": true, ",": true, "+": true, "-": true, "*": true, "/": true, "|": true,
	"&": true, "==": true, "!=": true, "<": true, ">": true, "<=": true, ">=": true, "if": true, "contains": true,
	"in": true, "else": true, "as": true, "not": true, "some": true, "every": true, "with": true, ".": true}

// statements splits tokens into top-level statements.
func statements(toks []token) [][]token {
	var (
		out   [][]token
		cur   []token
		depth int
	)
	for i, t := range toks {
		if t.kind == tEOF {
			break
		}
		if depth == 0 && t.nl && len(cur) > 0 && t.s != "else" && t.s != "{" && (t.kind != tPunct || t.s != ".") &&
			!continues[toks[i-1].s] {
			out = append(out, cur)
			cur = nil
		}
		if t.kind == tPunct {
			switch t.s {
			case "{", "[", "(":
				depth++
			case "}", "]", ")":
				depth = max(depth-1, 0)
			}
		}
		cur = append(cur, t)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// refPath reads a.b.c (and a["b"]) from toks; n is the tokens used.
func refPath(toks []token) (parts []string, n int) {
	if len(toks) == 0 || toks[0].kind != tIdent {
		return nil, 0
	}
	parts = []string{toks[0].s}
	n = 1
	for n+1 < len(toks) {
		switch {
		case toks[n].s == "." && toks[n+1].kind == tIdent && !toks[n+1].nl:
			parts = append(parts, toks[n+1].s)
			n += 2
		case toks[n].s == "[" && toks[n+1].kind == tString && n+2 < len(toks) && toks[n+2].s == "]" &&
			identRe.MatchString(toks[n+1].s):
			// a["b"] is a.b; a["some key"] is data, not a name.
			parts = append(parts, toks[n+1].s)
			n += 3
		default:
			return parts, n
		}
	}
	return parts, n
}

// signature is a rule's head without its value: `deny contains msg`,
// `f(x, y)`, `default allow`.
func signature(toks []token) string {
	var b strings.Builder
	for i, t := range toks {
		if t.kind == tIdent && (t.s == "if" || t.s == "else") || t.kind == tPunct && (t.s == "{" || t.s == ":=" || t.s == "=") {
			break
		}
		if i > 0 && (t.kind != tPunct || !strings.Contains(".,[]()", t.s)) && toks[i-1].s != "(" && toks[i-1].s != "[" &&
			toks[i-1].s != "." {
			b.WriteByte(' ')
		}
		switch t.kind {
		case tString:
			b.WriteString(`"` + t.s + `"`)
		default:
			b.WriteString(t.s)
		}
		if t.s == "," {
			b.WriteByte(' ')
		}
		if b.Len() > 400 {
			break
		}
	}
	return strings.TrimSpace(strings.ReplaceAll(b.String(), ",  ", ", "))
}

// docAbove is a METADATA annotation's title or description, else the
// comment block ending on the line above.
func docAbove(coms []comment, line int) string {
	i := slices.IndexFunc(coms, func(c comment) bool { return c.line >= line })
	if i < 0 {
		i = len(coms)
	}
	j := i
	for j > 0 && coms[j-1].own && coms[j-1].line == line-(i-j)-1 {
		j--
	}
	block := coms[j:i]
	if len(block) == 0 {
		return ""
	}
	if strings.TrimSpace(block[0].text) == "METADATA" {
		return metadata(block[1:])
	}
	var parts []string
	for _, c := range block {
		parts = append(parts, strings.TrimSpace(c.text))
	}
	return clip(strings.TrimSpace(strings.Join(parts, "\n")), 2000)
}

// metadata reads title and description from a METADATA block's YAML:
// keys start their line; indented lines continue the key above.
func metadata(block []comment) string {
	vals := map[string][]string{}
	key := ""
	for _, c := range block {
		t := c.text
		if k, v, ok := strings.Cut(t, ":"); ok && metaKey.MatchString(k) {
			key = k
			if v = strings.TrimSpace(v); v != "" && !strings.ContainsAny(v[:1], "|>") {
				vals[key] = append(vals[key], strings.Trim(v, `"'`))
			}
			continue
		}
		if key != "" && strings.HasPrefix(t, " ") {
			vals[key] = append(vals[key], strings.TrimSpace(t))
		}
	}
	if t := strings.Join(vals["title"], " "); t != "" {
		return clip(t, 2000)
	}
	return clip(strings.TrimSpace(strings.Join(vals["description"], " ")), 2000)
}

var (
	metaKey = regexp.MustCompile(`^[a-z_]+$`)
	identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

func (m *Module) key(name string) string { return m.prefix + name }

func (m *Module) edge(src, dst, kind string, line int) {
	if src == dst || m.edges[[3]string{src, dst, kind}] {
		return
	}
	m.edges[[3]string{src, dst, kind}] = true
	m.Edges = append(m.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: codegraph.ProvenanceExtracted,
		Confidence: 100, Line: line})
}

// emit adds the module's package, rule and function nodes.
func (m *Module) emit() {
	if m.Package != "" {
		k := m.key("data." + m.Package)
		m.Nodes = append(m.Nodes, codegraph.Node{Key: k, Kind: "package", Name: "data." + m.Package,
			QualifiedName: "data." + m.Package, Summary: m.pkgDoc, StartLine: m.pkgLine, EndLine: m.pkgLine})
		m.edge(m.parent, k, "contains", m.pkgLine)
	}
	for _, name := range m.order {
		r := m.rules[name]
		kind := "rule"
		if r.fn {
			kind = "function"
		}
		n := codegraph.Node{Key: m.key(name), Kind: kind, Name: clip(name, 200), Signature: clip(r.sig, 400), Summary: r.doc,
			StartLine: r.line, EndLine: max(r.end, r.line)}
		if m.Package != "" {
			n.QualifiedName = clip("data."+m.Package+"."+name, 1000)
		}
		if m.test || strings.HasPrefix(name, "test_") {
			n.Attrs = map[string]any{"test": true}
		}
		m.Nodes = append(m.Nodes, n)
		m.edge(m.parent, n.Key, "contains", r.line)
	}
}

// Embedded extracts Rego embedded in another file (a Gatekeeper
// ConstraintTemplate's spec.targets[].rego): keys are prefix + name,
// contained by parent, and lineBase is the line before the Rego's first.
func Embedded(rel, parent, prefix, src string, lineBase int) ([]codegraph.Node, []codegraph.Edge, []extract.Ref) {
	m := Parse(rel, prefix, src, lineBase)
	m.parent = parent
	refs := Link([]*Module{m})
	return m.Nodes, m.Edges, refs
}

// Link emits mods' nodes and the edges among them; references across
// packages, which may name rules outside mods, are refs.
func Link(mods []*Module) []extract.Ref {
	byPkg := map[string][]*Module{}
	for _, m := range mods {
		m.emit()
		byPkg[m.Package] = append(byPkg[m.Package], m)
	}
	var refs []extract.Ref
	for _, m := range mods {
		for _, im := range m.importLines {
			refs = append(refs, extract.Ref{Src: m.rel, Kind: "imports", Line: im.line, Qualified: strings.Join(im.path, "."),
				NodeKind: "package", Nearest: true})
		}
		// The package's rules, in every file of the package; a package
		// copied into several directories (one per policy bundle) resolves
		// in this file, else this directory.
		var same, dir, other []*Module
		for _, o := range byPkg[m.Package] {
			switch {
			case o == m:
				same = append(same, o)
			case path.Dir(o.rel) == path.Dir(m.rel):
				dir = append(dir, o)
			default:
				other = append(other, o)
			}
		}
		local := map[string][]string{}
		for _, group := range [][]*Module{same, dir, other} {
			found := map[string][]string{}
			for _, o := range group {
				for _, name := range o.order {
					if _, ok := local[name]; !ok {
						found[name] = append(found[name], o.key(name))
					}
				}
			}
			for name, ks := range found {
				if len(ks) <= 3 || group[0] == m || path.Dir(group[0].rel) == path.Dir(m.rel) {
					local[name] = ks
				} else {
					local[name] = nil // too many copies elsewhere
				}
			}
		}
		for _, name := range m.order {
			r := m.rules[name]
			for _, st := range r.toks {
				refs = m.body(r, st, local, refs)
			}
		}
	}
	return refs
}

// body records the references of one rule definition.
func (m *Module) body(r *rule, st []token, local map[string][]string, refs []extract.Ref) []extract.Ref {
	src := m.key(r.name)
	bound := declared(st)
	for i := 0; i < len(st); i++ {
		t := st[i]
		if t.kind != tIdent || i > 0 && st[i-1].s == "." {
			continue
		}
		parts, n := refPath(st[i:])
		next := ""
		if i+n < len(st) {
			next = st[i+n].s
		}
		var path []string
		switch {
		case parts[0] == "data" && len(parts) > 1:
			path = parts
		case m.imports[parts[0]] != nil && !bound[parts[0]]:
			path = append(slices.Clone(m.imports[parts[0]]), parts[1:]...)
		}
		if path != nil {
			if len(path) > 1 && strings.Join(path[1:], ".") != "" && m.Package != "" &&
				strings.HasPrefix(strings.Join(path[1:], ".")+".", m.Package+".") {
				// data.<own package>.rule
				rest := path[1+len(strings.Split(m.Package, ".")):]
				if ks := longest(rest, local); ks != nil {
					m.link(src, ks, next, t.line)
					i += n - 1
					continue
				}
			}
			kind := "references"
			if next == "(" {
				kind = "calls"
			}
			// The rule is some suffix of the path: try every split.
			for j := len(path); j >= 3; j-- {
				refs = append(refs, extract.Ref{Src: src, Kind: kind, Line: t.line, Qualified: strings.Join(path[:j], "."),
					NodeKind: RuleKinds, Nearest: true})
			}
			i += n - 1
			continue
		}
		if bound[parts[0]] || i == 0 || i == 1 && st[0].s == "default" {
			i += n - 1
			continue
		}
		if ks := longest(parts, local); ks != nil {
			m.link(src, ks, next, t.line)
		}
		i += n - 1
	}
	return refs
}

func (m *Module) link(src string, keys []string, next string, line int) {
	kind := "references"
	if next == "(" {
		kind = "calls"
	}
	for _, k := range keys {
		m.edge(src, k, kind, line)
	}
}

// longest is the keys of the longest dotted prefix of parts that names a
// rule.
func longest(parts []string, local map[string][]string) []string {
	for j := len(parts); j >= 1; j-- {
		if ks, ok := local[strings.Join(parts[:j], ".")]; ok {
			return ks
		}
	}
	return nil
}

// declared are the local variables a definition declares: x := ...,
// some x, every k, v in, and function parameters.
func declared(st []token) map[string]bool {
	out := map[string]bool{}
	for i, t := range st {
		switch {
		case t.s == ":=" && i > 0:
			// x := and [a, b] :=
			for j := i - 1; j >= 0; j-- {
				p := st[j]
				if p.kind == tIdent {
					out[p.s] = true
				}
				if p.kind == tIdent && (j == 0 || st[j-1].s != "," && st[j-1].s != "[") {
					break
				}
				if p.kind == tPunct && p.s != "," && p.s != "[" && p.s != "]" {
					break
				}
			}
		case t.kind == tIdent && (t.s == "some" || t.s == "every"):
			for j := i + 1; j < len(st) && (st[j].kind == tIdent || st[j].s == ","); j++ {
				if st[j].s == "in" || st[j].nl {
					break
				}
				if st[j].kind == tIdent {
					out[st[j].s] = true
				}
			}
		}
	}
	// Function parameters: name(a, b) at the head.
	if _, n := refPath(st); n < len(st) && st[n].s == "(" {
		for j := n + 1; j < len(st) && st[j].s != ")"; j++ {
			if st[j].kind == tIdent {
				out[st[j].s] = true
			}
		}
	}
	return out
}
