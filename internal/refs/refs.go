// Package refs finds what a Markdown body or a commit message refers to:
// issues and pull requests, the ones it closes, and the people and teams it
// mentions (docs/design/collaboration.md §2). It only reads text. Whether a
// target exists, and whether the author or a reader may see it, is the
// caller's to check.
package refs

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
)

// Ref is a reference to an issue or a pull request.
type Ref struct {
	Owner, Repo string // both "" for the repo the text is in
	Number      int64
	Closes      bool // a closing keyword comes right before it
	Start, End  int  // where it is in the source, without the keyword
}

// Mention is a person (Team "") or a team of an org.
type Mention struct {
	Login      string // the person's, or the team's org's
	Team       string
	Start, End int
}

// Found is what a text refers to, in order. A target named twice is there
// twice.
type Found struct {
	Refs     []Ref
	Mentions []Mention
}

// Limits on one text, so a body can't fan out without end. What is past
// them is left as plain text.
const (
	MaxRefs     = 100
	MaxMentions = 20
)

// md parses without linkify: a bare URL stays text, where this server's own
// are found.
var md = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.TaskList))

// hidden stands for each byte that isn't plain text (syntax, code, links),
// so offsets hold and nothing matches across it.
const hidden = 0

// Markdown finds the references in a Markdown body. base is this server's
// URL, for references written as one; "" finds none of those.
func Markdown(src, base string) Found { return markdown(src, base, MaxRefs, MaxMentions) }

// MarkdownAll is Markdown without its limits, for an import, which has to
// find every one that would mean something else here.
func MarkdownAll(src, base string) Found { return markdown(src, base, len(src), len(src)) }

func markdown(src, base string, maxRefs, maxMentions int) Found {
	b := []byte(src)
	masked := make([]byte, len(b)) // all hidden
	doc := md.Parser().Parse(text.NewReader(b))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.CodeSpan, *ast.CodeBlock, *ast.FencedCodeBlock, *ast.Link, *ast.Image, *ast.AutoLink, *ast.HTMLBlock, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			copy(masked[n.Segment.Start:n.Segment.Stop], b[n.Segment.Start:n.Segment.Stop])
		}
		return ast.WalkContinue, nil
	})
	return find(string(masked), base, maxRefs, maxMentions)
}

// Plain is a Markdown body with every byte that isn't plain text (syntax,
// code, links) as 0, so offsets hold: for an importer, whose source has
// references of its own forms. code is the same with only code as 0.
func Plain(src string) (plain, code string) {
	b := []byte(src)
	p, c := make([]byte, len(b)), []byte(src)
	hide := func(ls *text.Segments) {
		for i := range ls.Len() {
			l := ls.At(i)
			clear(c[l.Start:l.Stop])
		}
	}
	_ = ast.Walk(md.Parser().Parse(text.NewReader(b)), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.CodeSpan:
			for t := n.FirstChild(); t != nil; t = t.NextSibling() {
				if t, ok := t.(*ast.Text); ok {
					clear(c[t.Segment.Start:t.Segment.Stop])
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock:
			hide(n.Lines())
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock:
			hide(n.Lines())
			return ast.WalkSkipChildren, nil
		case *ast.Link, *ast.Image, *ast.AutoLink, *ast.HTMLBlock, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			copy(p[n.Segment.Start:n.Segment.Stop], b[n.Segment.Start:n.Segment.Stop])
		}
		return ast.WalkContinue, nil
	})
	return string(p), string(c)
}

const (
	name  = `[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9_-])?`
	login = `[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?`
)

var (
	refRE     = regexp.MustCompile(`^(?:(` + login + `)/(` + name + `))?[#!]([1-9][0-9]{0,17})`)
	urlRE     = regexp.MustCompile(`^/(` + login + `)/(` + name + `)/(?:issues|pulls?)/([1-9][0-9]{0,17})`) // pull is GitHub's, for the importer
	mentionRE = regexp.MustCompile(`^@(` + login + `)(?:/(` + login + `))?`)
	closeRE   = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_/@#.-])(?:close[sd]?|fix(?:es|ed)?|resolve[sd]?):?[ \t]+$`)
)

// Text finds the references in plain text, such as a commit message.
func Text(src, base string) Found { return find(src, base, MaxRefs, MaxMentions) }

func find(src, base string, maxRefs, maxMentions int) Found {
	var f Found
	add := func(owner, repo, number string, start, end int) {
		n, err := strconv.ParseInt(number, 10, 64)
		if err != nil || len(f.Refs) >= maxRefs {
			return
		}
		f.Refs = append(f.Refs, Ref{Owner: owner, Repo: repo, Number: n, Start: start, End: end,
			Closes: closeRE.MatchString(src[max(0, start-24):start])})
	}
	urls := map[int]int{} // a URL's start to its end
	if base = strings.TrimSuffix(base, "/"); base != "" {
		for at := 0; ; {
			i := strings.Index(src[at:], base+"/")
			if i < 0 {
				break
			}
			start := at + i
			at = start + len(base)
			if m := urlRE.FindStringSubmatchIndex(src[at:]); m != nil && opens(src, start) && wordEnds(src, at+m[1]) {
				urls[start] = at + m[1]
			}
		}
	}
	sub := func(from int, m []int, i int) string {
		if m[2*i] < 0 {
			return ""
		}
		return src[from+m[2*i] : from+m[2*i+1]]
	}
	for at := 0; at < len(src); {
		if end, ok := urls[at]; ok {
			from := at + len(base)
			m := urlRE.FindStringSubmatchIndex(src[from:])
			add(sub(from, m, 1), sub(from, m, 2), sub(from, m, 3), at, end)
			at = end
			continue
		}
		if !opens(src, at) {
			at++
			continue
		}
		if m := refRE.FindStringSubmatchIndex(token(src, at)); m != nil && wordEnds(src, at+m[1]) {
			add(sub(at, m, 1), sub(at, m, 2), sub(at, m, 3), at, at+m[1])
			at += m[1]
			continue
		}
		if src[at] == '@' {
			if m := mentionRE.FindStringSubmatchIndex(token(src, at)); m != nil && wordEnds(src, at+m[1]) {
				if len(f.Mentions) < maxMentions {
					f.Mentions = append(f.Mentions, Mention{Login: sub(at, m, 1), Team: sub(at, m, 2), Start: at, End: at + m[1]})
				}
				at += m[1]
				continue
			}
		}
		at++
	}
	return f
}

// token is src from at to the next space or hidden byte, which no
// reference spans, and at most 256 bytes of it. It looks no further than
// those 256 bytes: find calls it at nearly every offset, and searching on
// to the next space each time made a long text with none quadratic.
func token(src string, at int) string {
	s := src[at:min(len(src), at+256)]
	if i := strings.IndexAny(s, " \t\r\n\x00"); i >= 0 {
		s = s[:i]
	}
	return s
}

// opens says a reference may start at at: at the start, or after a space,
// Markdown's syntax or opening punctuation. A backslash before it escapes
// it, and a letter makes it part of a word (an email address, a URL).
func opens(src string, at int) bool {
	if at == 0 {
		return true
	}
	return strings.IndexByte(" \t\r\n\x00([{,;:\"'", src[at-1]) >= 0
}

// wordEnds says a reference may end at at: no word goes on from there.
func wordEnds(src string, at int) bool {
	if at >= len(src) {
		return true
	}
	c := src[at]
	return c < 0x80 && c != '_' && c != '@' && (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z')
}
