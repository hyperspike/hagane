package sql

import (
	"strings"
)

// tokKind classifies a lexical token.
type tokKind uint8

const (
	tIdent   tokKind = iota // identifier or keyword; quoted reports "..." or `...`
	tString                 // '...', E'...'; text is the decoded content
	tDollar                 // $tag$...$tag$; text is the raw content
	tNumber                 // numeric literal
	tParam                  // $1
	tOp                     // punctuation and operator characters, one each, except "::"
	tComment                // -- or /* */; text is the comment body
)

// token is one lexical token. Identifiers' text is normalised as
// PostgreSQL does: unquoted ones lower-cased (ASCII only), quoted ones kept
// as written.
type token struct {
	kind    tokKind
	quoted  bool
	text    string
	raw     string // source spelling, for signatures (not set for strings' bodies)
	line    int    // first line
	endLine int    // last line
}

// kw reports whether t is the unquoted keyword (or identifier) k, given in
// lower case.
func (t token) kw(k string) bool { return t.kind == tIdent && !t.quoted && t.text == k }

// op reports whether t is the punctuation o.
func (t token) op(o string) bool { return t.kind == tOp && t.text == o }

// isName reports whether t can be an object name: a quoted identifier, or
// an unquoted one that is not a reserved word.
func (t token) isName() bool {
	return t.kind == tIdent && (t.quoted || !reserved[t.text])
}

func isIdentStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c >= 0x80
}

func isIdentChar(c byte) bool { return isIdentStart(c) || c >= '0' && c <= '9' || c == '$' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// lower lower-cases ASCII letters only, as PostgreSQL folds unquoted
// identifiers in UTF-8 databases.
func lower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// lex splits src into tokens, comments included; line is the line src
// starts on. It never fails: unterminated strings, quoted identifiers and
// comments run to the end of the input.
//
// After a statement "COPY ... FROM stdin;" the data rows up to the "\."
// line are skipped, and psql meta-commands (a backslash at the start of a
// line) are dropped.
func lex(src string, line int) []token {
	var (
		out       []token
		lineStart = true // only blanks since the last newline
		// COPY ... FROM stdin detection for the current statement.
		first     string
		prevIdent string
		stdin     bool
	)
	countLines := func(s string) int { return strings.Count(s, "\n") }
	emit := func(t token) {
		out = append(out, t)
		lineStart = false
		if t.kind == tComment {
			return
		}
		if t.kind == tIdent && !t.quoted {
			if first == "" {
				first = t.text
			}
			if prevIdent == "from" && t.text == "stdin" {
				stdin = true
			}
			prevIdent = t.text
		} else {
			if first == "" {
				first = "-"
			}
			prevIdent = ""
		}
	}
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
			lineStart = true
			continue
		case c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v':
			i++
			continue
		case c == '\\' && lineStart:
			// psql meta-command: to the end of the line.
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		case c == '-' && i+1 < len(src) && src[i+1] == '-':
			j := strings.IndexByte(src[i:], '\n')
			if j < 0 {
				j = len(src) - i
			}
			emit(token{kind: tComment, text: strings.TrimRight(src[i+2:i+j], "\r"), line: line, endLine: line})
			i += j
			continue
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			j, depth := i+2, 1
			for j < len(src) && depth > 0 {
				switch {
				case src[j] == '/' && j+1 < len(src) && src[j+1] == '*':
					depth++
					j += 2
				case src[j] == '*' && j+1 < len(src) && src[j+1] == '/':
					depth--
					j += 2
				default:
					j++
				}
			}
			body := src[i+2 : j]
			if depth == 0 {
				body = src[i+2 : j-2]
			}
			n := countLines(src[i:j])
			emit(token{kind: tComment, text: body, line: line, endLine: line + n})
			line += n
			i = j
			continue
		case c == '\'':
			text, j := quoted(src, i, '\'', false)
			n := countLines(src[i:j])
			emit(token{kind: tString, text: text, raw: src[i:j], line: line, endLine: line + n})
			line += n
			i = j
			continue
		case (c == 'e' || c == 'E') && i+1 < len(src) && src[i+1] == '\'':
			text, j := quoted(src, i+1, '\'', true)
			n := countLines(src[i:j])
			emit(token{kind: tString, text: text, raw: src[i:j], line: line, endLine: line + n})
			line += n
			i = j
			continue
		case c == '"' || c == '`':
			text, j := quoted(src, i, c, false)
			n := countLines(src[i:j])
			emit(token{kind: tIdent, quoted: true, text: text, raw: src[i:j], line: line, endLine: line + n})
			line += n
			i = j
			continue
		case c == '$':
			j := i + 1
			if j < len(src) && isDigit(src[j]) {
				for j < len(src) && isDigit(src[j]) {
					j++
				}
				emit(token{kind: tParam, text: src[i:j], raw: src[i:j], line: line, endLine: line})
				i = j
				continue
			}
			for j < len(src) && isIdentChar(src[j]) && src[j] != '$' {
				j++
			}
			if j < len(src) && src[j] == '$' {
				tag := src[i : j+1]
				body := src[j+1:]
				end := strings.Index(body, tag)
				stop := len(src)
				if end >= 0 {
					stop = j + 1 + end + len(tag)
					body = body[:end]
				}
				n := countLines(src[i:stop])
				emit(token{kind: tDollar, text: body, line: line, endLine: line + n})
				line += n
				i = stop
				continue
			}
			emit(token{kind: tOp, text: "$", raw: "$", line: line, endLine: line})
			i++
			continue
		case isIdentStart(c):
			j := i + 1
			for j < len(src) && isIdentChar(src[j]) {
				j++
			}
			emit(token{kind: tIdent, text: lower(src[i:j]), raw: src[i:j], line: line, endLine: line})
			i = j
			continue
		case isDigit(c) || c == '.' && i+1 < len(src) && isDigit(src[i+1]):
			j := i + 1
			for j < len(src) && (isIdentChar(src[j]) || src[j] == '.' && (j+1 >= len(src) || src[j+1] != '.')) {
				j++
			}
			emit(token{kind: tNumber, text: src[i:j], raw: src[i:j], line: line, endLine: line})
			i = j
			continue
		case c == ':' && i+1 < len(src) && src[i+1] == ':':
			emit(token{kind: tOp, text: "::", raw: "::", line: line, endLine: line})
			i += 2
			continue
		case c < 0x20 || c == 0x7f:
			i++
			continue
		}
		emit(token{kind: tOp, text: src[i : i+1], raw: src[i : i+1], line: line, endLine: line})
		i++
		if c == ';' {
			if first == "copy" && stdin {
				i, line = skipCopyData(src, i, line)
			}
			first, prevIdent, stdin = "", "", false
		}
	}
	return out
}

// skipCopyData skips from just after "COPY ... FROM stdin;" past the line
// "\." that ends the data, returning the new offset and line.
func skipCopyData(src string, i, line int) (int, int) {
	nl := strings.IndexByte(src[i:], '\n')
	if nl < 0 {
		return len(src), line
	}
	i += nl + 1
	line++
	for i < len(src) {
		end := strings.IndexByte(src[i:], '\n')
		row := src[i:]
		if end >= 0 {
			row = src[i : i+end]
		}
		if strings.TrimRight(row, "\r") == `\.` {
			if end < 0 {
				return len(src), line
			}
			return i + end, line
		}
		if end < 0 {
			return len(src), line
		}
		i += end + 1
		line++
	}
	return i, line
}

// quoted reads a quoted string or identifier starting at the quote q at
// src[i]: a doubled quote is one quote, and with backslash set a backslash
// escapes the next character. It returns the content and the offset after
// the closing quote.
func quoted(src string, i int, q byte, backslash bool) (string, int) {
	var b strings.Builder
	j := i + 1
	for j < len(src) {
		c := src[j]
		switch {
		case backslash && c == '\\' && j+1 < len(src):
			switch src[j+1] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(src[j+1])
			}
			j += 2
			continue
		case c == q:
			if j+1 < len(src) && src[j+1] == q {
				b.WriteByte(q)
				j += 2
				continue
			}
			return b.String(), j + 1
		}
		b.WriteByte(c)
		j++
	}
	return b.String(), j
}

// reserved are words that never name a table or function when unquoted:
// PostgreSQL's reserved keywords, plus non-reserved ones that follow FROM,
// INTO, UPDATE or USING in other roles (FOR UPDATE OF, ON UPDATE SET NULL,
// INSERT OR UPDATE ON, SELECT INTO STRICT).
var reserved = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`all analyse analyze and any array as asc asymmetric both case cast check
		collate column constraint create current_catalog current_date current_role current_time
		current_timestamp current_user default deferrable desc distinct do else end except false fetch
		for foreign from grant group having in initially intersect into lateral leading limit localtime
		localtimestamp not null offset on only or order placing primary references returning select
		session_user some symmetric table then to trailing true union unique user using variadic when
		where window with of set cascade restrict nowait skip no values strict delete insert update
		conflict nothing recursive natural join inner left right full outer cross is isnull notnull
		like ilike similar between overlaps tablesample loop exists`) {
		reserved[w] = true
	}
}
