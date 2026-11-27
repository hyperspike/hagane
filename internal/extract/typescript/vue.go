package typescript

import (
	"bytes"
	"path"
	"regexp"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract/resolve"
	ts "vouchersecurity.com/codeboard/internal/extract/treesitter"
)

// Vue single-file components (.vue). A component is split into its
// top-level blocks, as Vue's own compiler does. The <script> and
// <script setup> blocks are parsed by this extractor's TypeScript rules in
// place: everything else in the file is blanked to spaces before parsing,
// so lines and byte offsets match the .vue file. The <template> block is
// scanned for the components it uses. <style> blocks are not extracted yet
// (see docs/decisions/extraction-coverage.md, Vite front ends).

func isVue(name string) bool { return path.Ext(name) == ".vue" }

// sfc is a component's blocks.
type sfc struct {
	scripts  []sfcBlock
	template *sfcBlock
	// ts: some script block has lang="ts" (the TypeScript grammar);
	// otherwise the TSX grammar, which also parses JavaScript and JSX.
	ts bool
}

// sfcBlock is a top-level block's content: src[start:end].
type sfcBlock struct {
	tag        string
	lang       string
	setup      bool
	start, end int
}

// parseSFC finds a component's top-level blocks. It never fails: text it
// cannot read as a block is skipped.
func parseSFC(src []byte) sfc {
	var c sfc
	for i := 0; i < len(src); {
		lt := bytes.IndexByte(src[i:], '<')
		if lt < 0 {
			break
		}
		i += lt
		if bytes.HasPrefix(src[i:], []byte("<!--")) {
			i = skipComment(src, i)
			continue
		}
		name, attrs, end, selfClosing := openTag(src, i)
		if name == "" {
			i++
			continue
		}
		b := sfcBlock{tag: name, lang: attrs["lang"], start: end}
		_, b.setup = attrs["setup"]
		if selfClosing {
			i = end
			continue
		}
		if name == "template" {
			b.end, i = templateEnd(src, end)
		} else {
			b.end, i = closeTag(src, end, name)
		}
		switch name {
		case "script":
			c.scripts = append(c.scripts, b)
			c.ts = c.ts || b.lang == "ts"
		case "template":
			if c.template == nil && (b.lang == "" || b.lang == "html") {
				c.template = &b
			}
		}
	}
	return c
}

// skipComment returns the offset after the HTML comment at i.
func skipComment(src []byte, i int) int {
	if e := bytes.Index(src[i+4:], []byte("-->")); e >= 0 {
		return i + 4 + e + 3
	}
	return len(src)
}

// openTag reads a start tag at src[i] ('<'): its lowercased name, its
// attributes, the offset after '>', and whether it ends with "/>". name is
// empty when src[i:] is not a start tag.
func openTag(src []byte, i int) (name string, attrs map[string]string, end int, selfClosing bool) {
	j := i + 1
	for j < len(src) && (isAlnum(src[j]) || src[j] == '-' || src[j] == '_' || src[j] == ':' || src[j] == '.') {
		j++
	}
	if j == i+1 || !isAlpha(src[i+1]) {
		return "", nil, 0, false
	}
	name = strings.ToLower(string(src[i+1 : j]))
	attrs = map[string]string{}
	for j < len(src) {
		switch src[j] {
		case '>':
			return name, attrs, j + 1, j > i && src[j-1] == '/'
		case ' ', '\t', '\n', '\r', '/':
			j++
		default:
			k := j
			for k < len(src) && !strings.ContainsRune(" \t\r\n/>=", rune(src[k])) {
				k++
			}
			key := strings.ToLower(string(src[j:k]))
			val := ""
			if k < len(src) && src[k] == '=' {
				k++
				if k < len(src) && (src[k] == '"' || src[k] == '\'') {
					q := src[k]
					e := bytes.IndexByte(src[k+1:], q)
					if e < 0 {
						return "", nil, 0, false
					}
					val = string(src[k+1 : k+1+e])
					k += e + 2
				} else {
					v := k
					for k < len(src) && !strings.ContainsRune(" \t\r\n>", rune(src[k])) {
						k++
					}
					val = string(src[v:k])
				}
			}
			if key != "" {
				attrs[key] = val
			}
			if k == j {
				k++
			}
			j = k
		}
	}
	return "", nil, 0, false
}

// closeTag finds "</name" from i (raw text: script, style, custom blocks).
// It returns the content's end and the offset after the closing tag.
func closeTag(src []byte, i int, name string) (contentEnd, next int) {
	needle := []byte("</" + name)
	lower := bytes.ToLower(src[i:])
	for off := 0; ; {
		e := bytes.Index(lower[off:], needle)
		if e < 0 {
			return len(src), len(src)
		}
		at := i + off + e
		after := at + len(needle)
		if after >= len(src) || !isAlnum(src[after]) && src[after] != '-' {
			if gt := bytes.IndexByte(src[after:], '>'); gt >= 0 {
				return at, after + gt + 1
			}
			return at, len(src)
		}
		off += e + len(needle)
	}
}

// templateEnd finds the </template> that closes a top-level template,
// counting nested <template> elements (slots, v-if groups).
func templateEnd(src []byte, i int) (contentEnd, next int) {
	depth := 1
	for j := i; j < len(src); {
		lt := bytes.IndexByte(src[j:], '<')
		if lt < 0 {
			break
		}
		j += lt
		switch {
		case bytes.HasPrefix(src[j:], []byte("<!--")):
			j = skipComment(src, j)
		case hasTagPrefix(src[j:], "</template"):
			depth--
			gt := bytes.IndexByte(src[j:], '>')
			next := len(src)
			if gt >= 0 {
				next = j + gt + 1
			}
			if depth == 0 {
				return j, next
			}
			j = next
		case hasTagPrefix(src[j:], "<template"):
			_, _, end, self := openTag(src, j)
			if end == 0 {
				j++
				continue
			}
			if !self {
				depth++
			}
			j = end
		default:
			j++
		}
	}
	return len(src), len(src)
}

func hasTagPrefix(b []byte, tag string) bool {
	if len(b) < len(tag) || !strings.EqualFold(string(b[:len(tag)]), tag) {
		return false
	}
	return len(b) == len(tag) || !isAlnum(b[len(tag)]) && b[len(tag)] != '-'
}

func isAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isAlnum(c byte) bool { return isAlpha(c) || c >= '0' && c <= '9' }

// scriptOnly blanks everything but the script blocks' contents, keeping
// newlines, so the result parses as one program at the file's positions.
func (c sfc) scriptOnly(src []byte) []byte {
	out := make([]byte, len(src))
	for i, b := range src {
		if b == '\n' {
			out[i] = '\n'
		} else {
			out[i] = ' '
		}
	}
	for _, s := range c.scripts {
		copy(out[s.start:s.end], src[s.start:s.end])
	}
	return out
}

// componentName is the name a component file registers under by
// convention: its base name, with kebab-case turned into PascalCase.
func componentName(rel string) string {
	return pascal(strings.TrimSuffix(path.Base(rel), ".vue"))
}

func pascal(s string) string {
	if !strings.ContainsAny(s, "-_") {
		if s == "" {
			return s
		}
		return strings.ToUpper(s[:1]) + s[1:]
	}
	var b strings.Builder
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' }) {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}

// templateTag matches start tags in a template.
var templateTag = regexp.MustCompile(`<([A-Za-z][A-Za-z0-9]*(?:[-.][A-Za-z0-9]+)*)`)

// builtinComponents are Vue's and vue-router's globally registered
// components, which are never local bindings.
var builtinComponents = map[string]bool{
	"Component": true, "Transition": true, "TransitionGroup": true, "KeepAlive": true,
	"Teleport": true, "Suspense": true, "Slot": true, "Template": true,
	"RouterView": true, "RouterLink": true,
}

// templateUses adds a use for each component a template uses: a
// PascalCase tag (<CartItem>), a kebab-case one (<cart-item>, as
// CartItem), or a dotted namespace tag (<Form.Input>). Plain HTML elements
// are lowercase without a dash, so they never match.
func (c sfc) templateUses(src []byte, d *resolve.Def) {
	t := c.template
	if t == nil {
		return
	}
	body := blankComments(src[t.start:t.end])
	line := 1 + bytes.Count(src[:t.start], []byte("\n"))
	last := 0
	for _, m := range templateTag.FindAllSubmatchIndex(body, -1) {
		name := string(body[m[2]:m[3]])
		var p []string
		switch {
		case strings.Contains(name, "."):
			p = strings.Split(name, ".")
		case strings.Contains(name, "-"):
			p = []string{pascal(name)}
		case isUpper(name[0]):
			p = []string{name}
		default:
			continue
		}
		if builtinComponents[p[0]] {
			continue
		}
		line += bytes.Count(body[last:m[0]], []byte("\n"))
		last = m[0]
		d.AddUse(resolve.Use{Path: p, Line: line})
	}
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

// blankComments replaces HTML comments with spaces, keeping newlines.
func blankComments(b []byte) []byte {
	out := bytes.Clone(b)
	for i := 0; ; {
		s := bytes.Index(out[i:], []byte("<!--"))
		if s < 0 {
			return out
		}
		s += i
		e := skipComment(out, s)
		for k := s; k < e; k++ {
			if out[k] != '\n' {
				out[k] = ' '
			}
		}
		i = e
	}
}

// vueGrammar picks the grammar for a component's scripts.
func (c sfc) grammar() *ts.Language {
	if c.ts {
		return ts.TypeScript
	}
	return ts.TSX
}
