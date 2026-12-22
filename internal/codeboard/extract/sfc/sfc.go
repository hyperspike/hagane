// Package sfc splits a Vue single-file component (.vue) into its top-level
// blocks, as Vue's own compiler does: <template>, <script>, <script setup>,
// <style> and custom blocks. Two extractors read components: TypeScript
// parses the scripts, and web parses the template and the styles. Each
// blanks the blocks it does not read (Blank), so positions stay the .vue
// file's.
package sfc

import (
	"bytes"
	"strings"
)

// Block is a top-level block. Its element is src[Open:Close] and its
// content src[Start:End]; a self-closing block has empty content.
type Block struct {
	// Tag is lowercased: "template", "script", "style" or a custom name.
	Tag                     string
	Attrs                   map[string]string
	Open, Start, End, Close int
}

// Lang is the block's lang attribute, lowercased ("" when unset).
func (b Block) Lang() string { return strings.ToLower(b.Attrs["lang"]) }

// Has reports whether the block has an attribute (setup, scoped, module).
func (b Block) Has(attr string) bool {
	_, ok := b.Attrs[attr]
	return ok
}

// Parse finds a component's top-level blocks. It never fails: text it
// cannot read as a block is skipped, and an unclosed block runs to the end.
func Parse(src []byte) []Block {
	var blocks []Block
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
		b := Block{Tag: name, Attrs: attrs, Open: i, Start: end, End: end, Close: end}
		if !selfClosing {
			if name == "template" {
				b.End, b.Close = templateEnd(src, end)
			} else {
				b.End, b.Close = closeTag(src, end, name)
			}
		}
		blocks = append(blocks, b)
		i = b.Close
	}
	return blocks
}

// Blank returns a copy of src with every byte outside keep replaced by a
// space, newlines kept, so the result has src's length and lines.
func Blank(src []byte, keep [][2]int) []byte {
	out := make([]byte, len(src))
	for i, b := range src {
		if b == '\n' {
			out[i] = '\n'
		} else {
			out[i] = ' '
		}
	}
	for _, r := range keep {
		copy(out[r[0]:r[1]], src[r[0]:r[1]])
	}
	return out
}

// skipComment returns the offset after the HTML comment at i.
func skipComment(src []byte, i int) int {
	if e := bytes.Index(src[i+4:], []byte("-->")); e >= 0 {
		return i + 4 + e + 3
	}
	return len(src)
}

// BlankComments replaces HTML comments with spaces, keeping newlines.
func BlankComments(b []byte) []byte {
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
			return name, attrs, j + 1, src[j-1] == '/'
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
			if _, seen := attrs[key]; key != "" && !seen {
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
