package cfamily

// Flex and Bison (and lex and yacc) files are C or C++ with a grammar
// around it. scanGrammar splits one into its sections and builds a C view
// of the same length and lines: the prologue (%{ %}, %code, %top),
// actions and the epilogue are kept, everything else is blanked, and
// $$, $1 and @1 become identifiers. tree-sitter-c parses that view;
// actions are top-level compound statements (or bare statements, for an
// unbraced Flex action), whose calls and references belong to the Bison
// rule or to the Flex scanner function (yylex) they sit in.

import (
	"bytes"
	"path"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
)

var beginBare = regexp.MustCompile(`\bBEGIN[ \t]+[A-Za-z_]`)

var grammarExt = map[string]bool{
	".y": true, ".yy": true, ".ypp": true, ".yxx": true, ".y++": true,
	".l": true, ".ll": true, ".lpp": true, ".lxx": true, ".l++": true, ".lex": true,
}

// grammarCPPExt are the extensions whose output is C++ by convention.
var grammarCPPExt = map[string]bool{".yy": true, ".ypp": true, ".yxx": true, ".y++": true,
	".ll": true, ".lpp": true, ".lxx": true, ".l++": true}

func isFlexExt(e string) bool { return grammarExt[e] && strings.HasPrefix(e, ".l") }

// sectionMark matches the %% line that ends the declarations section.
// Requiring it keeps LLVM IR (.ll) and other .l and .y files out.
var sectionMark = regexp.MustCompile(`(?m)^%%[ \t\r]*$`)

func isGrammar(rel string, src []byte) bool {
	return grammarExt[path.Ext(rel)] && sectionMark.Match(src)
}

// grammar is what scanGrammar finds in one file.
type grammar struct {
	flex bool
	cpp  bool
	view []byte
	// actions are the byte ranges of kept code that belongs to a rule
	// (owner, an index into rules) or, for Flex, to the scanner (owner 0
	// with no rules); owner -1 is file-level code (%printer, %destructor).
	actions []action
	rules   []*gRule // Bison rules, in order of their first definition
	tokens  []gSym   // Bison %token (and precedence-declared) symbols
	conds   []gSym   // Flex start conditions
	pats    []gSym   // Flex named definitions
	lexUses []gUse   // Flex rules' {NAME} and <SC> uses
	start   []gUse   // Bison %start
	// prefix renames yy (Bison api.prefix or name-prefix, Flex
	// %option prefix).
	prefix string
	// headers are the header names the grammar declares (%defines "x.h").
	headers []string
	// rulesFrom and rulesTo are the lines of the rules section.
	rulesFrom, rulesTo int
	lines              lineIndex
}

type action struct {
	start, end, owner int
}

type gRule struct {
	name, sig, summary string
	line, endLine      int
	uses               []gUse
	aliases            []gUse // string literals naming tokens by alias
	sigDone            bool   // sig holds the first alternative
}

type gSym struct {
	name, sig, summary, alias string
	line                      int
	// prec marks a symbol only a precedence directive declares: a token
	// unless a rule defines it.
	prec bool
	uses []gUse // a Flex definition's {NAME} uses
}

type gUse struct {
	name string
	line int
}

// lineStarts are the offsets lines start at, for line numbers.
type lineIndex []int

func newLineIndex(src []byte) lineIndex {
	idx := lineIndex{0}
	for i, b := range src {
		if b == '\n' {
			idx = append(idx, i+1)
		}
	}
	return idx
}

// line is the 1-based line of byte offset off.
func (x lineIndex) line(off int) int {
	lo, hi := 0, len(x)
	for lo+1 < hi {
		m := (lo + hi) / 2
		if x[m] <= off {
			lo = m
		} else {
			hi = m
		}
	}
	return lo + 1
}

// scanGrammar reads a Flex or Bison file. It never fails: text it cannot
// read is skipped.
func scanGrammar(rel string, src []byte) *grammar {
	e := path.Ext(rel)
	g := &grammar{flex: isFlexExt(e), cpp: grammarCPPExt[e], prefix: "yy"}
	g.view = make([]byte, len(src))
	for i, b := range src {
		if b == '\n' {
			g.view[i] = '\n'
		} else {
			g.view[i] = ' '
		}
	}
	marks := sectionMark.FindAllIndex(src, 2)
	if len(marks) == 0 {
		return g
	}
	lines := newLineIndex(src)
	g.lines = lines
	declEnd, rulesStart := marks[0][0], marks[0][1]
	rulesEnd, epilogue := len(src), len(src)
	if len(marks) > 1 {
		rulesEnd, epilogue = marks[1][0], marks[1][1]
	}
	g.rulesFrom, g.rulesTo = lines.line(declEnd), lines.line(max(rulesEnd-1, rulesStart))
	s := &scanner{src: src, g: g, lines: lines}
	if g.flex {
		s.flexDecls(0, declEnd)
		s.flexRules(rulesStart, rulesEnd)
	} else {
		s.bisonDecls(0, declEnd)
		s.bisonRules(rulesStart, rulesEnd)
	}
	s.keep(epilogue, len(src))
	return g
}

type scanner struct {
	src   []byte
	g     *grammar
	lines lineIndex
	// comment is the last comment seen, for the summary of what follows.
	commentText    string
	commentEndLine int
}

func (s *scanner) keep(from, to int) {
	if from < to {
		copy(s.g.view[from:to], s.src[from:to])
	}
}

// keepAction copies an action into the view, turning Bison's $$, $1, $<t>2,
// $name and @1 into identifiers outside C strings and comments.
func (s *scanner) keepAction(from, to, owner int) {
	s.keep(from, to)
	s.g.actions = append(s.g.actions, action{from, to, owner})
	if s.g.flex {
		// BEGIN COMMENT; is BEGIN(COMMENT) to Flex, and not C: keep the
		// name, as a reference.
		for _, m := range beginBare.FindAllIndex(s.src[from:to], -1) {
			copy(s.g.view[from+m[0]:], "     ")
		}
		return
	}
	v := s.g.view
	for i := from; i < to; {
		switch c := s.src[i]; {
		case c == '"' || c == '\'':
			i = skipQuoted(s.src, i, to)
		case c == '/' && i+1 < to && (s.src[i+1] == '*' || s.src[i+1] == '/'):
			i = skipComment(s.src, i, to)
		case c == '$' || c == '@':
			v[i] = '_'
			i++
			if i < to && s.src[i] == '<' {
				for i < to && s.src[i] != '>' && s.src[i] != '\n' {
					v[i] = ' '
					i++
				}
				if i < to && s.src[i] == '>' {
					v[i] = ' '
					i++
				}
			}
			if i < to && s.src[i] == '$' {
				v[i] = '_'
				i++
			}
		default:
			i++
		}
	}
}

// skipQuoted returns the offset after the string or character literal at
// i; an unclosed one ends at the line's end.
func skipQuoted(src []byte, i, to int) int {
	q := src[i]
	for i++; i < to; i++ {
		switch src[i] {
		case '\\':
			i++
		case q:
			return i + 1
		case '\n':
			return i
		}
	}
	return to
}

// skipComment returns the offset after the /* */ or // comment at i.
func skipComment(src []byte, i, to int) int {
	if src[i+1] == '/' {
		if e := bytes.IndexByte(src[i:to], '\n'); e >= 0 {
			return i + e
		}
		return to
	}
	if e := bytes.Index(src[i+2:to], []byte("*/")); e >= 0 {
		return i + 2 + e + 2
	}
	return to
}

// braced returns the offset after the balanced { } block at i, skipping C
// strings, characters and comments.
func braced(src []byte, i, to int) int {
	depth := 0
	for i < to {
		switch c := src[i]; {
		case c == '"' || c == '\'':
			i = skipQuoted(src, i, to)
			continue
		case c == '/' && i+1 < to && (src[i+1] == '*' || src[i+1] == '/'):
			i = skipComment(src, i, to)
			continue
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
		i++
	}
	return to
}

// comment records a comment for the declaration after it and keeps it in
// the view, where the comment pass reads it.
func (s *scanner) comment(from, to int) {
	s.keep(from, to)
	s.commentText = strings.TrimSpace(cleanGrammarComment(string(s.src[from:to])))
	s.commentEndLine = s.lines.line(max(to-1, from))
}

// summaryFor is the comment ending on the line above line (or on it).
func (s *scanner) summaryFor(line int) string {
	if s.commentText != "" && (s.commentEndLine == line-1 || s.commentEndLine == line) {
		return s.commentText
	}
	return ""
}

func cleanGrammarComment(c string) string {
	c = strings.TrimPrefix(c, "//")
	c = strings.TrimPrefix(c, "/*")
	c = strings.TrimSuffix(c, "*/")
	var out []string
	for _, l := range strings.Split(c, "\n") {
		l = strings.TrimSpace(l)
		l = strings.TrimSpace(strings.TrimPrefix(l, "*"))
		if l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, " ")
}

func isIdentStart(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isIdentByte(c byte) bool  { return isIdentStart(c) || c >= '0' && c <= '9' }

// bisonIdent also allows '.' and '-' inside, as Bison symbols do.
func bisonIdent(src []byte, i, to int) int {
	j := i
	for j < to && (isIdentByte(src[j]) || (j > i && (src[j] == '.' || src[j] == '-'))) {
		j++
	}
	for j > i && (src[j-1] == '.' || src[j-1] == '-') {
		j--
	}
	return j
}

func (s *scanner) skipSpace(i, to int) int {
	for i < to {
		switch c := s.src[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '/' && i+1 < to && (s.src[i+1] == '*' || s.src[i+1] == '/'):
			e := skipComment(s.src, i, to)
			s.comment(i, e)
			i = e
		default:
			return i
		}
	}
	return i
}

// bisonDecls reads the declarations section.
func (s *scanner) bisonDecls(from, to int) {
	src := s.src
	for i := from; i < to; {
		i = s.skipSpace(i, to)
		if i >= to {
			return
		}
		if bytes.HasPrefix(src[i:to], []byte("%{")) {
			e := bytes.Index(src[i+2:to], []byte("%}"))
			end := to
			if e >= 0 {
				end = i + 2 + e
			}
			s.keep(i+2, end)
			i = min(end+2, to)
			continue
		}
		if src[i] != '%' {
			i++
			continue
		}
		j := i + 1
		for j < to && (src[j] >= 'a' && src[j] <= 'z' || src[j] == '-' || src[j] == '_') {
			j++
		}
		name := string(src[i+1 : j])
		lineEnd := to
		if e := bytes.IndexByte(src[j:to], '\n'); e >= 0 {
			lineEnd = j + e
		}
		switch name {
		case "code":
			k := s.skipSpace(j, to)
			if k < to && isIdentStart(src[k]) {
				k = s.skipSpace(bisonIdent(src, k, to), to)
			}
			if k < to && src[k] == '{' {
				e := braced(src, k, to)
				s.keep(k+1, e-1)
				i = e
				continue
			}
		case "printer", "destructor", "initial-action":
			k := s.skipSpace(j, to)
			if k < to && src[k] == '{' {
				e := braced(src, k, to)
				s.keepAction(k, e, -1)
				i = e
				continue
			}
		case "token", "left", "right", "nonassoc", "precedence":
			i = s.symbols(j, to, name == "token")
			continue
		case "start":
			k := s.skipSpace(j, to)
			if e := bisonIdent(src, k, to); e > k {
				s.g.start = append(s.g.start, gUse{string(src[k:e]), s.lines.line(k)})
			}
		case "define":
			s.define(string(src[j:lineEnd]))
		case "name-prefix":
			if v := quotedValue(string(src[j:lineEnd])); v != "" {
				s.g.prefix = v
			}
		case "defines", "header":
			if v := quotedValue(string(src[j:lineEnd])); v != "" {
				s.g.headers = append(s.g.headers, v)
			}
		case "skeleton", "language":
			v := strings.ToLower(quotedValue(string(src[j:lineEnd])))
			if strings.HasSuffix(v, ".cc") || v == "c++" || strings.HasSuffix(v, ".hh") {
				s.g.cpp = true
			}
		}
		// Skip the rest of the directive: to the line's end, or past a
		// braced value that runs on.
		k := j
		for k < lineEnd {
			if src[k] == '{' {
				e := braced(src, k, to)
				k = e
				if e > lineEnd {
					if n := bytes.IndexByte(src[e:to], '\n'); n >= 0 {
						lineEnd = e + n
					} else {
						lineEnd = to
					}
				}
				continue
			}
			if src[k] == '"' || src[k] == '\'' {
				k = skipQuoted(src, k, lineEnd)
				continue
			}
			k++
		}
		i = lineEnd
	}
}

// define reads the %define variables that matter here.
func (s *scanner) define(rest string) {
	f := strings.Fields(rest)
	if len(f) < 2 {
		return
	}
	v := strings.Trim(strings.Join(f[1:], " "), `{}"' `)
	switch f[0] {
	case "api.prefix":
		if v != "" {
			s.g.prefix = v
		}
	case "api.header.include":
		if v = strings.Trim(v, `"<>`); v != "" {
			s.g.headers = append(s.g.headers, v)
		}
	}
}

func quotedValue(s string) string {
	if a := strings.IndexByte(s, '"'); a >= 0 {
		if b := strings.IndexByte(s[a+1:], '"'); b >= 0 {
			return s[a+1 : a+1+b]
		}
	}
	return ""
}

// symbols reads a %token or precedence list up to the next directive.
// Each identifier is a token; a precedence directive declares one only
// when %token has not (resolved later, after the rules are known).
func (s *scanner) symbols(i, to int, token bool) int {
	src := s.src
	last := -1
	for {
		i = s.skipSpace(i, to)
		if i >= to || src[i] == '%' {
			return i
		}
		switch c := src[i]; {
		case c == '<':
			for i < to && src[i] != '>' && src[i] != '\n' {
				i++
			}
			i++
		case c == '"':
			e := skipQuoted(src, i, to)
			if last >= 0 && s.g.tokens[last].alias == "" {
				s.g.tokens[last].alias = string(src[i:e])
				s.g.tokens[last].sig += " " + string(src[i:e])
			}
			i = e
		case c == '\'':
			i = skipQuoted(src, i, to)
			last = -1
		case isIdentStart(c):
			e := bisonIdent(src, i, to)
			line := s.lines.line(i)
			name := string(src[i:e])
			sig := "%token " + name
			if !token {
				sig = "%" + "precedence " + name
			}
			s.g.tokens = append(s.g.tokens, gSym{name: name, sig: sig, line: line, summary: s.summaryFor(line), prec: !token})
			last = len(s.g.tokens) - 1
			if !token {
				last = -1
			}
			i = e
		case c >= '0' && c <= '9':
			for i < to && isIdentByte(src[i]) {
				i++
			}
		default:
			i++
		}
	}
}

// bisonRules reads the rules section. A rule runs from its name to its
// last token; a rule named again (a: x; a: y;) adds to the first.
func (s *scanner) bisonRules(from, to int) {
	src := s.src
	byName := map[string]int{}
	cur := -1
	// sig adds to the current rule's signature until its first
	// alternative ends; touch extends the rule to the token ending at e.
	sig := func(text string) {
		if cur >= 0 && !s.g.rules[cur].sigDone {
			s.g.rules[cur].sig += " " + text
		}
	}
	touch := func(e int) {
		if cur >= 0 {
			r := s.g.rules[cur]
			r.endLine = max(r.endLine, s.lines.line(max(e-1, 0)))
		}
	}
	use := func(name string, at int) {
		if cur >= 0 {
			r := s.g.rules[cur]
			r.uses = append(r.uses, gUse{name, s.lines.line(at)})
		}
	}
	for i := from; i < to; {
		i = s.skipSpace(i, to)
		if i >= to {
			break
		}
		c := src[i]
		switch {
		case isIdentStart(c):
			e := bisonIdent(src, i, to)
			name := string(src[i:e])
			k := s.skipSpace(e, to)
			if k < to && src[k] == '[' { // a named reference: expr[left]
				if b := bytes.IndexByte(src[k:to], ']'); b >= 0 && !bytes.Contains(src[k:k+b], []byte("\n")) {
					k = k + b + 1
				}
			}
			if after := s.skipSpace(k, to); after < to && src[after] == ':' && (after+1 >= to || src[after+1] != ':') {
				if cur >= 0 {
					s.g.rules[cur].sigDone = true
				}
				line := s.lines.line(i)
				if idx, ok := byName[name]; ok {
					cur = idx
				} else {
					s.g.rules = append(s.g.rules, &gRule{name: name, sig: name + ":", line: line, endLine: line,
						summary: s.summaryFor(line)})
					cur = len(s.g.rules) - 1
					byName[name] = cur
				}
				i = after + 1
				continue
			}
			use(name, i)
			sig(name)
			touch(e)
			i = k
		case c == '"':
			e := skipQuoted(src, i, to)
			if cur >= 0 {
				r := s.g.rules[cur]
				r.aliases = append(r.aliases, gUse{string(src[i:e]), s.lines.line(i)})
			}
			sig(string(src[i:e]))
			touch(e)
			i = e
		case c == '\'':
			e := skipQuoted(src, i, to)
			sig(string(src[i:e]))
			touch(e)
			i = e
		case c == '{' || (c == '%' && i+2 < to && src[i+1] == '?' && src[i+2] == '{'):
			k := i
			if c == '%' {
				k = i + 2
			}
			e := braced(src, k, to)
			s.keepAction(k, e, cur)
			touch(e)
			i = e
		case c == '<': // a typed midrule action: <type>{ ... }
			if b := bytes.IndexByte(src[i:to], '>'); b >= 0 && !bytes.Contains(src[i:i+b], []byte("\n")) {
				i += b + 1
			} else {
				i++
			}
		case c == '|' || c == ';':
			touch(i + 1)
			if cur >= 0 {
				s.g.rules[cur].sigDone = true
			}
			if c == ';' {
				cur = -1
			}
			i++
		case c == '%': // %prec X, %empty, %dprec N, %merge <f>, %expect N
			j := i + 1
			for j < to && (src[j] >= 'a' && src[j] <= 'z' || src[j] == '-') {
				j++
			}
			switch string(src[i+1 : j]) {
			case "prec":
				k := s.skipSpace(j, to)
				if e := bisonIdent(src, k, to); e > k {
					use(string(src[k:e]), k)
					j = e
				}
			case "empty":
				sig("%empty")
			}
			touch(j)
			i = j
		default:
			i++
		}
	}
}

var flexOptionPrefix = regexp.MustCompile(`\bprefix\s*=\s*"?([A-Za-z_][A-Za-z0-9_]*)"?`)

// flexDecls reads a Flex definitions section, a line at a time.
func (s *scanner) flexDecls(from, to int) {
	src := s.src
	for i := from; i < to; {
		end := to
		if e := bytes.IndexByte(src[i:to], '\n'); e >= 0 {
			end = i + e
		}
		line := src[i:end]
		trim := bytes.TrimSpace(line)
		switch {
		case bytes.HasPrefix(line, []byte("%{")):
			e := bytes.Index(src[i+2:to], []byte("\n%}"))
			stop := to
			if e >= 0 {
				stop = i + 2 + e + 1
			}
			s.keep(i+2, stop)
			i = min(stop+2, to)
			continue
		case bytes.HasPrefix(line, []byte("%top{")) || bytes.HasPrefix(line, []byte("%top {")):
			k := i + bytes.IndexByte(line, '{')
			e := braced(src, k, to)
			s.keep(k+1, e-1)
			i = e
			continue
		case len(trim) == 0:
		case line[0] == ' ' || line[0] == '\t':
			s.keep(i, end) // indented text is copied to the output as C
		case bytes.HasPrefix(line, []byte("/*")):
			e := skipComment(src, i, to)
			s.comment(i, e)
			i = e
			continue
		case bytes.HasPrefix(line, []byte("%option")):
			opts := string(line)
			if m := flexOptionPrefix.FindStringSubmatch(opts); m != nil {
				s.g.prefix = m[1]
			}
			for _, w := range strings.Fields(opts)[1:] {
				if w == "c++" {
					s.g.cpp = true
				}
			}
		case bytes.HasPrefix(line, []byte("%s")) || bytes.HasPrefix(line, []byte("%x")):
			f := strings.Fields(string(line))
			if k := f[0]; k == "%s" || k == "%x" || k == "%start" || k == "%exclusive" || k == "%inclusive" {
				kind := "%s"
				if k == "%x" || k == "%exclusive" {
					kind = "%x"
				}
				ln := s.lines.line(i)
				for _, n := range f[1:] {
					if identRe.MatchString(n) {
						s.g.conds = append(s.g.conds, gSym{name: n, sig: kind + " " + n, line: ln, summary: s.summaryFor(ln)})
					}
				}
			}
		case isIdentStart(line[0]):
			j := 0
			for j < len(line) && (isIdentByte(line[j]) || line[j] == '-') {
				j++
			}
			if j < len(line) && (line[j] == ' ' || line[j] == '\t') {
				ln := s.lines.line(i)
				k := i + j
				for k < end && (src[k] == ' ' || src[k] == '\t') {
					k++
				}
				before := len(s.g.lexUses)
				s.pattern(k, end)
				uses := append([]gUse(nil), s.g.lexUses[before:]...)
				s.g.lexUses = s.g.lexUses[:before]
				s.g.pats = append(s.g.pats, gSym{name: string(line[:j]), sig: resolve.Flatten(string(trim)), line: ln,
					summary: s.summaryFor(ln), uses: uses})
			}
		}
		i = end + 1
	}
}

// flexRules reads a Flex rules section. Each rule is a pattern, optionally
// after <start conditions>, then an action: a balanced { } block, or the
// rest of the line. <SC>{ opens a scope whose rules may be indented.
func (s *scanner) flexRules(from, to int) {
	src := s.src
	scope := 0
	for i := from; i < to; {
		end := to
		if e := bytes.IndexByte(src[i:to], '\n'); e >= 0 {
			end = i + e
		}
		line := src[i:end]
		trim := bytes.TrimSpace(line)
		switch {
		case len(trim) == 0:
			i = end + 1
			continue
		case bytes.HasPrefix(line, []byte("%{")):
			e := bytes.Index(src[i+2:to], []byte("\n%}"))
			stop := to
			if e >= 0 {
				stop = i + 2 + e + 1
			}
			s.keepAction(i+2, stop, 0)
			i = min(stop+2, to)
			continue
		case scope > 0 && string(trim) == "}":
			scope--
			i = end + 1
			continue
		case scope == 0 && (line[0] == ' ' || line[0] == '\t'):
			if bytes.HasPrefix(trim, []byte("/*")) || bytes.HasPrefix(trim, []byte("//")) {
				k := i + bytes.Index(line, trim[:2])
				e := skipComment(src, k, to)
				s.comment(k, e)
				i = e
				continue
			}
			s.keepAction(i, end, 0) // indented code in yylex
			i = end + 1
			continue
		}
		k := i
		for k < end && (src[k] == ' ' || src[k] == '\t') {
			k++
		}
		if bytes.HasPrefix(src[k:end], []byte("/*")) {
			e := skipComment(src, k, to)
			s.comment(k, e)
			i = e
			continue
		}
		// Start conditions.
		if src[k] == '<' && !bytes.HasPrefix(src[k:end], []byte("<<EOF>>")) {
			if b := bytes.IndexByte(src[k:end], '>'); b >= 0 {
				for _, n := range strings.Split(string(src[k+1:k+b]), ",") {
					if n = strings.TrimSpace(n); identRe.MatchString(n) && n != "INITIAL" {
						s.g.lexUses = append(s.g.lexUses, gUse{n, s.lines.line(k)})
					}
				}
				k += b + 1
				if rest := bytes.TrimSpace(src[k:end]); string(rest) == "{" {
					scope++
					i = end + 1
					continue
				}
			}
		}
		// The pattern runs to the first unquoted blank.
		k = s.pattern(k, end)
		for k < end && (src[k] == ' ' || src[k] == '\t') {
			k++
		}
		switch {
		case k >= end, src[k] == '|' && len(bytes.TrimSpace(src[k+1:end])) == 0:
			i = end + 1
		case src[k] == '{':
			e := braced(src, k, to)
			s.keepAction(k, e, 0)
			i = e
		case bytes.HasPrefix(src[k:end], []byte("%{")):
			e := bytes.Index(src[k:to], []byte("%}"))
			stop := to
			if e >= 0 {
				stop = k + e
			}
			s.keepAction(k+2, stop, 0)
			i = min(stop+2, to)
		default:
			s.keepAction(k, end, 0)
			i = end + 1
		}
	}
}

// pattern returns the offset after a Flex pattern starting at i, noting
// {NAME} uses of named definitions.
func (s *scanner) pattern(i, end int) int {
	src := s.src
	if bytes.HasPrefix(src[i:end], []byte("<<EOF>>")) {
		return i + 7
	}
	for i < end {
		switch c := src[i]; c {
		case ' ', '\t', '\r':
			return i
		case '\\':
			i += 2
		case '"':
			i = skipQuoted(src, i, end)
		case '[':
			i++
			if i < end && src[i] == '^' {
				i++
			}
			if i < end && src[i] == ']' {
				i++
			}
			for i < end && src[i] != ']' {
				switch {
				case src[i] == '\\':
					i += 2
				case src[i] == '[' && i+1 < end && src[i+1] == ':':
					if e := bytes.Index(src[i:end], []byte(":]")); e >= 0 {
						i += e + 2
					} else {
						i++
					}
				default:
					i++
				}
			}
			i++
		case '{':
			e := bytes.IndexByte(src[i:end], '}')
			if e < 0 {
				return end
			}
			if n := string(src[i+1 : i+e]); identRe.MatchString(n) {
				s.g.lexUses = append(s.g.lexUses, gUse{n, s.lines.line(i)})
			}
			i += e + 1
		default:
			i++
		}
	}
	return min(i, end)
}
