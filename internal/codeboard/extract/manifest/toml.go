package manifest

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A small, tolerant TOML reader for Cargo.toml and Cargo.lock: it keeps
// each value's line, which a TOML library does not give, and flattens the
// document into entries by full key path. Inline tables are flattened
// too; the elements of an array of tables are numbered "#0", "#1", ...
// Values other than strings and arrays of strings keep their raw text.
// Malformed input stops reading where it breaks.

// entry is one value, or a table header (table true).
type entry struct {
	path  []string
	str   string   // string value, or raw text of another scalar
	arr   []string // string elements of an array value
	isArr bool
	table bool
	line  int
}

type tomlReader struct {
	s       string
	i, line int
	out     []entry
	counts  map[string]int // array-of-tables path -> elements so far
}

func parseTOML(b []byte) []entry {
	r := &tomlReader{s: string(b), line: 1, counts: map[string]int{}}
	r.document()
	return r.out
}

func (r *tomlReader) peek() byte {
	if r.i < len(r.s) {
		return r.s[r.i]
	}
	return 0
}

// skip passes spaces and tabs, and with nl newlines and comments.
func (r *tomlReader) skip(nl bool) {
	for r.i < len(r.s) {
		switch c := r.s[r.i]; {
		case c == ' ' || c == '\t' || c == '\r':
			r.i++
		case c == '#':
			for r.i < len(r.s) && r.s[r.i] != '\n' {
				r.i++
			}
		case c == '\n' && nl:
			r.i++
			r.line++
		default:
			return
		}
	}
}

func (r *tomlReader) restOfLine() {
	for r.i < len(r.s) && r.s[r.i] != '\n' {
		r.i++
	}
}

func (r *tomlReader) document() {
	var table []string
	for {
		r.skip(true)
		if r.i >= len(r.s) {
			return
		}
		line := r.line
		if r.peek() == '[' {
			arr := strings.HasPrefix(r.s[r.i:], "[[")
			if arr {
				r.i += 2
			} else {
				r.i++
			}
			key, ok := r.key()
			if !ok {
				return
			}
			r.skip(false)
			if arr {
				if !strings.HasPrefix(r.s[r.i:], "]]") {
					return
				}
				r.i += 2
				k := strings.Join(key, "\x00")
				n := r.counts[k]
				r.counts[k] = n + 1
				table = append(key, "#"+strconv.Itoa(n))
			} else {
				if r.peek() != ']' {
					return
				}
				r.i++
				table = key
			}
			r.out = append(r.out, entry{path: clone(table), table: true, line: line})
			r.restOfLine()
			continue
		}
		key, ok := r.key()
		if !ok {
			return
		}
		r.skip(false)
		if r.peek() != '=' {
			return
		}
		r.i++
		r.skip(false)
		if !r.value(append(clone(table), key...), line) {
			return
		}
		r.restOfLine()
	}
}

func clone(p []string) []string { return append([]string(nil), p...) }

// key reads a dotted key.
func (r *tomlReader) key() ([]string, bool) {
	var out []string
	for {
		r.skip(false)
		switch r.peek() {
		case '"', '\'':
			s, ok := r.str()
			if !ok {
				return nil, false
			}
			out = append(out, s)
		default:
			j := r.i
			for r.i < len(r.s) && isBare(r.s[r.i]) {
				r.i++
			}
			if j == r.i {
				return nil, false
			}
			out = append(out, r.s[j:r.i])
		}
		r.skip(false)
		if r.peek() != '.' {
			return out, true
		}
		r.i++
	}
}

func isBare(c byte) bool {
	return c == '_' || c == '-' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// value reads the value at path, emitting its entries.
func (r *tomlReader) value(path []string, line int) bool {
	switch c := r.peek(); c {
	case '"', '\'':
		s, ok := r.str()
		if ok {
			r.out = append(r.out, entry{path: path, str: s, line: line})
		}
		return ok
	case '[':
		r.i++
		e := entry{path: path, isArr: true, line: line}
		for {
			r.skip(true)
			switch r.peek() {
			case 0:
				return false
			case ']':
				r.i++
				r.out = append(r.out, e)
				return true
			case ',':
				r.i++
				continue
			case '"', '\'':
				s, ok := r.str()
				if !ok {
					return false
				}
				e.arr = append(e.arr, s)
			case '[', '{':
				// Nested arrays and inline tables in arrays: read and drop.
				start := len(r.out)
				if !r.value(nil, r.line) {
					return false
				}
				r.out = r.out[:start]
			default:
				r.bare()
			}
		}
	case '{':
		r.i++
		start := len(r.out)
		for {
			r.skip(true)
			switch r.peek() {
			case 0:
				return false
			case '}':
				r.i++
				if len(r.out) == start {
					r.out = append(r.out, entry{path: path, table: true, line: line})
				}
				return true
			case ',':
				r.i++
				continue
			}
			kl := r.line
			key, ok := r.key()
			if !ok {
				return false
			}
			r.skip(false)
			if r.peek() != '=' {
				return false
			}
			r.i++
			r.skip(false)
			var p []string
			if path != nil {
				p = append(clone(path), key...)
			}
			if !r.value(p, kl) {
				return false
			}
		}
	default:
		s := r.bare()
		if s == "" {
			return false
		}
		r.out = append(r.out, entry{path: path, str: s, line: line})
		return true
	}
}

// bare reads a number, boolean or date up to a delimiter.
func (r *tomlReader) bare() string {
	j := r.i
	for r.i < len(r.s) {
		c := r.s[r.i]
		if c == ',' || c == ']' || c == '}' || c == '\n' || c == '#' {
			break
		}
		r.i++
	}
	if r.i == j && r.i < len(r.s) {
		r.i++ // never stall on an unexpected byte
	}
	return strings.TrimSpace(r.s[j:r.i])
}

// str reads a basic, literal or multi-line string.
func (r *tomlReader) str() (string, bool) {
	q := r.s[r.i]
	multi := strings.HasPrefix(r.s[r.i:], strings.Repeat(string(q), 3))
	if multi {
		r.i += 3
		end := strings.Index(r.s[r.i:], strings.Repeat(string(q), 3))
		if end < 0 {
			return "", false
		}
		s := r.s[r.i : r.i+end]
		r.line += strings.Count(s, "\n")
		r.i += end + 3
		// A newline right after the opening quotes is not part of it.
		s = strings.TrimPrefix(strings.TrimPrefix(s, "\r"), "\n")
		for r.i < len(r.s) && r.s[r.i] == q { // """a"""" ends with quotes
			r.i++
		}
		return s, true
	}
	r.i++
	var b strings.Builder
	for r.i < len(r.s) {
		c := r.s[r.i]
		switch {
		case c == '\n':
			return "", false
		case c == q:
			r.i++
			return b.String(), true
		case c == '\\' && q == '"' && r.i+1 < len(r.s):
			r.i++
			switch e := r.s[r.i]; e {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'u', 'U':
				n := 4
				if e == 'U' {
					n = 8
				}
				if r.i+n < len(r.s) {
					// Past unicode.MaxRune is not a code point: U+FFFD, as
					// WriteRune writes for any invalid rune.
					if v, err := strconv.ParseUint(r.s[r.i+1:r.i+1+n], 16, 32); err == nil && v <= unicode.MaxRune {
						b.WriteRune(rune(v))
					} else if err == nil {
						b.WriteRune(utf8.RuneError)
					}
					r.i += n
				}
			default:
				b.WriteByte(e)
			}
			r.i++
		default:
			b.WriteByte(c)
			r.i++
		}
	}
	return "", false
}
