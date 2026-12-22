// Package markdown extracts Markdown documents into the code graph: a file
// node, a section node per heading, and references from links, images and
// code spans to other files and symbols. Only headings and first paragraphs
// leave the client, never section bodies. Agent memory files (CLAUDE.md,
// CLAUDE.local.md, GEMINI.md, AGENTS.md, AGENT.md) also import the files
// their `@path` mentions name.
//
// Sections are keyed by their GitHub anchor (`docs/a.md::usage`), so links
// with fragments resolve. Links and code spans are extract.Refs, resolved
// against every extractor's nodes; see
// docs/decisions/extraction-coverage.md.
package markdown

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/diagram"
)

const (
	// MaxSource is the largest document parsed; larger ones are skipped
	// with a warning.
	MaxSource = 4 << 20
	// maxSummary bounds a section's or file's summary, in bytes: about a
	// docstring's first paragraph.
	maxSummary = 1000
	maxName    = 1024
	maxQual    = 2048
	// qualSep joins the heading path in a section's qualified name.
	qualSep = " › "
)

// Extractor is the Markdown extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "markdown" }

// Extract implements extract.Extractor. Run alone, references resolve only
// among Markdown files; extract.Extract resolves them against every
// extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, refs, warnings, err := x.ExtractRefs(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	return extract.Link(opts, files, refs), warnings, nil
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, isMarkdown, func(rel string) error { paths = append(paths, rel); return nil }); err != nil {
		return nil, nil, nil, err
	}
	md := goldmark.New(goldmark.WithExtensions(extension.GFM))
	var (
		files    []codegraph.File
		refs     []extract.Ref
		warnings []string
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
			warnings = append(warnings, fmt.Sprintf("%s: skipped, not UTF-8", rel))
			continue
		}
		f, r := extractFile(md, rel, src)
		files = append(files, f)
		refs = append(refs, r...)
	}
	return files, refs, warnings, nil
}

func isMarkdown(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext == ".md" || ext == ".markdown"
}

// doc is one document being extracted.
type doc struct {
	rel   string
	src   []byte
	lines []int // byte offset of each line start
	file  codegraph.File
	refs  []extract.Ref
	// claude is set for a Claude Code memory file, whose @path mentions
	// are imports.
	claude bool
}

// isClaudeMemory reports whether rel is an agent memory file that expands
// `@path` imports: Claude Code's CLAUDE.md and CLAUDE.local.md, Gemini
// CLI's GEMINI.md, and AGENTS.md (or AGENT.md), which some hosts read the
// same way.
func isClaudeMemory(rel string) bool {
	switch path.Base(rel) {
	case "CLAUDE.md", "CLAUDE.local.md", "GEMINI.md", "AGENTS.md", "AGENT.md":
		return true
	}
	return false
}

func (d *doc) line(off int) int {
	i, _ := slices.BinarySearch(d.lines, off+1)
	return max(i, 1)
}

// section is an open heading while the document is walked.
type section struct {
	key, qual string
	level     int
	node      int // index in file.Nodes
}

func extractFile(md goldmark.Markdown, rel string, src []byte) (codegraph.File, []extract.Ref) {
	d := &doc{rel: rel, src: src, lines: []int{0}, claude: isClaudeMemory(rel)}
	for i, c := range src {
		if c == '\n' && i+1 < len(src) {
			d.lines = append(d.lines, i+1)
		}
	}
	body := blankFrontMatter(src)
	root := md.Parser().Parse(text.NewReader(body))
	d.file = codegraph.File{Path: rel, Language: "markdown"}
	d.file.Nodes = append(d.file.Nodes, codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: len(d.lines)})

	// A summary is the first paragraph: the document's anywhere, a
	// section's before the next heading.
	var (
		stack   []section
		slugs   = map[string]int{}
		owner   = rel // key that references attach to
		fileSum bool
		secSum  = -1 // node awaiting its summary
		// Diagram fences (mermaid, dot, graphviz), numbered per section.
		diagrams = diagram.NewEmitter(rel)
		fences   = map[string]int{}
	)
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		if h, ok := n.(*ast.Heading); ok {
			title := strings.TrimSpace(flatten(plain(h, body)))
			if title == "" || h.Lines().Len() == 0 {
				continue
			}
			slug := anchor(title, slugs)
			if slug == "" {
				continue
			}
			start := d.line(h.Lines().At(0).Start)
			for len(stack) > 0 && stack[len(stack)-1].level >= h.Level {
				d.close(stack[len(stack)-1], start-1)
				stack = stack[:len(stack)-1]
			}
			parent, qual := rel, title
			if len(stack) > 0 {
				top := stack[len(stack)-1]
				parent, qual = top.key, top.qual+qualSep+title
			}
			s := section{key: rel + "::" + slug, qual: qual, level: h.Level, node: len(d.file.Nodes)}
			d.file.Nodes = append(d.file.Nodes, codegraph.Node{Key: s.key, Kind: "section", Name: clip(title, maxName),
				QualifiedName: clip(qual, maxQual), StartLine: start})
			d.file.Edges = append(d.file.Edges, codegraph.Edge{Src: parent, Dst: s.key, Kind: "contains",
				Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: start})
			stack = append(stack, s)
			owner, secSum = s.key, s.node
			d.inlines(h, body, owner)
			d.imports(h, body)
			continue
		}
		if fc, ok := n.(*ast.FencedCodeBlock); ok && fc.Lines().Len() > 0 {
			lang := strings.ToLower(strings.TrimSpace(string(fc.Language(body))))
			if shellFences[lang] {
				// Each line may run a program's command.
				for i := 0; i < fc.Lines().Len(); i++ {
					seg := fc.Lines().At(i)
					if ln := strings.TrimSpace(string(seg.Value(body))); ln != "" && !strings.HasPrefix(ln, "#") {
						d.refs = append(d.refs, extract.Ref{Src: owner, Kind: "references", Line: d.line(seg.Start), Command: ln})
					}
				}
			}
			var ds []*diagram.Diagram
			switch lang {
			case "mermaid":
				ds = diagram.ParseMermaid(string(fc.Lines().Value(body)))
			case "dot", "graphviz":
				ds = diagram.ParseDOT(string(fc.Lines().Value(body)))
			}
			for _, dg := range ds {
				fences[owner]++
				key := owner + "/diagram" + strconv.Itoa(fences[owner])
				if owner == rel {
					key = rel + "::diagram" + strconv.Itoa(fences[owner])
				}
				diagrams.Emit(dg, key, owner, d.line(fc.Lines().At(0).Start)-1)
			}
		}
		if p, ok := n.(*ast.Paragraph); ok && (!fileSum || secSum >= 0) {
			if sum := clip(flatten(plain(p, body)), maxSummary); sum != "" {
				if !fileSum {
					d.file.Nodes[0].Summary, fileSum = sum, true
				}
				if secSum >= 0 {
					d.file.Nodes[secSum].Summary, secSum = sum, -1
				}
			}
		}
		d.inlines(n, body, owner)
		d.imports(n, body)
	}
	for i := len(stack) - 1; i >= 0; i-- {
		d.close(stack[i], len(d.lines))
	}
	d.file.Nodes = append(d.file.Nodes, diagrams.Nodes...)
	d.file.Edges = append(d.file.Edges, diagrams.Edges...)
	d.refs = append(d.refs, diagrams.Refs...)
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

// inlines records the links, images and code spans under n as refs from
// owner.
func (d *doc) inlines(n ast.Node, src []byte, owner string) {
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := c.(type) {
		case *ast.Link:
			d.link(owner, string(v.Destination), d.lineOf(v, src))
		case *ast.Image:
			d.link(owner, string(v.Destination), d.lineOf(v, src))
		case *ast.CodeSpan:
			if inLink(v) {
				// A link's text: its destination says what it names
				// ([`CLAUDE.md`](../CLAUDE.md) is the root one).
				return ast.WalkSkipChildren, nil
			}
			if s := strings.TrimSpace(string(plain(v, src))); s != "" {
				r := extract.Ref{Src: owner, Kind: "references", Line: d.lineOf(v, src), Span: s, Prose: true}
				if name, ok := extract.EnvMention(s); ok {
					if strings.HasPrefix(s, "CONFIG_") {
						d.refs = append(d.refs, r) // also a Kconfig symbol
					}
					r.Span, r.Env = "", name
				} else if strings.Contains(s, " ") {
					// A command line, when it runs a program's command.
					d.refs = append(d.refs, extract.Ref{Src: owner, Kind: "references", Line: r.Line, Command: s})
				} else if key, ok := extract.ConfigMention(s); ok {
					// Also a configuration key, when code reads one.
					d.refs = append(d.refs, extract.Ref{Src: owner, Kind: "references", Line: r.Line, ConfigKey: key})
				}
				d.refs = append(d.refs, r)
			}
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock, *ast.CodeBlock, *ast.HTMLBlock:
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
}

// inLink reports whether n is inside a link's text.
func inLink(n ast.Node) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if _, ok := p.(*ast.Link); ok {
			return true
		}
	}
	return false
}

// imports records, in a Claude Code memory file, each `@path` under n as an
// import of that path by the file. As in Claude Code, a mention starts a
// line or follows whitespace (so e-mail addresses are not imports), is
// relative to the file, and is ignored in code spans and code blocks.
// Trailing sentence punctuation is dropped. Home (`~/`) and absolute paths
// are outside the repository and add no edge.
func (d *doc) imports(n ast.Node, src []byte) {
	if !d.claude {
		return
	}
	// Text runs contiguous in the source: goldmark splits text at
	// delimiter characters such as _ and *, which paths contain.
	type run struct{ start, end int }
	var runs []run
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := c.(type) {
		case *ast.Text:
			seg := v.Segment
			if k := len(runs) - 1; k >= 0 && runs[k].end == seg.Start {
				runs[k].end = seg.Stop
			} else {
				runs = append(runs, run{seg.Start, seg.Stop})
			}
		case *ast.CodeSpan, *ast.FencedCodeBlock, *ast.CodeBlock, *ast.HTMLBlock, *ast.RawHTML, *ast.Link, *ast.Image, *ast.AutoLink:
			runs = append(runs, run{-1, -1}) // breaks contiguity
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	for _, r := range runs {
		for i := r.start; i >= 0 && i < r.end; i++ {
			if src[i] != '@' || i > 0 && !unicode.IsSpace(rune(src[i-1])) {
				continue
			}
			j := i + 1
			for j < r.end && !unicode.IsSpace(rune(src[j])) {
				j++
			}
			at := i
			dest := strings.TrimRight(string(src[i+1:j]), ".,;:!?)]}'\"")
			i = j
			if dest == "" || strings.HasPrefix(dest, "/") || strings.HasPrefix(dest, "~") {
				continue
			}
			if target, _, ok := extract.LocalLink(d.rel, dest); ok && target != d.rel {
				d.refs = append(d.refs, extract.Ref{Src: d.rel, Kind: "imports", Line: d.line(at), Path: target})
			}
		}
	}
}

// link records a local link destination (see extract.LocalLink).
func (d *doc) link(owner, dest string, line int) {
	if target, frag, ok := extract.LocalLink(d.rel, dest); ok {
		d.refs = append(d.refs, extract.Ref{Src: owner, Kind: "references", Line: line, Path: target, Fragment: frag})
	}
}

// lineOf is n's line: its own position, else its first text, else its
// enclosing block's first line.
func (d *doc) lineOf(n ast.Node, src []byte) int {
	if p := n.Pos(); p >= 0 {
		return d.line(p)
	}
	var off = -1
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := c.(*ast.Text); ok && entering {
			off = t.Segment.Start
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	for b := n; off < 0 && b != nil; b = b.Parent() {
		if b.Type() == ast.TypeBlock && b.Lines().Len() > 0 {
			off = b.Lines().At(0).Start
		}
	}
	return d.line(max(off, 0))
}

// plain is the text of n's inlines: text, code, link and image text, with
// soft breaks as spaces.
func plain(n ast.Node, src []byte) []byte {
	var b bytes.Buffer
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := c.(type) {
		case *ast.Text:
			b.Write(v.Value(src))
			if v.SoftLineBreak() || v.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(v.Value)
		case *ast.AutoLink:
			b.Write(v.Label(src))
		case *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return b.Bytes()
}

// anchor is GitHub's heading anchor: lower case, punctuation dropped,
// spaces as hyphens, and -1, -2 for repeats within a document.
func anchor(title string, seen map[string]int) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.M, r):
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

// blankFrontMatter replaces a leading YAML (---) or TOML (+++) front matter
// block with spaces, keeping offsets and line numbers.
func blankFrontMatter(src []byte) []byte {
	for _, fence := range []string{"---", "+++"} {
		if !bytes.HasPrefix(src, []byte(fence+"\n")) && !bytes.HasPrefix(src, []byte(fence+"\r\n")) {
			continue
		}
		rest := src[len(fence)+1:]
		for off := 0; off < len(rest); {
			nl := bytes.IndexByte(rest[off:], '\n')
			ln := rest[off:]
			if nl >= 0 {
				ln = rest[off : off+nl]
			}
			if t := string(bytes.TrimRight(ln, "\r")); t == fence || fence == "---" && t == "..." {
				end := len(fence) + 1 + off + len(ln)
				out := slices.Clone(src)
				for i := range end {
					if out[i] != '\n' {
						out[i] = ' '
					}
				}
				return out
			}
			if nl < 0 {
				break
			}
			off += nl + 1
		}
	}
	return src
}

func flatten(b []byte) string { return strings.Join(strings.Fields(string(b)), " ") }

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

// shellFences are the code block languages whose lines are command lines;
// an unlabelled block too.
var shellFences = map[string]bool{"": true, "sh": true, "bash": true, "shell": true, "console": true, "zsh": true,
	"shell-session": true}
