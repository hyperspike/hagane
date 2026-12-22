package portal

import (
	"html"
	"html/template"
	"net/url"
	"strings"
	"unicode"

	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
)

// Memory content is untrusted data written by agents. The renderer parses
// a small subset of Markdown into a tree of a closed set of elements (p,
// h3-h5, ul, ol, li, blockquote, pre, code, em, strong, hr, br, a, plus
// text and an image placeholder). Nothing from the input becomes markup:
// text stays text, the only attribute is a vetted href, and images are
// never loaded. Links are limited to an allowlist of schemes. The web UI
// renders the tree with fixed elements (MemoryText.vue); Markdown
// serializes the same tree as HTML, which the tests check against hostile
// input.

type renderer struct {
	schemes map[string]bool
}

func newRenderer(extraSchemes []string) *renderer {
	r := &renderer{schemes: map[string]bool{"https": true, "http": true, "mailto": true}}
	for _, s := range extraSchemes {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" && s != "javascript" && s != "data" && s != "vbscript" && s != "file" {
			r.schemes[s] = true
		}
	}
	return r
}

// safeURL returns a normalized URL if its scheme is allowed.
func (r *renderer) safeURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return "", false
	}
	for _, c := range raw {
		if unicode.IsControl(c) || unicode.IsSpace(c) {
			return "", false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || !r.schemes[strings.ToLower(u.Scheme)] {
		return "", false
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		if u.Host == "" || u.User != nil {
			return "", false
		}
	}
	return u.String(), true
}

// Link describes a source URI: an href only if its scheme is allowed.
func (r *renderer) Link(raw string) apigen.Link {
	if raw == "" {
		return apigen.Link{}
	}
	l := apigen.Link{Text: raw}
	if u, ok := r.safeURL(raw); ok {
		l.Href = u
	}
	return l
}

const maxMarkdown = 200_000

type mdNode = apigen.MdNode

func el(tag apigen.MdNodeTag, children ...mdNode) mdNode {
	return mdNode{Tag: tag, Children: children}
}

func textNode(s string) mdNode { return mdNode{Tag: apigen.Text, Text: s} }

// Tree parses src into the element tree. It never returns nil.
func (r *renderer) Tree(src string) []mdNode {
	if len(src) > maxMarkdown {
		src = src[:maxMarkdown]
	}
	src = strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(src, "\n")
	out := []mdNode{}
	var para []string
	flush := func() {
		if len(para) > 0 {
			out = append(out, el(apigen.P, r.inline(strings.Join(para, "\n"))...))
			para = nil
		}
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trim := strings.TrimSpace(line)
		switch {
		case trim == "":
			flush()
		case strings.HasPrefix(trim, "```"):
			flush()
			var code []string
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
				code = append(code, lines[i])
			}
			out = append(out, el(apigen.Pre, mdNode{Tag: apigen.Code, Text: strings.Join(code, "\n")}))
		case strings.HasPrefix(trim, "#"):
			flush()
			n := 0
			for n < len(trim) && trim[n] == '#' {
				n++
			}
			if n <= 6 && n < len(trim) && trim[n] == ' ' {
				// Page headings are h1/h2, so memory headings start at h3.
				tag := [...]apigen.MdNodeTag{apigen.H3, apigen.H4, apigen.H5}[min(max(n+2, 3), 5)-3]
				out = append(out, el(tag, r.inline(strings.TrimSpace(trim[n:]))...))
			} else {
				para = append(para, line)
			}
		case trim == "---" || trim == "***":
			flush()
			out = append(out, el(apigen.Hr))
		case strings.HasPrefix(trim, "> "):
			flush()
			var q []string
			for ; i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">"); i++ {
				q = append(q, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), ">")))
			}
			i--
			out = append(out, el(apigen.Blockquote, el(apigen.P, r.inline(strings.Join(q, "\n"))...)))
		case isBullet(trim) || isOrdered(trim):
			flush()
			tag := apigen.Ul
			if isOrdered(trim) {
				tag = apigen.Ol
			}
			list := el(tag)
			for ; i < len(lines); i++ {
				t := strings.TrimSpace(lines[i])
				if (tag == apigen.Ul && !isBullet(t)) || (tag == apigen.Ol && !isOrdered(t)) {
					break
				}
				list.Children = append(list.Children, el(apigen.Li, r.inline(listText(t))...))
			}
			i--
			out = append(out, list)
		default:
			para = append(para, line)
		}
	}
	flush()
	return out
}

// Excerpt is the tree of the first n characters, as cards show it.
func (r *renderer) Excerpt(src string, n int) []mdNode { return r.Tree(clip(src, n)) }

func isBullet(t string) bool {
	return len(t) > 2 && (t[0] == '-' || t[0] == '*' || t[0] == '+') && t[1] == ' '
}

func isOrdered(t string) bool {
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	return i > 0 && i < 10 && i+1 < len(t) && t[i] == '.' && t[i+1] == ' '
}

func listText(t string) string {
	if isBullet(t) {
		return strings.TrimSpace(t[2:])
	}
	i := strings.Index(t, ". ")
	return strings.TrimSpace(t[i+2:])
}

// inline parses code spans, links, images (as placeholders), strong and
// emphasis. Runs of plain characters become text nodes.
func (r *renderer) inline(s string) []mdNode {
	var out []mdNode
	var text strings.Builder
	emit := func(n mdNode) {
		if text.Len() > 0 {
			out = append(out, textNode(text.String()))
			text.Reset()
		}
		out = append(out, n)
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '`':
			if j := strings.IndexByte(s[i+1:], '`'); j >= 0 {
				emit(mdNode{Tag: apigen.Code, Text: s[i+1 : i+1+j]})
				i += j + 2
				continue
			}
		case c == '!' && i+1 < len(s) && s[i+1] == '[':
			if alt, _, n, ok := parseLink(s[i+1:]); ok {
				emit(mdNode{Tag: apigen.Image, Text: alt})
				i += 1 + n
				continue
			}
		case c == '[':
			if label, target, n, ok := parseLink(s[i:]); ok {
				if u, safe := r.safeURL(target); safe {
					a := el(apigen.A, r.inline(label)...)
					a.Href = u
					emit(a)
				} else {
					text.WriteString(label + " (" + target + ")")
				}
				i += n
				continue
			}
		case c == '*' && strings.HasPrefix(s[i:], "**"):
			if j := strings.Index(s[i+2:], "**"); j > 0 {
				emit(el(apigen.Strong, r.inline(s[i+2:i+2+j])...))
				i += j + 4
				continue
			}
		case c == '*' || (c == '_' && (i == 0 || !isWordByte(s[i-1]))):
			if j := strings.IndexByte(s[i+1:], c); j > 0 && s[i+1] != ' ' {
				emit(el(apigen.Em, r.inline(s[i+1:i+1+j])...))
				i += j + 2
				continue
			}
		case c == '\n':
			emit(el(apigen.Br))
			i++
			continue
		}
		// Copy one rune.
		j := i + 1
		for j < len(s) && s[j]&0xC0 == 0x80 {
			j++
		}
		text.WriteString(s[i:j])
		i = j
	}
	if text.Len() > 0 {
		out = append(out, textNode(text.String()))
	}
	return out
}

// parseLink parses "[text](target)" at the start of s and returns the
// consumed length.
func parseLink(s string) (text, target string, n int, ok bool) {
	depth := 0
	end := -1
	for i := 0; i < len(s) && i < 500; i++ {
		switch s[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				end = i
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 || end+1 >= len(s) || s[end+1] != '(' {
		return "", "", 0, false
	}
	close := strings.IndexByte(s[end+2:], ')')
	if close < 0 || close > 2048 {
		return "", "", 0, false
	}
	return s[1:end], strings.TrimSpace(s[end+2 : end+2+close]), end + 2 + close + 1, true
}

func isWordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

// Markdown renders src as HTML by serializing its tree: every text is
// escaped and only the tree's fixed elements are emitted.
func (r *renderer) Markdown(src string) template.HTML {
	var b strings.Builder
	writeHTML(&b, r.Tree(src))
	return template.HTML(b.String()) //nolint:gosec // every byte is escaped or a fixed element
}

func writeHTML(b *strings.Builder, nodes []mdNode) {
	for _, n := range nodes {
		switch n.Tag {
		case apigen.Text:
			b.WriteString(html.EscapeString(n.Text))
		case apigen.Image:
			b.WriteString("[image: " + html.EscapeString(n.Text) + "]")
		case apigen.Hr, apigen.Br:
			b.WriteString("<" + string(n.Tag) + ">")
		case apigen.A:
			b.WriteString(`<a href="` + html.EscapeString(n.Href) + `" rel="noopener noreferrer nofollow">`)
			writeHTML(b, n.Children)
			b.WriteString("</a>")
		case apigen.Code:
			if n.Text != "" || len(n.Children) == 0 {
				b.WriteString("<code>" + html.EscapeString(n.Text) + "</code>")
				continue
			}
			fallthrough
		default:
			switch n.Tag {
			case apigen.P, apigen.H3, apigen.H4, apigen.H5, apigen.Ul, apigen.Ol, apigen.Li, apigen.Blockquote, apigen.Pre, apigen.Code, apigen.Em, apigen.Strong:
				b.WriteString("<" + string(n.Tag) + ">")
				writeHTML(b, n.Children)
				b.WriteString("</" + string(n.Tag) + ">")
			default:
				writeHTML(b, n.Children)
			}
		}
	}
}
