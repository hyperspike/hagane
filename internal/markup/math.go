package markup

import (
	"bytes"
	"regexp"
	"strings"

	"github.com/wyatt915/treeblood"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Maths, as GitHub writes it: $…$ and $`…`$ inline, $$…$$ displayed,
// and ```math blocks. It is rendered here to MathML (treeblood, pure Go),
// so no script runs in the browser, and the sanitizer keeps only MathML's
// presentation elements and attributes. A formula past the limits, or one
// treeblood can't read, shows as its source in a code span.
const (
	// maxTeX is the most source one formula may have.
	maxTeX = 2000
	// maxFormulas is the most formulas one document renders.
	maxFormulas = 200
	// maxMathML is the most MathML one formula may render to, and
	// maxDocMathML all of a document's.
	maxMathML    = 64 << 10
	maxDocMathML = 1 << 20
)

// macroDefs are TeX's ways of defining commands: each defined command can
// expand to several more, so a short formula could render to megabytes.
var macroDefs = regexp.MustCompile(`\\(def|gdef|edef|xdef|let|newcommand|renewcommand|providecommand|DeclareMathOperator)([^A-Za-z]|$)`)

var (
	kindMathInline = ast.NewNodeKind("MathInline")
	kindMathBlock  = ast.NewNodeKind("MathBlock")
)

type mathInline struct {
	ast.BaseInline
	tex     string
	display bool // $$…$$ in a line of text
}

func (n *mathInline) Kind() ast.NodeKind { return kindMathInline }

func (n *mathInline) Dump(source []byte, level int) {
	ast.DumpHelper(n, source, level, map[string]string{"TeX": n.tex}, nil)
}

type mathBlock struct {
	ast.BaseBlock
	tex    strings.Builder
	closed bool // a block that opened and closed on one line
}

func (n *mathBlock) Kind() ast.NodeKind { return kindMathBlock }

func (n *mathBlock) Dump(source []byte, level int) {
	ast.DumpHelper(n, source, level, map[string]string{"TeX": n.tex.String()}, nil)
}

// math is the extension: a new one for each document, as it counts.
type math struct {
	formulas, bytes int
}

func (m *math) Extend(md goldmark.Markdown) {
	md.Parser().AddOptions(
		parser.WithInlineParsers(util.Prioritized(mathInlineParser{}, 150)),
		parser.WithBlockParsers(util.Prioritized(mathBlockParser{}, 150)),
		parser.WithASTTransformers(util.Prioritized(mathFences{}, 50)),
	)
	md.Renderer().AddOptions(renderer.WithNodeRenderers(util.Prioritized(m, 150)))
}

// --- inline: $…$, $`…`$ and $$…$$ ---

type mathInlineParser struct{}

func (mathInlineParser) Trigger() []byte { return []byte{'$'} }

func (mathInlineParser) Parse(_ ast.Node, block text.Reader, _ parser.Context) ast.Node {
	line, _ := block.PeekLine()
	tex, n, display := inlineMath(line)
	if n == 0 {
		return nil
	}
	block.Advance(n)
	return &mathInline{tex: tex, display: display}
}

// inlineMath finds the formula line starts with, and its length with its
// delimiters: 0 when there is none. $5 and $10 is no formula: a closing $
// can't follow a space or come before a digit, nor an opening one come
// before a space.
func inlineMath(line []byte) (tex string, n int, display bool) {
	switch {
	case bytes.HasPrefix(line, []byte("$$")):
		if end := closing(line, 2, "$$"); end > 2 {
			return string(line[2:end]), end + 2, true
		}
		return "", 0, false
	case bytes.HasPrefix(line, []byte("$`")):
		if end := bytes.Index(line[2:], []byte("`$")); end > 0 {
			return string(line[2 : 2+end]), end + 4, false
		}
		return "", 0, false
	}
	if len(line) < 3 || line[1] == ' ' || line[1] == '\t' {
		return "", 0, false
	}
	for at := 1; ; {
		end := closing(line, at, "$")
		if end < 0 {
			return "", 0, false
		}
		before := line[end-1]
		after := byte(0)
		if end+1 < len(line) {
			after = line[end+1]
		}
		if before != ' ' && before != '\t' && (after < '0' || after > '9') {
			return string(line[1:end]), end + 1, false
		}
		at = end + 1
	}
}

// closing is where delim next is in line from at, past backslash escapes;
// -1 for nowhere.
func closing(line []byte, at int, delim string) int {
	for i := at; i < len(line); i++ {
		switch {
		case line[i] == '\\':
			i++
		case bytes.HasPrefix(line[i:], []byte(delim)):
			return i
		}
	}
	return -1
}

// --- blocks: $$ on lines of their own ---

type mathBlockParser struct{}

func (mathBlockParser) Trigger() []byte { return []byte{'$'} }

func (mathBlockParser) Open(_ ast.Node, reader text.Reader, _ parser.Context) (ast.Node, parser.State) {
	line, _ := reader.PeekLine()
	pos := bytes.IndexByte(line, '$')
	if pos < 0 || !bytes.HasPrefix(line[pos:], []byte("$$")) || len(bytes.TrimSpace(line[:pos])) != 0 {
		return nil, parser.NoChildren
	}
	rest := bytes.TrimSpace(line[pos+2:])
	n := &mathBlock{}
	if end := bytes.Index(rest, []byte("$$")); end >= 0 {
		// $$…$$ alone on its line; anything after it isn't ours.
		if len(bytes.TrimSpace(rest[end+2:])) != 0 {
			return nil, parser.NoChildren
		}
		n.tex.Write(rest[:end])
		n.closed = true
	} else {
		n.tex.Write(rest)
	}
	reader.AdvanceToEOL()
	return n, parser.NoChildren
}

func (mathBlockParser) Continue(node ast.Node, reader text.Reader, _ parser.Context) parser.State {
	n := node.(*mathBlock)
	if n.closed {
		return parser.Close
	}
	line, _ := reader.PeekLine()
	if line == nil {
		return parser.Close
	}
	if t := bytes.TrimSpace(line); bytes.HasSuffix(t, []byte("$$")) {
		if n.tex.Len() > 0 {
			n.tex.WriteByte('\n')
		}
		n.tex.Write(bytes.TrimSuffix(t, []byte("$$")))
		reader.AdvanceToEOL()
		return parser.Close
	}
	if n.tex.Len() > 0 {
		n.tex.WriteByte('\n')
	}
	n.tex.Write(bytes.TrimRight(line, "\r\n"))
	reader.AdvanceToEOL()
	return parser.Continue | parser.NoChildren
}

func (mathBlockParser) Close(ast.Node, text.Reader, parser.Context) {}
func (mathBlockParser) CanInterruptParagraph() bool                 { return true }
func (mathBlockParser) CanAcceptIndentedLine() bool                 { return false }

// --- ```math fences ---

type mathFences struct{}

func (mathFences) Transform(doc *ast.Document, reader text.Reader, _ parser.Context) {
	src := reader.Source()
	var fences []*ast.FencedCodeBlock
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if f, ok := n.(*ast.FencedCodeBlock); ok && entering && string(f.Language(src)) == "math" {
			fences = append(fences, f)
		}
		return ast.WalkContinue, nil
	})
	for _, f := range fences {
		m := &mathBlock{}
		for i := 0; i < f.Lines().Len(); i++ {
			seg := f.Lines().At(i)
			m.tex.Write(seg.Value(src))
		}
		f.Parent().ReplaceChild(f.Parent(), f, m)
	}
}

// --- rendering ---

func (m *math) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(kindMathInline, func(w util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			n := node.(*mathInline)
			m.write(w, n.tex, n.display, false)
		}
		return ast.WalkSkipChildren, nil
	})
	reg.Register(kindMathBlock, func(w util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			m.write(w, strings.TrimSpace(node.(*mathBlock).tex.String()), true, true)
		}
		return ast.WalkSkipChildren, nil
	})
}

// write renders one formula, or its source when it can't.
func (m *math) write(w util.BufWriter, tex string, display, block bool) {
	if mml, ok := m.mathML(tex, display); ok {
		if block {
			_, _ = w.WriteString("<p>" + mml + "</p>\n")
		} else {
			_, _ = w.WriteString(mml)
		}
		return
	}
	src := util.EscapeHTML([]byte(tex))
	if block {
		_, _ = w.WriteString(`<pre><code class="language-math">`)
		_, _ = w.Write(src)
		_, _ = w.WriteString("</code></pre>\n")
		return
	}
	_, _ = w.WriteString(`<code class="language-math">`)
	_, _ = w.Write(src)
	_, _ = w.WriteString("</code>")
}

func (m *math) mathML(tex string, display bool) (string, bool) {
	m.formulas++
	if tex == "" || len(tex) > maxTeX || m.formulas > maxFormulas || macroDefs.MatchString(tex) {
		return "", false
	}
	out, err := treeblood.TexToMML(tex, nil, display, display)
	if err != nil || len(out) > maxMathML || m.bytes+len(out) > maxDocMathML || strings.Contains(out, "<merror") {
		return "", false
	}
	m.bytes += len(out)
	return out, true
}

// What the sanitizer keeps of treeblood's MathML.
var (
	mathElements = []string{"math", "semantics", "annotation", "mrow", "mi", "mn", "mo", "ms", "mtext", "mspace",
		"msup", "msub", "msubsup", "mfrac", "msqrt", "mroot", "mover", "munder", "munderover", "mmultiscripts",
		"mprescripts", "none", "mtable", "mtr", "mtd", "mlabeledtr", "mstyle", "mpadded", "mphantom", "menclose"}
	mathAttrs = []string{"display", "displaystyle", "scriptlevel", "mathvariant", "mathsize", "mathcolor", "mathbackground",
		"stretchy", "form", "fence", "separator", "lspace", "rspace", "accent", "accentunder", "movablelimits",
		"largeop", "symmetric", "minsize", "maxsize", "linethickness", "columnalign", "rowalign", "columnspacing",
		"rowspacing", "columnlines", "rowlines", "frame", "width", "height", "depth", "voffset", "notation",
		"columnspan", "rowspan"}
	mathValue = regexp.MustCompile(`^[\w .,#%+-]{0,200}$`)
)
