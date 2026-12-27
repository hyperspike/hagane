// Package markup renders Markdown from repositories to HTML that is safe to
// insert into the SPA (docs/research/ui-security.md §2.2): GitHub-flavoured
// Markdown with goldmark, then bluemonday. Raw HTML in the source is
// dropped, not escaped into view. Links and images that point into the
// repository are rewritten to the SPA's pages and the raw-file endpoint;
// heading ids carry a user-content- prefix, so a document can't clobber the
// page's own ids.
package markup

import (
	"bytes"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// IDPrefix goes before every heading id and every #fragment link.
const IDPrefix = "user-content-"

// Base says where a document lives, to resolve its relative links.
type Base struct {
	Owner, Repo string
	// Ref is the revision the page shows; links stay on it.
	Ref string
	// Dir is the document's directory, relative to the root ("" for the root).
	Dir string
	// Raw is the raw-file endpoint's path, such as /api/ui/repos/acme/widgets/raw;
	// images in the repository load from Raw?ref=…&path=….
	Raw string
	// Attachments, when set, is where a comment's /attachments/{id} is, such
	// as /api/ui/repos/acme/widgets/attachments/.
	Attachments string
	// Pages, when set, is a wiki's page path, such as /acme/widgets/wiki/:
	// relative links go to its pages, by file name without .md.
	Pages string
	// Links are links to put on stretches of the source's plain text, in
	// order and not overlapping: what a comment refers to and mentions.
	Links []Link
}

// Link goes to Href, a path of this site, from the source's bytes Start to
// End. One whose bytes aren't all in one piece of plain text is left out.
type Link struct {
	Start, End  int
	Href, Title string
}

// IsMarkdown says whether a file is rendered as Markdown.
func IsMarkdown(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown", ".mdown", ".mkd", ".mkdn":
		return true
	}
	return false
}

// Render turns Markdown into sanitized HTML.
func Render(src []byte, b Base) (string, error) {
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM, &math{}),
		goldmark.WithParserOptions(parser.WithAutoHeadingID(),
			parser.WithASTTransformers(util.Prioritized(rewriter{b}, 100), util.Prioritized(linker(b.Links), 200))),
	)
	var out bytes.Buffer
	if err := md.Convert(src, &out); err != nil {
		return "", err
	}
	return policy.Sanitize(out.String()), nil
}

var policy = func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowAttrs("id").Matching(regexp.MustCompile(`^`+IDPrefix+`[\p{L}\p{N}_-]+$`)).OnElements("h1", "h2", "h3", "h4", "h5", "h6")
	p.AllowAttrs("class").Matching(regexp.MustCompile(`^language-[\w+#.-]+$`)).OnElements("code")
	// GFM task lists.
	p.AllowAttrs("type").Matching(regexp.MustCompile(`^checkbox$`)).OnElements("input")
	p.AllowAttrs("checked", "disabled").OnElements("input")
	// An issue's title, on a link to it: any text, which is escaped.
	p.AllowAttrs("title").OnElements("a")
	// Maths (math.go): MathML's presentation elements, and their layout
	// attributes with plain values. No href, and no style.
	p.AllowNoAttrs().OnElements(mathElements...)
	p.AllowAttrs(mathAttrs...).Matching(mathValue).OnElements(mathElements...)
	p.AllowAttrs("encoding").Matching(regexp.MustCompile(`^application/x-tex$`)).OnElements("annotation")
	p.AllowURLSchemes("http", "https", "mailto")
	p.RequireNoFollowOnLinks(true)
	p.AddTargetBlankToFullyQualifiedLinks(true)
	return p
}()

// rewriter resolves links and images against Base, and prefixes heading ids.
type rewriter struct{ b Base }

func (r rewriter) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Heading:
			if id, ok := n.AttributeString("id"); ok {
				if s, ok := id.([]byte); ok {
					n.SetAttributeString("id", []byte(IDPrefix+string(s)))
				}
			}
		case *ast.Link:
			n.Destination = []byte(r.link(string(n.Destination), false))
		case *ast.Image:
			n.Destination = []byte(r.link(string(n.Destination), true))
		}
		return ast.WalkContinue, nil
	})
}

// link resolves one destination. Absolute URLs are left to the sanitizer,
// which keeps only http, https and mailto.
func (r rewriter) link(dest string, image bool) string {
	if dest == "" {
		return dest
	}
	if strings.HasPrefix(dest, "#") {
		return "#" + IDPrefix + strings.TrimPrefix(dest, "#")
	}
	u, err := url.Parse(dest)
	if err != nil || u.Scheme != "" || u.Host != "" || strings.HasPrefix(dest, "//") {
		return dest
	}
	if id, ok := strings.CutPrefix(u.Path, "/attachments/"); ok && r.b.Attachments != "" {
		return r.b.Attachments + url.PathEscape(id)
	}
	p := u.Path
	if !strings.HasPrefix(p, "/") {
		p = path.Join("/", r.b.Dir, p)
	}
	dir := strings.HasSuffix(u.Path, "/")
	p = strings.TrimPrefix(path.Clean(p), "/")
	if image {
		return r.b.Raw + "?" + url.Values{"ref": {r.b.Ref}, "path": {p}}.Encode()
	}
	if r.b.Pages != "" {
		out := r.b.Pages
		for i, seg := range strings.Split(strings.TrimSuffix(p, ".md"), "/") {
			if i > 0 {
				out += "/"
			}
			out += url.PathEscape(seg)
		}
		if u.Fragment != "" {
			out += "#" + IDPrefix + u.Fragment
		}
		return out
	}
	kind := "blob"
	if dir || p == "" {
		kind = "tree"
	}
	out := "/" + url.PathEscape(r.b.Owner) + "/" + url.PathEscape(r.b.Repo) + "/" + kind + "/" + url.PathEscape(r.b.Ref)
	for _, seg := range strings.Split(p, "/") {
		if seg != "" {
			out += "/" + url.PathEscape(seg)
		}
	}
	if u.Fragment != "" {
		out += "#" + IDPrefix + u.Fragment
	}
	return out
}

// linker puts links on the text. It runs after rewriter, which would take
// theirs for a document's own.
type linker []Link

func (l linker) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	if len(l) == 0 {
		return
	}
	var texts []*ast.Text
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch n := n.(type) {
		case *ast.Link, *ast.Image, *ast.AutoLink, *ast.CodeSpan:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			if entering {
				texts = append(texts, n)
			}
		}
		return ast.WalkContinue, nil
	})
	for _, t := range texts {
		if t.Parent() == nil {
			continue // joined to the one before
		}
		// The parser may leave one run of text in pieces, as at the _ of
		// @bob_smith.
		for !t.SoftLineBreak() && !t.HardLineBreak() {
			next, ok := t.NextSibling().(*ast.Text)
			if !ok || next.Segment.Start != t.Segment.Stop {
				break
			}
			t.Segment = text.NewSegment(t.Segment.Start, next.Segment.Stop)
			t.SetSoftLineBreak(next.SoftLineBreak())
			t.SetHardLineBreak(next.HardLineBreak())
			t.Parent().RemoveChild(t.Parent(), next)
		}
		for _, x := range l {
			if x.Start < t.Segment.Start || x.End > t.Segment.Stop {
				continue
			}
			// t keeps what is after the link, and its line break.
			parent := t.Parent()
			if x.Start > t.Segment.Start {
				parent.InsertBefore(parent, t, ast.NewTextSegment(text.NewSegment(t.Segment.Start, x.Start)))
			}
			a := ast.NewLink()
			a.Destination = []byte(x.Href)
			if x.Title != "" {
				a.Title = []byte(x.Title)
			}
			a.AppendChild(a, ast.NewTextSegment(text.NewSegment(x.Start, x.End)))
			parent.InsertBefore(parent, t, a)
			t.Segment = text.NewSegment(x.End, t.Segment.Stop)
		}
	}
}
