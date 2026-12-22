package cedar

import "strings"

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
}

type comment struct {
	line int
	text string
}

// scan tokenizes Cedar policies and schemas; // comments are returned
// apart. "::" is one token.
func scan(src string) ([]token, []comment) {
	var (
		toks []token
		coms []comment
		line = 1
	)
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
			continue
		case c == ' ' || c == '\t' || c == '\r':
			i++
			continue
		case strings.HasPrefix(src[i:], "//"):
			j := strings.IndexByte(src[i:], '\n')
			if j < 0 {
				j = len(src) - i
			}
			coms = append(coms, comment{line: line, text: strings.TrimSpace(src[i+2 : i+j])})
			i += j
			continue
		case strings.HasPrefix(src[i:], "/*"):
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				j = len(src) - i - 2
			}
			line += strings.Count(src[i:i+2+j], "\n")
			i += j + 4
			continue
		}
		t := token{line: line}
		switch {
		case c == '"':
			j := i + 1
			var b strings.Builder
			for j < len(src) && src[j] != '"' {
				if src[j] == '\\' && j+1 < len(src) {
					j++
				}
				if src[j] == '\n' {
					line++
				}
				b.WriteByte(src[j])
				j++
			}
			t.kind, t.s = tString, b.String()
			i = min(j+1, len(src))
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			j := i
			for j < len(src) && (src[j] == '_' || src[j] >= 'a' && src[j] <= 'z' || src[j] >= 'A' && src[j] <= 'Z' ||
				src[j] >= '0' && src[j] <= '9') {
				j++
			}
			t.kind, t.s = tIdent, src[i:j]
			i = j
		case c >= '0' && c <= '9':
			j := i
			for j < len(src) && src[j] >= '0' && src[j] <= '9' {
				j++
			}
			t.kind, t.s = tNumber, src[i:j]
			i = j
		default:
			t.kind = tPunct
			if two := src[i:min(i+2, len(src))]; two == "::" || two == "==" || two == "!=" || two == "<=" || two == ">=" ||
				two == "&&" || two == "||" {
				t.s = two
				i += 2
			} else {
				t.s = string(c)
				i++
			}
		}
		toks = append(toks, t)
	}
	return append(toks, token{kind: tEOF, line: line}), coms
}

// path reads Ident(::Ident)* at i; it stops before "::" followed by a
// string (an entity UID's id). n is the tokens read.
func path(toks []token, i int) (p string, n int) {
	if i >= len(toks) || toks[i].kind != tIdent {
		return "", 0
	}
	parts := []string{toks[i].s}
	n = 1
	for i+n+1 < len(toks) && toks[i+n].s == "::" && toks[i+n+1].kind == tIdent {
		parts = append(parts, toks[i+n+1].s)
		n += 2
	}
	return strings.Join(parts, "::"), n
}

// uid reads Path::"id" at i.
func uid(toks []token, i int) (typ, id string, n int, ok bool) {
	p, n := path(toks, i)
	if n == 0 || i+n+1 >= len(toks) || toks[i+n].s != "::" || toks[i+n+1].kind != tString {
		return "", "", 0, false
	}
	return p, toks[i+n+1].s, n + 2, true
}

// isAction reports an action entity type: Action or NS::Action.
func isAction(typ string) bool { return typ == "Action" || strings.HasSuffix(typ, "::Action") }

// actionName is an action's qualified name: NS::Action::"id".
func actionName(typ, id string) string { return typ + `::"` + id + `"` }
