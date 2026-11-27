package jsondoc

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

// value is a parsed JSON value with the line it starts on.
type value struct {
	kind  byte // 'o' object, 'a' array, 's' string, 'n' number, 'b' bool, 'z' null
	str   string
	keys  []string // object keys, in order
	obj   map[string]*value
	arr   []*value
	line  int
	start int // byte offset
}

func (v *value) get(k string) *value {
	if v == nil || v.kind != 'o' {
		return nil
	}
	return v.obj[k]
}

func (v *value) text() (string, bool) {
	if v == nil || v.kind != 's' {
		return "", false
	}
	return v.str, true
}

// maxDepth bounds nesting, so hostile input cannot exhaust the stack.
const maxDepth = 256

var errSyntax = errors.New("invalid JSON")

// parser reads JSON, accepting the comments and trailing commas of JSONC
// (tsconfig.json, VS Code settings).
type parser struct {
	src  string
	i    int
	line int
}

func parseJSON(src string) (*value, error) {
	p := &parser{src: strings.TrimPrefix(src, "\ufeff"), line: 1}
	v, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.space()
	if p.i != len(p.src) {
		return nil, errSyntax
	}
	return v, nil
}

func (p *parser) space() {
	for p.i < len(p.src) {
		c := p.src[p.i]
		switch {
		case c == '\n':
			p.line++
			p.i++
		case c == ' ' || c == '\t' || c == '\r':
			p.i++
		case c == '/' && p.i+1 < len(p.src) && p.src[p.i+1] == '/':
			for p.i < len(p.src) && p.src[p.i] != '\n' {
				p.i++
			}
		case c == '/' && p.i+1 < len(p.src) && p.src[p.i+1] == '*':
			end := strings.Index(p.src[p.i+2:], "*/")
			if end < 0 {
				p.i = len(p.src)
				return
			}
			p.line += strings.Count(p.src[p.i:p.i+2+end], "\n")
			p.i += end + 4
		default:
			return
		}
	}
}

func (p *parser) value(depth int) (*value, error) {
	if depth > maxDepth {
		return nil, errSyntax
	}
	p.space()
	if p.i >= len(p.src) {
		return nil, errSyntax
	}
	v := &value{line: p.line, start: p.i}
	switch c := p.src[p.i]; {
	case c == '{':
		v.kind, v.obj = 'o', map[string]*value{}
		p.i++
		for {
			p.space()
			if p.i < len(p.src) && p.src[p.i] == '}' {
				p.i++
				return v, nil
			}
			k, err := p.string()
			if err != nil {
				return nil, err
			}
			p.space()
			if p.i >= len(p.src) || p.src[p.i] != ':' {
				return nil, errSyntax
			}
			p.i++
			x, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			if _, dup := v.obj[k]; !dup {
				v.keys = append(v.keys, k)
			}
			v.obj[k] = x
			p.space()
			if p.i < len(p.src) && p.src[p.i] == ',' {
				p.i++
				continue
			}
			if p.i < len(p.src) && p.src[p.i] == '}' {
				p.i++
				return v, nil
			}
			return nil, errSyntax
		}
	case c == '[':
		v.kind = 'a'
		p.i++
		for {
			p.space()
			if p.i < len(p.src) && p.src[p.i] == ']' {
				p.i++
				return v, nil
			}
			x, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			v.arr = append(v.arr, x)
			p.space()
			if p.i < len(p.src) && p.src[p.i] == ',' {
				p.i++
				continue
			}
			if p.i < len(p.src) && p.src[p.i] == ']' {
				p.i++
				return v, nil
			}
			return nil, errSyntax
		}
	case c == '"':
		s, err := p.string()
		if err != nil {
			return nil, err
		}
		v.kind, v.str = 's', s
		return v, nil
	case strings.HasPrefix(p.src[p.i:], "true"), strings.HasPrefix(p.src[p.i:], "false"):
		v.kind = 'b'
		if c == 't' {
			p.i += 4
		} else {
			p.i += 5
		}
		return v, nil
	case strings.HasPrefix(p.src[p.i:], "null"):
		v.kind = 'z'
		p.i += 4
		return v, nil
	default:
		j := p.i
		for j < len(p.src) && strings.IndexByte("+-0123456789.eE", p.src[j]) >= 0 {
			j++
		}
		if j == p.i {
			return nil, errSyntax
		}
		v.kind, v.str = 'n', p.src[p.i:j]
		p.i = j
		return v, nil
	}
}

func (p *parser) string() (string, error) {
	if p.i >= len(p.src) || p.src[p.i] != '"' {
		return "", errSyntax
	}
	j := p.i + 1
	esc := false
	for j < len(p.src) {
		c := p.src[j]
		if c == '\\' {
			esc = true
			j += 2
			continue
		}
		if c == '"' {
			break
		}
		if c == '\n' {
			return "", errSyntax
		}
		j++
	}
	if j >= len(p.src) {
		return "", errSyntax
	}
	raw := p.src[p.i+1 : j]
	p.i = j + 1
	if !esc {
		return raw, nil
	}
	s, err := strconv.Unquote(`"` + raw + `"`)
	if err != nil || !utf8.ValidString(s) {
		return raw, nil
	}
	return s, nil
}
