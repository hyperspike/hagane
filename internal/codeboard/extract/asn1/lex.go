package asn1

import (
	"strings"
	"unicode/utf8"
)

type tokKind uint8

const (
	tNone   tokKind = iota // the zero token, past either end
	tIdent                 // references and reserved words
	tField                 // &field
	tNumber                // 42
	tString                // "text", possibly multi-line
	tBits                  // '0101'B, '0F'H
	tPunct                 // ::= ... .. [[ ]] and single characters
)

type token struct {
	kind tokKind
	text string
	line int
	// space is whether whitespace or a comment precedes the token, for
	// rendering signatures as written.
	space bool
}

// comment is a `--` or `/* */` comment, with its text stripped of
// delimiters. own is whether no token precedes it on its first line.
type comment struct {
	line, endLine int
	text          string
	own           bool
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }

// isIdentByte accepts underscores too: X.680 does not, but the Linux
// kernel's and libtasn1's dialects use them.
func isIdentByte(c byte) bool { return isLetter(c) || isDigit(c) || c == '_' }

// lex splits ASN.1 module notation into tokens and comments. It never
// fails: unknown bytes are skipped, unterminated strings and comments run
// to the end of the input.
func lex(src []byte) ([]token, []comment) {
	var (
		toks     []token
		comments []comment
		line     = 1
		tokLine  = 0 // line of the last token
		space    = true
	)
	n := len(src)
	add := func(kind tokKind, text string, at int) {
		toks = append(toks, token{kind: kind, text: text, line: at, space: space})
		tokLine, space = at, false
	}
	addComment := func(start, end int, text string) {
		comments = append(comments, comment{line: start, endLine: end, text: text, own: tokLine != start})
		space = true
	}
	for i := 0; i < n; {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
			space = true
		case c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v':
			i++
			space = true
		case c == '-' && i+1 < n && src[i+1] == '-':
			// A `--` comment ends at the next `--` or the end of the line.
			j := i + 2
			for j < n && src[j] != '\n' && (src[j] != '-' || j+1 >= n || src[j+1] != '-') {
				j++
			}
			addComment(line, line, string(src[i+2:j]))
			if j < n && src[j] == '-' {
				j += 2
			}
			i = j
		case c == '/' && i+1 < n && src[i+1] == '*':
			start, depth, j := line, 1, i+2
			for j < n && depth > 0 {
				switch {
				case src[j] == '/' && j+1 < n && src[j+1] == '*':
					depth++
					j += 2
				case src[j] == '*' && j+1 < n && src[j+1] == '/':
					depth--
					j += 2
				default:
					if src[j] == '\n' {
						line++
					}
					j++
				}
			}
			end := j
			if depth == 0 {
				end -= 2
			}
			addComment(start, line, string(src[i+2:max(end, i+2)]))
			i = j
		case isLetter(c):
			j := i + 1
			for j < n {
				if isIdentByte(src[j]) {
					j++
					continue
				}
				// A hyphen joins an identifier unless it starts a comment
				// or ends the identifier.
				if src[j] == '-' && j+1 < n && isIdentByte(src[j+1]) {
					j++
					continue
				}
				break
			}
			add(tIdent, string(src[i:j]), line)
			i = j
		case isDigit(c):
			j := i + 1
			for j < n && isDigit(src[j]) {
				j++
			}
			add(tNumber, string(src[i:j]), line)
			i = j
		case c == '&' && i+1 < n && isLetter(src[i+1]):
			j := i + 2
			for j < n && (isIdentByte(src[j]) || src[j] == '-' && j+1 < n && isIdentByte(src[j+1])) {
				j++
			}
			add(tField, string(src[i:j]), line)
			i = j
		case c == '"':
			start, j := line, i+1
			for j < n {
				if src[j] == '"' {
					if j+1 < n && src[j+1] == '"' {
						j += 2
						continue
					}
					break
				}
				if src[j] == '\n' {
					line++
				}
				j++
			}
			add(tString, strings.ToValidUTF8(string(src[i:min(j+1, n)]), ""), start)
			i = j + 1
		case c == '\'':
			// bstring or hstring: '...'B or '...'H, possibly spanning lines.
			j := i + 1
			for j < n && src[j] != '\'' {
				j++
			}
			if j >= n {
				add(tPunct, "'", line)
				i++
				break
			}
			start := line
			line += strings.Count(string(src[i:j]), "\n")
			j++
			if j < n && strings.IndexByte("BHbh", src[j]) >= 0 {
				j++
			}
			add(tBits, strings.ToValidUTF8(string(src[i:j]), ""), start)
			i = j
		case c == ':' && i+2 < n && src[i+1] == ':' && src[i+2] == '=':
			add(tPunct, "::=", line)
			i += 3
		case c == '.' && i+1 < n && src[i+1] == '.':
			if i+2 < n && src[i+2] == '.' {
				add(tPunct, "...", line)
				i += 3
			} else {
				add(tPunct, "..", line)
				i += 2
			}
		case (c == '[' || c == ']') && i+1 < n && src[i+1] == c:
			add(tPunct, string(src[i:i+2]), line)
			i += 2
		case c < utf8.RuneSelf && c > ' ' && c != 0x7f:
			add(tPunct, string(c), line)
			i++
		default:
			// Other bytes (non-ASCII, control) are not notation.
			_, size := utf8.DecodeRune(src[i:])
			i += max(size, 1)
			space = true
		}
	}
	return toks, comments
}
