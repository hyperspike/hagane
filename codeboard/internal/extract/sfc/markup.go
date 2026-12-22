package sfc

import (
	"bytes"
	"slices"
	"strings"
)

// Svelte components (.svelte) and Astro components (.astro) have no
// <template> block: their markup is the file itself, around <script> and
// <style> elements (and, in Astro, after a frontmatter script between ---
// fences). Their {...} expressions are JavaScript; Astro's may hold
// markup again, as JSX does. ScanMarkup finds the elements, tags,
// attributes and expressions the extractors need, so each can build its
// own view of the file at the file's positions.

// Dialect selects a component format's markup rules.
type Dialect int

const (
	// Svelte: {...} also counts inside quoted attribute values, and
	// expressions never hold markup.
	Svelte Dialect = iota + 1
	// Astro: quoted attribute values are literal, and expressions may
	// hold markup (JSX), which may hold expressions again.
	Astro
)

// Expr is a {...} expression: src[Open] is '{' and src[Close] is '}'.
type Expr struct {
	Open, Close int
	// Attr is the attribute the expression is the value of, or is inside
	// the quoted value of (Svelte); "" for text, spreads and shorthands.
	Attr string
	// InTag: inside a start tag (an attribute value, spread or
	// shorthand). Quoted: inside a quoted attribute value.
	InTag, Quoted bool
	// Depth counts the expressions around this one (Astro markup inside
	// an expression).
	Depth int
}

// Tag is a start or end tag: src[Open] is '<' and src[End-1] is '>'.
type Tag struct {
	Open, End            int
	Name                 string // as written; "" for an Astro fragment (<>)
	Closing, SelfClosing bool
	Depth                int // expressions around the tag
}

// Attr is an attribute name, as written, at src[Start:Start+len(Name)].
type Attr struct {
	Name  string
	Start int
	Depth int
}

// Markup is what ScanMarkup finds, each list in source order.
type Markup struct {
	// Blocks are <script> and <style> elements, wherever they are.
	Blocks []Block
	Exprs  []Expr
	Tags   []Tag
	Attrs  []Attr
}

// ScanMarkup scans a component's markup from offset from to the end. It
// never fails: what it cannot read is text.
func ScanMarkup(src []byte, from int, d Dialect) Markup {
	s := &scanner{src: src, d: d}
	s.markup(from, len(src), 0)
	slices.SortFunc(s.m.Exprs, func(a, b Expr) int { return a.Open - b.Open })
	return s.m
}

// Frontmatter finds an Astro component's frontmatter: a first line "---"
// (after blank lines) up to the next line "---". Start and End bound the
// script; Open and Close the fences. ok is false when there is none.
func Frontmatter(src []byte) (b Block, ok bool) {
	i := 0
	for i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
		i++
	}
	if !bytes.HasPrefix(src[i:], []byte("---")) {
		return Block{}, false
	}
	open := i
	nl := bytes.IndexByte(src[i:], '\n')
	if nl < 0 || strings.TrimSpace(string(src[i+3:i+nl])) != "" {
		return Block{}, false
	}
	start := i + nl + 1
	for j := start; j < len(src); {
		e := bytes.IndexByte(src[j:], '\n')
		line := src[j:]
		if e >= 0 {
			line = src[j : j+e]
		}
		if t := strings.TrimRight(string(line), " \t\r"); t == "---" {
			close := len(src)
			if e >= 0 {
				close = j + e + 1
			}
			return Block{Tag: "frontmatter", Attrs: map[string]string{}, Open: open, Start: start, End: j, Close: close}, true
		}
		if e < 0 {
			break
		}
		j += e + 1
	}
	// Unclosed: the whole file is script.
	return Block{Tag: "frontmatter", Attrs: map[string]string{}, Open: open, Start: start, End: len(src), Close: len(src)}, true
}

type scanner struct {
	src []byte
	d   Dialect
	m   Markup
}

// markup scans text and elements from i to end.
func (s *scanner) markup(i, end, depth int) {
	for i < end {
		switch s.src[i] {
		case '<':
			i = s.angle(i, end, depth, nil)
		case '{':
			i = s.expr(i, end, depth, "", false, false)
		default:
			i++
		}
	}
}

// angle handles a '<' in markup: a comment, a tag, or text. level, when
// set, counts open elements (JSX inside an Astro expression).
func (s *scanner) angle(i, end, depth int, level *int) int {
	src := s.src
	if bytes.HasPrefix(src[i:end], []byte("<!--")) {
		if e := bytes.Index(src[i+4:end], []byte("-->")); e >= 0 {
			return i + 4 + e + 3
		}
		return end
	}
	if !isTagStart(src, i, end) {
		return i + 1
	}
	t, next := s.tag(i, end, depth)
	name := strings.ToLower(t.Name)
	if !t.Closing && !t.SelfClosing && (name == "script" || name == "style") {
		_, attrs, after, _ := openTag(src, i)
		if after == 0 {
			after = next
		}
		b := Block{Tag: name, Attrs: attrs, Open: i, Start: after}
		b.End, b.Close = closeTag(src[:end], after, name)
		s.m.Blocks = append(s.m.Blocks, b)
		return b.Close
	}
	if level != nil {
		switch {
		case t.Closing:
			*level--
		case !t.SelfClosing && !voidElements[name]:
			*level++
		}
	}
	return next
}

// isTagStart reports whether src[i] ('<') starts a tag: a letter, "/"
// and a letter, or an Astro fragment ("<>", "</>").
func isTagStart(src []byte, i, end int) bool {
	j := i + 1
	if j < end && src[j] == '/' {
		j++
	}
	return j < end && (isAlpha(src[j]) || src[j] == '>')
}

var voidElements = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true,
	"img": true, "input": true, "link": true, "meta": true, "param": true, "source": true, "track": true, "wbr": true,
	"!doctype": true}

// tag reads the tag at src[i] ('<') and returns the offset after it.
func (s *scanner) tag(i, end, depth int) (Tag, int) {
	src := s.src
	t := Tag{Open: i, Depth: depth}
	j := i + 1
	if src[j] == '/' {
		t.Closing = true
		j++
	}
	n := j
	for j < end && (isAlnum(src[j]) || strings.IndexByte("-_:.", src[j]) >= 0) {
		j++
	}
	t.Name = string(src[n:j])
	attr := ""     // the last attribute name
	value := false // after "name="
	for j < end {
		c := src[j]
		switch c {
		case '>':
			t.End = j + 1
			t.SelfClosing = j > i && src[j-1] == '/'
			s.m.Tags = append(s.m.Tags, t)
			return t, j + 1
		case '"', '\'':
			e := bytes.IndexByte(src[j+1:end], c)
			stop := end
			if e >= 0 {
				stop = j + 1 + e
			}
			if s.d == Svelte {
				for k := j + 1; k < stop; {
					if src[k] == '{' {
						k = s.expr(k, stop, depth, attr, true, true)
					} else {
						k++
					}
				}
			}
			j = min(stop+1, end)
			value = false
		case '{':
			name := ""
			if value {
				name = attr
			}
			j = s.expr(j, end, depth, name, true, false)
			value = false
		case '=':
			value = true
			j++
		case ' ', '\t', '\n', '\r', '/':
			j++
		default:
			k := j
			for k < end && strings.IndexByte(" \t\r\n=>\"'{/", src[k]) < 0 {
				k++
			}
			if !value {
				attr = string(src[j:k])
				s.m.Attrs = append(s.m.Attrs, Attr{Name: attr, Start: j, Depth: depth})
			}
			value = false
			j = max(k, j+1)
		}
	}
	t.End = end
	s.m.Tags = append(s.m.Tags, t)
	return t, end
}

// expr reads the expression whose '{' is at src[i], records it and
// returns the offset after its '}' (end when unclosed, unrecorded).
func (s *scanner) expr(i, end, depth int, attr string, inTag, quoted bool) int {
	c := s.js(i+1, end, depth+1)
	if c >= end {
		return end
	}
	s.m.Exprs = append(s.m.Exprs, Expr{Open: i, Close: c, Attr: attr, InTag: inTag, Quoted: quoted, Depth: depth})
	return c + 1
}

// js scans JavaScript from i to the '}' that closes it, skipping strings,
// template literals, comments and nested brackets, and returns that '}”s
// offset, or end. In Astro, markup inside the expression (JSX) is scanned
// as markup at the given depth.
func (s *scanner) js(i, end, depth int) int {
	src := s.src
	start := i
	level := 0
	for i < end {
		switch c := src[i]; c {
		case '\'', '"':
			// A string ends on its line; a lone quote (an apostrophe in
			// text) is just a character.
			k := i + 1
			for k < end && src[k] != c && src[k] != '\n' {
				if src[k] == '\\' {
					k++
				}
				k++
			}
			if k < end && src[k] == c {
				i = k + 1
			} else {
				i++
			}
		case '`':
			i = s.template(i+1, end, depth)
		case '/':
			switch {
			case i+1 < end && src[i+1] == '/':
				if e := bytes.IndexByte(src[i:end], '\n'); e >= 0 {
					i += e
				} else {
					i = end
				}
			case i+1 < end && src[i+1] == '*':
				if e := bytes.Index(src[i+2:end], []byte("*/")); e >= 0 {
					i += 2 + e + 2
				} else {
					i = end
				}
			default:
				i++
			}
		case '{', '(', '[':
			level++
			i++
		case ')', ']':
			level--
			i++
		case '}':
			if level == 0 {
				return i
			}
			level--
			i++
		case '<':
			if s.d == Astro && isTagStart(src, i, end) && jsxContext(src, start, i) {
				i = s.element(i, end, depth)
			} else {
				i++
			}
		default:
			i++
		}
	}
	return end
}

// template skips a template literal from just after its opening '`',
// with its ${} substitutions, and returns the offset after its closing
// '`'.
func (s *scanner) template(i, end, depth int) int {
	src := s.src
	for i < end {
		switch src[i] {
		case '\\':
			i += 2
		case '`':
			return i + 1
		case '$':
			if i+1 < end && src[i+1] == '{' {
				i = s.js(i+2, end, depth) + 1
			} else {
				i++
			}
		default:
			i++
		}
	}
	return end
}

// element scans one JSX element, from its tag at src[i], with its
// children, and returns the offset after it.
func (s *scanner) element(i, end, depth int) int {
	level := 0
	for i < end {
		switch s.src[i] {
		case '<':
			i = s.angle(i, end, depth, &level)
			if level <= 0 {
				return i
			}
		case '{':
			i = s.expr(i, end, depth, "", false, false)
		case '}':
			return i // malformed: the expression ends here
		default:
			i++
		}
	}
	return end
}

// jsxContext reports whether a '<' at src[i] in an expression starting at
// start begins JSX rather than a comparison: it follows an operator, an
// opening bracket, an arrow, "return", or nothing.
func jsxContext(src []byte, start, i int) bool {
	j := i - 1
	for j >= start && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
		j--
	}
	if j < start {
		return true
	}
	if strings.IndexByte("(,=:?&|{[!;>", src[j]) >= 0 {
		return true
	}
	return bytes.HasSuffix(src[start:j+1], []byte("return"))
}

// LineIndex maps byte offsets of src to 1-based line numbers.
type LineIndex []int

// Lines indexes src's line starts.
func Lines(src []byte) LineIndex {
	idx := LineIndex{0}
	for i, b := range src {
		if b == '\n' {
			idx = append(idx, i+1)
		}
	}
	return idx
}

// Line is the 1-based line of offset off.
func (x LineIndex) Line(off int) int {
	n, _ := slices.BinarySearch(x, off+1)
	return n
}

// IsScript reports whether a <script> block holds JavaScript or
// TypeScript the component runs: no src, and no type, or a script type
// (not JSON, templates or other data).
func (b Block) IsScript() bool {
	if b.Tag != "script" && b.Tag != "frontmatter" {
		return false
	}
	if b.Has("src") {
		return false
	}
	switch strings.ToLower(b.Attrs["type"]) {
	case "", "module", "text/javascript", "application/javascript", "text/typescript", "ts", "typescript":
		return true
	}
	return false
}
