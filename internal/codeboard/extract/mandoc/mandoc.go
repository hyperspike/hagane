// Package mandoc extracts manual pages written in mdoc(7), the semantic
// macro language of the BSD manuals, into the code graph: a file node per
// page, a section node per .Sh and .Ss heading, and references from the
// page's semantic macros to what they name.
//
//   - .Xr name section links to the page for name(section) in the
//     repository, an mdoc page or a man(7) one.
//   - .Fn and .Fo link to the C functions they document, .In and the
//     #include of .Fd to the headers.
//   - .Ev links to the environment variable, .Sx to the section of this
//     page it names.
//   - .Nm in a SYNOPSIS (with the .Cm subcommands after it), and the lines
//     of .Dl and literal .Bd displays, link to the program commands they
//     run.
//   - .so, a page that only sources another, imports that page.
//
// Pages in man(7), the older presentational language (.TH, .SH), are
// indexed by name and section, so .Xr reaches them, but not extracted.
//
// Sections are keyed by their lower-cased, hyphenated title
// (`man/ls.1::see-also`), as Markdown sections are. Only headings and
// first paragraphs leave the client.
package mandoc

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

const (
	// MaxSource is the largest page parsed; larger ones are skipped with a
	// warning.
	MaxSource = 1 << 20
	// maxSummary bounds a section's or page's summary, in bytes.
	maxSummary = 1000
	maxName    = 1024
	maxQual    = 2048
	qualSep    = " › "
	// Language is the files' language.
	Language = "mdoc"
)

// Extractor is the mdoc extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "mdoc" }

// Extract implements extract.Extractor. Run alone, references resolve only
// among manual pages; extract.Extract resolves them against every
// extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, refs, warnings, err := x.ExtractRefs(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	return extract.Link(opts, files, refs), warnings, nil
}

// manExt matches a manual page's file name: a section digit and an
// optional suffix (ls.1, SSL_new.3ssl, perlfunc.3pm), before an optional
// .in of a configure template.
var manExt = regexp.MustCompile(`(?i)\.(?:[1-9][a-z0-9]{0,8}|n|l|mdoc|man)(?:\.in)?$`)

// IsManPage reports whether name has a manual page's extension.
func IsManPage(name string) bool { return manExt.MatchString(path.Base(name)) }

// page is a candidate file read in the first pass.
type page struct {
	rel  string
	src  string
	mdoc bool
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, IsManPage, func(rel string) error { paths = append(paths, rel); return nil }); err != nil {
		return nil, nil, nil, err
	}
	var (
		pages    []page
		warnings []string
		idx      = index{}
	)
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		src, err := fs.ReadFile(fsys, rel)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		if len(src) > MaxSource {
			warnings = append(warnings, fmt.Sprintf("%s: skipped, larger than %d bytes", rel, MaxSource))
			continue
		}
		if !utf8.Valid(src) {
			continue // not a page, or not one we read
		}
		p := page{rel: rel, src: strings.ReplaceAll(string(src), "\r\n", "\n")}
		switch dialect(p.src) {
		case "mdoc":
			p.mdoc = true
			idx.addMdoc(rel, p.src)
		case "man":
			idx.addMan(rel, p.src)
		case "so":
		default:
			continue
		}
		pages = append(pages, p)
	}
	var (
		files []codegraph.File
		refs  []extract.Ref
	)
	for _, p := range pages {
		if !p.mdoc {
			if target, ok := soTarget(p.rel, p.src, idx); ok {
				// A .so stub page: its own file node, importing the page.
				files = append(files, codegraph.File{Path: p.rel, Language: Language, Nodes: []codegraph.Node{
					{Key: p.rel, Kind: "file", Name: path.Base(p.rel), StartLine: 1, EndLine: strings.Count(p.src, "\n") + 1}}})
				refs = append(refs, extract.Ref{Src: p.rel, Kind: "imports", Line: 1, Path: target})
			}
			continue
		}
		f, r := extractPage(p.rel, p.src, idx)
		files = append(files, f)
		refs = append(refs, r...)
	}
	return files, refs, warnings, nil
}

// dialect is "mdoc" or "man" by a page's first macro, "so" for a page that
// only sources another, or "" for a file that is not a page.
func dialect(src string) string {
	for ln := range strings.Lines(src) {
		ln = strings.TrimSpace(ln)
		if ln == "" || isComment(ln) {
			continue
		}
		if !strings.HasPrefix(ln, ".") && !strings.HasPrefix(ln, "'") {
			return ""
		}
		name, _, _ := strings.Cut(strings.TrimSpace(ln[1:]), " ")
		switch name {
		case "Dd", "Dt", "Os":
			return "mdoc"
		case "TH":
			return "man"
		case "so":
			return "so"
		case "ds", "de", "nr", "if", "ie", "el", "tr", "nh", "ad", "na", "ft", "ig", "..", "TA", "ll":
			continue // roff preamble
		}
		return ""
	}
	return ""
}

func isComment(ln string) bool {
	return strings.HasPrefix(ln, `.\"`) || strings.HasPrefix(ln, `'\"`) || strings.HasPrefix(ln, `\"`) ||
		strings.HasPrefix(ln, `.\#`) || strings.HasPrefix(ln, `\#`) || ln == "."
}

// index finds pages by name and section.
type index map[string][]string // "name(section)" -> paths

func (x index) add(name, sec, rel string) {
	if name == "" || sec == "" {
		return
	}
	k := strings.ToLower(name) + "(" + strings.ToLower(sec) + ")"
	if !slices.Contains(x[k], rel) {
		x[k] = append(x[k], rel)
	}
}

// addMdoc indexes an mdoc page by its .Dt title and the .Nm names of its
// NAME section.
func (x index) addMdoc(rel, src string) {
	var sec string
	inName := false
	for ln := range strings.Lines(src) {
		m, args, ok := macroLine(ln)
		if !ok {
			continue
		}
		switch m {
		case "Dt":
			if len(args) >= 2 {
				sec = args[1]
				x.add(args[0], sec, rel)
			}
		case "Sh":
			if inName {
				return
			}
			inName = strings.EqualFold(strings.Join(args, " "), "NAME")
		case "Nm":
			if inName {
				for _, a := range args {
					if a != "," {
						x.add(strings.TrimSuffix(a, ","), sec, rel)
					}
				}
			}
		}
	}
}

// addMan indexes a man(7) page by its .TH title.
func (x index) addMan(rel, src string) {
	for ln := range strings.Lines(src) {
		if m, args, ok := macroLine(ln); ok && m == "TH" {
			if len(args) >= 2 {
				x.add(args[0], args[1], rel)
			}
			return
		}
	}
}

// lookup is the page for name(sec): of the exact section, else of the
// same section number (3 for 3p), else, when sec is empty, of any.
func (x index) lookup(name, sec string) []string {
	name, sec = strings.ToLower(name), strings.ToLower(sec)
	if sec != "" {
		if ps := x[name+"("+sec+")"]; len(ps) > 0 {
			return ps
		}
	}
	var out []string
	for k, ps := range x {
		n, s, _ := strings.Cut(strings.TrimSuffix(k, ")"), "(")
		if n == name && (sec == "" || s[:1] == sec[:1]) {
			out = append(out, ps...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// soTarget is the page a .so stub sources, relative to the manual's root
// (man3/foo.3), the page's directory or the repository.
func soTarget(rel, src string, x index) (string, bool) {
	for ln := range strings.Lines(src) {
		m, args, ok := macroLine(ln)
		if !ok || m != "so" || len(args) == 0 {
			continue
		}
		dir := path.Dir(rel)
		for _, base := range []string{path.Dir(dir), dir, "."} {
			p := path.Clean(path.Join(base, args[0]))
			if p != rel && !strings.HasPrefix(p, "../") && x.has(p) {
				return p, true
			}
		}
		// The sourced page by name: man3/foo.3 is foo(3).
		b := path.Base(args[0])
		if i := strings.LastIndexByte(b, '.'); i > 0 {
			if ps := x.lookup(b[:i], b[i+1:]); len(ps) == 1 && ps[0] != rel {
				return ps[0], true
			}
		}
		return "", false
	}
	return "", false
}

func (x index) has(p string) bool {
	for _, ps := range x {
		if slices.Contains(ps, p) {
			return true
		}
	}
	return false
}

// macroLine splits a control line into its macro and arguments, escapes
// and comments removed. Arguments that are quoted keep their spaces.
func macroLine(ln string) (string, []string, bool) {
	ln = strings.TrimRight(ln, "\n")
	if len(ln) == 0 || ln[0] != '.' && ln[0] != '\'' {
		return "", nil, false
	}
	ln = stripComment(ln[1:])
	words := split(ln)
	if len(words) == 0 {
		return "", nil, true // a comment or empty request
	}
	args := make([]string, 0, len(words)-1)
	for _, w := range words[1:] {
		args = append(args, unescape(w))
	}
	return words[0], args, true
}

// stripComment drops a \" or \# comment.
func stripComment(s string) string {
	for i := 0; i+1 < len(s); i++ {
		if s[i] != '\\' {
			continue
		}
		if s[i+1] == '"' || s[i+1] == '#' {
			return s[:i]
		}
		i++ // an escape: skip its character
	}
	return s
}

// split splits roff arguments: on unescaped spaces, with double-quoted
// arguments ("" inside is a quote).
func split(s string) []string {
	var (
		out []string
		b   strings.Builder
		in  bool // in a word
		q   bool // quoted
	)
	flush := func() {
		if in {
			out = append(out, b.String())
		}
		b.Reset()
		in, q = false, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			b.WriteByte(c)
			b.WriteByte(s[i+1])
			i++
			in = true
		case c == '"' && !in:
			in, q = true, true
		case c == '"' && q:
			if i+1 < len(s) && s[i+1] == '"' {
				b.WriteByte('"')
				i++
			} else {
				out = append(out, b.String())
				b.Reset()
				in, q = false, false
			}
		case (c == ' ' || c == '\t') && !q:
			flush()
		default:
			b.WriteByte(c)
			in = true
		}
	}
	flush()
	return out
}

// specials are the roff special characters text commonly uses.
var specials = map[string]string{
	"em": "—", "en": "–", "hy": "-", "aq": "'", "dq": "\"", "lq": "“", "rq": "”", "oq": "‘", "cq": "’",
	"ga": "`", "ha": "^", "ti": "~", "rs": `\`, "ba": "|", "bu": "•", "co": "©", "rg": "®", "tm": "™",
	"Lq": "“", "Rq": "”", "<=": "≤", ">=": "≥", "->": "→", "<-": "←", "mu": "×", "de": "°", "pl": "+",
	"mi": "−", "eq": "=", "sl": "/", "lB": "[", "rB": "]", "lC": "{", "rC": "}", "la": "⟨", "ra": "⟩",
}

// unescape renders roff escapes: special characters, \e, \- and \&;
// font changes, strings and others are dropped.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch c := s[i]; c {
		case 'e', '\\':
			b.WriteByte('\\')
		case '-', '.', '\'', '`':
			b.WriteByte(c)
		case ' ', '~', '0':
			b.WriteByte(' ')
		case '&', '|', '^', ')', '%', ',', '/', 'c', 'd', 'u', 'p', 'r', 'a', 't', ':', '{', '}', 'E':
		case '(':
			if i+2 < len(s) {
				b.WriteString(specials[s[i+1:i+3]])
				i += 2
			}
		case '[':
			if j := strings.IndexByte(s[i:], ']'); j > 0 {
				name := s[i+1 : i+j]
				if r, ok := specials[name]; ok {
					b.WriteString(r)
				} else if cp, ok := strings.CutPrefix(name, "u"); ok {
					var r rune
					if _, err := fmt.Sscanf(cp, "%X", &r); err == nil {
						b.WriteRune(r)
					}
				}
				i += j
			}
		case 'f', 'F', 'n', '*', 'g', 'k', 'm', 'M', 'Y', 'V', 's':
			// \fB, \f(CW, \f[CR], \*(xx, \n[reg], \s-1, \s+2
			if i+1 < len(s) {
				switch s[i+1] {
				case '(':
					i += 3
				case '[':
					if j := strings.IndexByte(s[i+1:], ']'); j > 0 {
						i += j + 1
					}
				case '+', '-':
					i += 2
				default:
					i++
				}
				i = min(i, len(s))
			}
		case 'h', 'v', 'w', 'o', 'b', 'l', 'L', 'x', 'D', 'X', 'Z', 'R', 'A', 'B', 'C', 'N', 'S', 'H':
			// \h'1n' and other delimited arguments
			if i+1 < len(s) {
				d := s[i+1]
				if j := strings.IndexByte(s[i+2:], d); j >= 0 {
					i += j + 2
				}
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// callable are the mdoc macros that may follow others on a line.
var callable = map[string]bool{}

func init() {
	for _, m := range strings.Fields(`Ac Ad An Ao Ap Aq Ar At Bc Bo Bq Brc Bro Brq Bsx Bx Cd Cm Dc Do Dq Dv Dx Ec Em Eo Er
		Es Ev Fa Fc Fl Fn Fo Fr Ft Fx Ic In Li Lk Ms Mt Nm No Ns Nx Oc Oo Op Ox Pa Pc Pf Po Pq Qc Ql Qo Qq Sc Sm So Sq
		St Sx Sy Ta Tn Ux Va Vt Xc Xo Xr`) {
		callable[m] = true
	}
}

// call is a macro with its arguments, up to the next callable macro.
type call struct {
	name string
	args []string
}

// calls splits a parsed macro line into its macro calls.
func calls(name string, args []string) []call {
	out := []call{{name: name}}
	for _, a := range args {
		if callable[a] {
			out = append(out, call{name: a})
			continue
		}
		out[len(out)-1].args = append(out[len(out)-1].args, a)
	}
	return out
}

// isDelim reports whether a is mdoc punctuation, set apart from the word
// it follows (.Xr ls 1 ,).
func isDelim(a string) bool {
	switch a {
	case ".", ",", ":", ";", ")", "]", "?", "!", "(", "[", "|":
		return true
	}
	return false
}

// words drops trailing and leading punctuation arguments.
func words(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), isDelim)
}

// render is a line's text: its arguments with macro names dropped, a bare
// .Nm as the page's name, cross references as name(section), punctuation
// against its word.
func (d *doc) render(cs []call) string {
	var parts []string
	for _, c := range cs {
		args := c.args
		switch c.name {
		case "Xr":
			if len(args) >= 2 && !isDelim(args[0]) && !isDelim(args[1]) {
				args = append([]string{args[0] + "(" + args[1] + ")"}, args[2:]...)
			}
		case "Fl":
			args = slices.Clone(args)
			for i, a := range args {
				if !isDelim(a) {
					args[i] = "-" + a
				}
			}
			if len(args) == 0 || isDelim(args[0]) {
				args = append([]string{"-"}, args...)
			}
		case "An":
			args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "-split" || a == "-nosplit" })
		case "Nm":
			if (len(args) == 0 || isDelim(args[0])) && len(d.names) > 0 {
				args = append([]string{d.names[0]}, args...)
			}
		}
		parts = append(parts, args...)
	}
	var b strings.Builder
	open := true // no space before the next word
	for _, p := range parts {
		closing := isDelim(p) && p != "(" && p != "["
		if !open && !closing {
			b.WriteByte(' ')
		}
		b.WriteString(p)
		open = p == "(" || p == "["
	}
	return b.String()
}

// doc is one page being extracted.
type doc struct {
	rel   string
	idx   index
	file  codegraph.File
	refs  []extract.Ref
	slugs map[string]int
	names []string // the NAME section's .Nm names
	// synProg is the program of the SYNOPSIS's last .Nm; syn, a synopsis
	// command whose .Cm subcommands may continue on the next lines.
	synProg string
	syn     *extract.Ref
}

// flushSynopsis records the pending synopsis command.
func (d *doc) flushSynopsis() {
	if d.syn != nil {
		d.refs = append(d.refs, *d.syn)
		d.syn = nil
	}
}

type section struct {
	key, qual string
	level     int
	node      int
}

var fdInclude = regexp.MustCompile(`^#\s*include\s*[<"]([^>"]+)[>"]`)

func extractPage(rel, src string, idx index) (codegraph.File, []extract.Ref) {
	d := &doc{rel: rel, idx: idx, slugs: map[string]int{}}
	lines := strings.Split(strings.TrimSuffix(src, "\n"), "\n")
	d.file = codegraph.File{Path: rel, Language: Language}
	d.file.Nodes = append(d.file.Nodes, codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1,
		EndLine: len(lines)})

	var (
		stack   []section
		owner   = rel
		secName string // the current .Sh title, upper case
		para    []string
		sumNode = -1 // node awaiting its summary
		desc    string
		msec    string
		literal int // depth of literal displays
	)
	endPara := func() {
		if sumNode >= 0 && len(para) > 0 {
			if s := clip(flatten(strings.Join(para, " ")), maxSummary); s != "" {
				d.file.Nodes[sumNode].Summary, sumNode = s, -1
			}
		}
		para = para[:0]
	}
	heading := func(level, line int, title string) {
		endPara()
		title = flatten(title)
		slug := anchor(title, d.slugs)
		if slug == "" {
			return
		}
		for len(stack) > 0 && stack[len(stack)-1].level >= level {
			d.close(stack[len(stack)-1], line-1)
			stack = stack[:len(stack)-1]
		}
		parent, qual := rel, title
		if len(stack) > 0 {
			parent, qual = stack[len(stack)-1].key, stack[len(stack)-1].qual+qualSep+title
		}
		s := section{key: rel + "::" + slug, qual: qual, level: level, node: len(d.file.Nodes)}
		d.file.Nodes = append(d.file.Nodes, codegraph.Node{Key: s.key, Kind: "section", Name: clip(title, maxName),
			QualifiedName: clip(qual, maxQual), StartLine: line})
		d.file.Edges = append(d.file.Edges, codegraph.Edge{Src: parent, Dst: s.key, Kind: "contains",
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: line})
		stack = append(stack, s)
		owner, sumNode = s.key, s.node
	}

	for i := 0; i < len(lines); i++ {
		ln, line := lines[i], i+1
		name, args, isMacro := macroLine(ln)
		if !isMacro {
			if strings.HasPrefix(ln, `\"`) || strings.HasPrefix(ln, `\#`) {
				continue
			}
			text := unescape(stripComment(ln))
			if literal > 0 {
				d.command(owner, line, text)
				continue
			}
			if strings.TrimSpace(text) == "" {
				endPara()
				continue
			}
			para = append(para, text)
			continue
		}
		if name == "" {
			continue
		}
		if d.syn != nil {
			if name == "Cm" {
				d.syn.Command += " " + strings.Join(words(calls(name, args)[0].args), " ")
				continue
			}
			d.flushSynopsis()
		}
		switch name {
		case "Dt":
			if len(args) >= 2 {
				msec = args[1]
			}
			continue
		case "Dd", "Os":
			continue
		case "Sh":
			d.flushSynopsis()
			d.synProg = ""
			secName = strings.ToUpper(flatten(strings.Join(args, " ")))
			heading(1, line, strings.Join(args, " "))
			continue
		case "Ss":
			heading(2, line, strings.Join(args, " "))
			continue
		case "Nd":
			desc = flatten(d.render(calls("Nd", args)))
			continue
		case "Bd":
			endPara()
			if literal > 0 || slices.Contains(args, "-literal") || slices.Contains(args, "-unfilled") {
				literal++
			}
			continue
		case "Ed":
			if literal > 0 {
				literal--
			}
			continue
		case "Dl", "D1":
			endPara()
			if name == "Dl" {
				d.command(owner, line, d.render(calls("Dl", args)))
			}
			d.inline(owner, line, calls(name, args), secName)
			continue
		case "Pp", "Lp", "PP", "Bl", "El", "It", "br", "sp":
			endPara()
			if name == "It" {
				d.inline(owner, line, calls(name, args), secName)
			}
			continue
		case "so":
			continue
		}
		cs := calls(name, args)
		if secName == "NAME" {
			for _, c := range cs {
				if c.name == "Nm" {
					for _, a := range words(c.args) {
						d.names = append(d.names, strings.TrimSuffix(a, ","))
					}
				}
			}
			continue
		}
		d.inline(owner, line, cs, secName)
		if literal == 0 {
			para = append(para, d.render(cs))
		}
	}
	endPara()
	d.flushSynopsis()
	for i := len(stack) - 1; i >= 0; i-- {
		d.close(stack[i], len(lines))
	}

	fn := &d.file.Nodes[0]
	names := d.names
	if len(names) > 0 || desc != "" {
		fn.Summary = clip(strings.TrimPrefix(strings.Join(names, ", ")+" — "+desc, " — "), maxSummary)
	}
	if len(names) > 0 && msec != "" {
		pages := make([]any, 0, len(names))
		for _, n := range names {
			pages = append(pages, n+"("+msec+")")
		}
		fn.Attrs = map[string]any{"pages": pages, "section": msec}
		// A program's page documents the program's command.
		if c := msec[:1]; c == "1" || c == "6" || c == "8" {
			for _, n := range names {
				d.refs = append(d.refs, extract.Ref{Src: rel, Kind: "references", Line: 1, Command: n})
			}
		}
	}
	slices.SortFunc(d.file.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(d.file.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		return strings.Compare(a.Dst, b.Dst)
	})
	return d.file, d.refs
}

func (d *doc) close(s section, end int) {
	n := &d.file.Nodes[s.node]
	n.EndLine = max(end, n.StartLine)
}

// inline records the references of a line's macro calls from owner.
func (d *doc) inline(owner string, line int, cs []call, secName string) {
	ref := func(r extract.Ref) {
		r.Src, r.Line = owner, line
		if r.Kind == "" {
			r.Kind = "references"
		}
		d.refs = append(d.refs, r)
	}
	for i, c := range cs {
		w := words(c.args)
		switch c.name {
		case "Xr":
			if len(w) == 0 {
				continue
			}
			sec := ""
			if len(w) > 1 {
				sec = w[1]
			}
			for _, p := range d.idx.lookup(w[0], sec) {
				if p != d.rel {
					ref(extract.Ref{Path: p})
				}
			}
		case "Fn", "Fo":
			if len(w) > 0 {
				if n := cName(w[0]); n != "" {
					ref(extract.Ref{CSymbol: n})
				}
			}
		case "In":
			if len(w) > 0 {
				d.header(ref, w[0])
			}
		case "Fd":
			if m := fdInclude.FindStringSubmatch(strings.Join(c.args, " ")); m != nil {
				d.header(ref, m[1])
			}
		case "Ev":
			for _, a := range w {
				if name, ok := extract.EnvMention(a); ok {
					ref(extract.Ref{Env: name})
				}
			}
		case "Sx":
			if t := flatten(strings.Join(w, " ")); t != "" {
				if slug := anchor(t, map[string]int{}); slug != "" {
					ref(extract.Ref{Path: d.rel, Fragment: slug, Exact: true})
				}
			}
		case "Nm":
			if secName != "SYNOPSIS" || i != 0 {
				continue
			}
			// A synopsis line: the program and the subcommands after it.
			prog := d.synProg
			if prog == "" && len(d.names) > 0 {
				prog = d.names[0]
			}
			if len(w) > 0 {
				prog = w[0]
				d.synProg = prog
			}
			if prog == "" {
				continue
			}
			cmd := []string{prog}
			for _, c2 := range cs[1:] {
				if c2.name != "Cm" {
					break
				}
				cmd = append(cmd, words(c2.args)...)
			}
			d.flushSynopsis()
			d.syn = &extract.Ref{Src: owner, Kind: "references", Line: line, Command: strings.Join(cmd, " ")}
		}
	}
}

// header links to the header files named base of the path.
func (d *doc) header(ref func(extract.Ref), h string) {
	h = strings.Trim(h, "<>\"")
	if h == "" {
		return
	}
	ref(extract.Ref{NodeKind: "file", Name: path.Base(h), Unique: true})
}

var cIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// cName is a C function name, from "name" or "(*name)".
func cName(s string) string {
	s = strings.Trim(s, "(*)")
	if cIdent.MatchString(s) {
		return s
	}
	return ""
}

// command records a literal line as a command line, prompt dropped.
func (d *doc) command(owner string, line int, text string) {
	t := strings.TrimSpace(text)
	for _, p := range []string{"$ ", "% ", "# "} {
		if s, ok := strings.CutPrefix(t, p); ok {
			t = strings.TrimSpace(s)
			break
		}
	}
	if t == "" || strings.HasPrefix(t, "#") {
		return
	}
	d.refs = append(d.refs, extract.Ref{Src: owner, Kind: "references", Line: line, Command: t})
}

// anchor is a heading's key: lower case, punctuation dropped, spaces as
// hyphens, and -1, -2 for repeats within a page.
func anchor(title string, seen map[string]int) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(r)
		}
	}
	slug := b.String()
	if slug == "" {
		return ""
	}
	if _, taken := seen[slug]; !taken {
		seen[slug] = 1
		return slug
	}
	for n := seen[slug]; ; n++ {
		c := fmt.Sprintf("%s-%d", slug, n)
		if _, taken := seen[c]; !taken {
			seen[slug], seen[c] = n+1, 1
			return c
		}
	}
}

func flatten(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip cuts s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
