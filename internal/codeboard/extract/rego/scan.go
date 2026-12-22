package rego

import (
	"strings"
)

// token kinds.
const (
	tIdent  = 'i'
	tString = 's'
	tNumber = 'n'
	tPunct  = 'p'
	tEOF    = 0
)

type token struct {
	kind byte
	s    string
	line int
	nl   bool // first token on its line
}

// comment is a # comment, by line.
type comment struct {
	line int
	text string
	own  bool // alone on its line
}

// scan tokenizes Rego; comments are returned apart.
func scan(src string, base int) ([]token, []comment) {
	var (
		toks []token
		coms []comment
		line = base + 1
		nl   = true
	)
	i := 0
	for i < len(src) {
		c := src[i]
		switch c {
		case '\n':
			line++
			nl = true
			i++
			continue
		case ' ', '\t', '\r':
			i++
			continue
		case '#':
			j := strings.IndexByte(src[i:], '\n')
			if j < 0 {
				j = len(src) - i
			}
			text := strings.TrimRight(src[i+1:i+j], " \t\r")
			coms = append(coms, comment{line: line, text: strings.TrimPrefix(text, " "), own: nl})
			i += j
			continue
		}
		t := token{line: line, nl: nl}
		nl = false
		switch {
		case c == '"':
			j := i + 1
			for j < len(src) && src[j] != '"' && src[j] != '\n' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			t.kind, t.s = tString, unquote(src[i+1:min(j, len(src))])
			i = min(j+1, len(src))
		case c == '`':
			j := strings.IndexByte(src[i+1:], '`')
			if j < 0 {
				j = len(src) - i - 1
			}
			t.kind, t.s = tString, src[i+1:i+1+j]
			line += strings.Count(t.s, "\n")
			i += j + 2
		case isIdentStart(c):
			j := i
			for j < len(src) && isIdent(src[j]) {
				j++
			}
			t.kind, t.s = tIdent, src[i:j]
			i = j
		case c >= '0' && c <= '9':
			j := i
			for j < len(src) && (isIdent(src[j]) || src[j] == '.') {
				j++
			}
			t.kind, t.s = tNumber, src[i:j]
			i = j
		default:
			t.kind = tPunct
			if i+1 < len(src) && strings.Contains(":=,==,!=,<=,>=", src[i:i+2]) && src[i+1] == '=' {
				t.s = src[i : i+2]
				i += 2
			} else {
				t.s = string(c)
				i++
			}
		}
		toks = append(toks, t)
	}
	toks = append(toks, token{kind: tEOF, line: line, nl: true})
	return toks, coms
}

func unquote(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isIdent(c byte) bool { return isIdentStart(c) || c >= '0' && c <= '9' }
