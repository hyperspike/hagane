// Package kconfig extracts Kconfig (Linux, Zephyr, U-Boot, Buildroot) into
// the code graph: a `config` node per config or menuconfig entry, keyed by
// file and symbol (`drivers/net/Kconfig::NET_FOO`), `section` nodes for
// menus and choices, and edges to the symbols entries depend on
// (references) and select or imply (configures). Defconfigs and Zephyr
// prj.conf files configure the symbols they set. Symbols are linked by
// name to every definition (extract.Ref.NodeKind), from here, from Kbuild
// Makefiles and from C. See docs/decisions/extraction-coverage.md.
package kconfig

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the Kconfig extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "kconfig" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// Kind is the node kind of a Kconfig symbol, for extract.Ref.NodeKind.
const Kind = "config"

// isKconfig reports Kconfig files: Kconfig and Kconfig.* (Kconfig.debug,
// Zephyr's Kconfig.defconfig).
func isKconfig(name string) bool {
	return name == "Kconfig" || strings.HasPrefix(name, "Kconfig.")
}

// isDefconfig reports files of CONFIG_FOO=value lines.
func isDefconfig(name string) bool {
	return name == "defconfig" || strings.HasSuffix(name, "_defconfig") || name == "prj.conf"
}

const maxFile = 4 << 20

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool { return isKconfig(name) || isDefconfig(name) },
		func(rel string) error {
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
		var f codegraph.File
		var r []extract.Ref
		if isDefconfig(path.Base(p)) {
			f, r = defconfig(p, string(src))
		} else {
			f, r = parse(p, string(src))
		}
		files = append(files, f)
		refs = append(refs, r...)
	}
	return files, refs, warnings, nil
}

func fileNode(rel string, lines int) codegraph.Node {
	return codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: max(lines, 1)}
}

var setRe = regexp.MustCompile(`^\s*(?:#\s*)?CONFIG_([A-Za-z0-9_]+)(?:=|\s+is not set)`)

// defconfig links each CONFIG_FOO=value (and `# CONFIG_FOO is not set`)
// to the symbol it sets.
func defconfig(rel, src string) (codegraph.File, []extract.Ref) {
	lines := strings.Split(src, "\n")
	f := codegraph.File{Path: rel, Language: "kconfig", Nodes: []codegraph.Node{fileNode(rel, len(lines))}}
	var refs []extract.Ref
	for i, ln := range lines {
		if m := setRe.FindStringSubmatch(ln); m != nil {
			refs = append(refs, extract.Ref{Src: rel, Kind: "configures", Line: i + 1, NodeKind: Kind, Name: m[1]})
		}
	}
	return f, refs
}

// entry is a config, menuconfig, choice or menu being read.
type entry struct {
	node    int // index in file.Nodes
	symbol  string
	kw      string
	typ     string
	prompt  string
	help    []string
	section bool
}

type parser struct {
	rel   string
	file  codegraph.File
	refs  []extract.Ref
	keys  map[string]int
	ifs   [][]string // symbols of enclosing if blocks
	secs  []int      // enclosing menu and choice nodes
	cur   *entry
	edges map[[3]string]bool
}

var (
	tokenRe  = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\$\([^)]*\)|[A-Za-z0-9_]+`)
	numberRe = regexp.MustCompile(`^(?:-?[0-9]+|0[xX][0-9a-fA-F]+)$`)
	slugRe   = regexp.MustCompile(`[^a-z0-9]+`)
)

// symbols are the symbol names an expression mentions.
func symbols(expr string) []string {
	var out []string
	for _, t := range tokenRe.FindAllString(expr, -1) {
		switch {
		case t[0] == '"' || t[0] == '\'' || t[0] == '$', numberRe.MatchString(t):
		case t == "y" || t == "n" || t == "m" || t == "if" || t == "on":
		default:
			out = append(out, t)
		}
	}
	return out
}

// unquote is a quoted Kconfig string's text.
func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') {
		if u, err := strconv.Unquote(`"` + strings.ReplaceAll(s[1:len(s)-1], `"`, `\"`) + `"`); err == nil {
			return u
		}
		return s[1 : len(s)-1]
	}
	return s
}

// indent is a line's indentation width, tabs counting 8.
func indent(s string) int {
	w := 0
	for _, c := range s {
		switch c {
		case ' ':
			w++
		case '\t':
			w = (w/8 + 1) * 8
		default:
			return w
		}
	}
	return w
}

func parse(rel, src string) (codegraph.File, []extract.Ref) {
	raw := strings.Split(src, "\n")
	p := &parser{rel: rel, keys: map[string]int{}, edges: map[[3]string]bool{}}
	p.file = codegraph.File{Path: rel, Language: "kconfig", Nodes: []codegraph.Node{fileNode(rel, len(raw))}}
	for i := 0; i < len(raw); i++ {
		n := i + 1
		text := strings.TrimRight(raw[i], "\r")
		for strings.HasSuffix(text, "\\") && i+1 < len(raw) {
			i++
			text = text[:len(text)-1] + " " + strings.TrimSpace(raw[i])
		}
		line := strings.TrimSpace(text)
		if line == "" || line[0] == '#' {
			continue
		}
		word, rest := line, ""
		if j := strings.IndexAny(line, " \t"); j >= 0 {
			word, rest = line[:j], strings.TrimSpace(line[j+1:])
		}
		switch word {
		case "config", "menuconfig":
			p.close()
			p.open(word, rest, "", n, false)
		case "choice":
			p.close()
			p.open("choice", rest, "", n, true)
			p.secs = append(p.secs, p.cur.node)
		case "endchoice":
			p.close()
			p.end(n)
		case "menu":
			p.close()
			p.open("menu", "", unquote(rest), n, true)
			p.secs = append(p.secs, p.cur.node)
		case "endmenu":
			p.close()
			p.end(n)
		case "if":
			p.close()
			p.ifs = append(p.ifs, symbols(rest))
		case "endif":
			p.close()
			if len(p.ifs) > 0 {
				p.ifs = p.ifs[:len(p.ifs)-1]
			}
		case "source", "rsource", "osource", "orsource":
			p.close()
			target := unquote(rest)
			if strings.ContainsAny(target, "$*?[") || target == "" || path.IsAbs(target) {
				continue
			}
			if strings.HasPrefix(word, "r") || strings.HasPrefix(word, "or") {
				target = path.Join(path.Dir(rel), target)
			} else {
				target = path.Clean(target)
			}
			if target != ".." && !strings.HasPrefix(target, "../") {
				p.refs = append(p.refs, extract.Ref{Src: rel, Kind: "imports", Line: n, Path: target})
			}
		case "comment", "mainmenu":
			p.close()
		case "help", "---help---":
			if p.cur == nil {
				continue
			}
			// The help text is the following lines indented more than the
			// first of them, and blank lines.
			base := -1
			for i+1 < len(raw) {
				next := strings.TrimRight(raw[i+1], "\r")
				if strings.TrimSpace(next) == "" {
					i++
					p.cur.help = append(p.cur.help, "")
					continue
				}
				w := indent(next)
				if base < 0 {
					if w <= indent(text) {
						break
					}
					base = w
				}
				if w < base {
					break
				}
				i++
				p.cur.help = append(p.cur.help, strings.TrimSpace(next))
			}
			p.extend(i + 1)
		default:
			if p.cur != nil {
				p.attribute(word, rest, n)
				p.extend(n)
			}
		}
	}
	p.close()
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
	return p.file, p.refs
}

// open starts an entry: a config symbol or a section.
func (p *parser) open(kw, symbol, prompt string, n int, section bool) {
	symbol = strings.TrimSpace(symbol)
	e := &entry{symbol: symbol, kw: kw, prompt: prompt, section: section}
	var key, name, kind string
	switch {
	case !section:
		if symbol == "" {
			return
		}
		key, name, kind = p.rel+"::"+symbol, symbol, Kind
	case symbol != "":
		key, name, kind = p.rel+"::"+symbol, symbol, "section"
	default:
		slug := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(prompt), "-"), "-")
		if slug == "" {
			slug = strconv.Itoa(n)
		}
		key, name, kind = p.rel+"::"+kw+"-"+slug, prompt, "section"
		if name == "" {
			name = kw
		}
	}
	if i, dup := p.keys[key]; dup && kind == Kind {
		// The same symbol again in this file (under another if): one node.
		e.node = i
		p.cur = e
		return
	}
	for j := 2; kind == "section" && p.taken(key); j++ {
		key = p.rel + "::" + kw + "-" + strconv.Itoa(n) + "-" + strconv.Itoa(j)
	}
	q := ""
	if kind == Kind {
		q = "CONFIG_" + symbol
	}
	p.file.Nodes = append(p.file.Nodes, codegraph.Node{Key: key, Kind: kind, Name: name, QualifiedName: q,
		StartLine: n, EndLine: n, Signature: kw + " " + symbol})
	e.node = len(p.file.Nodes) - 1
	p.keys[key] = e.node
	p.cur = e
	p.edge(p.rel, key, "contains", n)
	if len(p.secs) > 0 {
		p.edge(p.file.Nodes[p.secs[len(p.secs)-1]].Key, key, "contains", n)
	}
	for _, syms := range p.ifs {
		for _, s := range syms {
			p.symbolRef(key, s, "references", n)
		}
	}
}

func (p *parser) taken(key string) bool {
	_, ok := p.keys[key]
	return ok
}

// close finishes the current entry's signature and summary.
func (p *parser) close() {
	e := p.cur
	if e == nil {
		return
	}
	p.cur = nil
	nd := &p.file.Nodes[e.node]
	if e.typ != "" && nd.Kind == Kind {
		nd.Signature = e.kw + " " + e.symbol + " (" + e.typ + ")"
	}
	if e.section && e.symbol == "" {
		nd.Signature = e.kw + ` "` + e.prompt + `"`
	}
	if nd.Summary == "" {
		switch {
		case e.prompt != "":
			nd.Summary = e.prompt
		case len(e.help) > 0:
			nd.Summary = firstSentence(strings.TrimSpace(strings.Join(e.help, " ")))
		}
	}
}

// end closes a menu or choice block.
func (p *parser) end(n int) {
	if len(p.secs) == 0 {
		return
	}
	nd := &p.file.Nodes[p.secs[len(p.secs)-1]]
	nd.EndLine = max(nd.EndLine, n)
	p.secs = p.secs[:len(p.secs)-1]
}

func (p *parser) extend(n int) {
	if p.cur == nil {
		return
	}
	if nd := &p.file.Nodes[p.cur.node]; n > nd.EndLine {
		nd.EndLine = n
	}
}

// attribute handles one property line of the current entry.
func (p *parser) attribute(word, rest string, n int) {
	e := p.cur
	key := p.file.Nodes[e.node].Key
	cond := ""
	if i := strings.Index(" "+rest+" ", " if "); i >= 0 {
		cond = rest[min(i+3, len(rest)):]
	}
	switch word {
	case "bool", "tristate", "string", "int", "hex", "boolean":
		e.typ = word
		if word == "boolean" {
			e.typ = "bool"
		}
		if e.prompt == "" {
			e.prompt = promptOf(rest)
		}
	case "def_bool", "def_tristate":
		e.typ = strings.TrimPrefix(word, "def_")
		p.refsIn(key, rest, n)
	case "prompt":
		if e.prompt == "" {
			e.prompt = promptOf(rest)
		}
	case "default", "range", "visible":
		p.refsIn(key, strings.TrimPrefix(rest, "if "), n)
	case "depends":
		p.refsIn(key, strings.TrimPrefix(rest, "on "), n)
	case "select", "imply":
		target, _, _ := strings.Cut(rest, " ")
		p.symbolRef(key, strings.TrimSpace(target), "configures", n)
		p.refsIn(key, cond, n)
		return
	}
	if word == "bool" || word == "tristate" || word == "string" || word == "int" || word == "hex" || word == "prompt" {
		p.refsIn(key, cond, n)
	}
}

// promptOf is the quoted prompt at the start of an attribute's operand.
func promptOf(rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" || (rest[0] != '"' && rest[0] != '\'') {
		return ""
	}
	if m := tokenRe.FindString(rest); m != "" {
		return unquote(m)
	}
	return ""
}

func (p *parser) refsIn(key, expr string, n int) {
	for _, s := range symbols(expr) {
		p.symbolRef(key, s, "references", n)
	}
}

func (p *parser) symbolRef(src, symbol, kind string, n int) {
	if symbol == "" || src == p.rel+"::"+symbol {
		return
	}
	p.refs = append(p.refs, extract.Ref{Src: src, Kind: kind, Line: n, NodeKind: Kind, Name: symbol})
}

func (p *parser) edge(src, dst, kind string, n int) {
	if src == dst || p.edges[[3]string{src, dst, kind}] {
		return
	}
	p.edges[[3]string{src, dst, kind}] = true
	p.file.Edges = append(p.file.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind,
		Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: n})
}

// firstSentence is text up to its first sentence end, clipped.
func firstSentence(s string) string {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '.' && (s[i+1] == ' ' || s[i+1] == '\n') {
			s = s[:i+1]
			break
		}
	}
	if len(s) > 400 {
		s = s[:400]
		for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
			s = s[:len(s)-1]
		}
	}
	return s
}
