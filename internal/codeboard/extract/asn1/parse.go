package asn1

import (
	"strconv"
	"strings"
)

// reserved are X.680's reserved words plus X.208's ANY, DEFINED and MACRO.
// They are never assignment names or references.
var reserved = setOf(`ABSENT ABSTRACT-SYNTAX ALL ANY APPLICATION AUTOMATIC BEGIN BIT BMPString
BOOLEAN BY CHARACTER CHOICE CLASS COMPONENT COMPONENTS CONSTRAINED CONTAINING DATE DATE-TIME
DEFAULT DEFINED DEFINITIONS DURATION EMBEDDED ENCODED ENCODING-CONTROL END ENUMERATED EXCEPT
EXPLICIT EXPORTS EXTENSIBILITY EXTERNAL FALSE FROM GeneralizedTime GeneralString GraphicString
IA5String IDENTIFIER IMPLICIT IMPLIED IMPORTS INCLUDES INSTANCE INSTRUCTIONS INTEGER INTERSECTION
ISO646String MACRO MAX MIN MINUS-INFINITY NOT-A-NUMBER NULL NumericString OBJECT ObjectDescriptor
OCTET OF OID-IRI OPTIONAL PATTERN PDV PLUS-INFINITY PRESENT PrintableString PRIVATE REAL
RELATIVE-OID RELATIVE-OID-IRI SEQUENCE SET SETTINGS SIZE STRING SYNTAX T61String TAGS
TeletexString TIME TIME-OF-DAY TRUE TYPE-IDENTIFIER UNION UNIQUE UNIVERSAL UniversalString
UTCTime UTF8String VideotexString VisibleString WITH`)

// typeWords are reserved words that begin a type.
var typeWords = setOf(`ANY BIT BMPString BOOLEAN CHARACTER CHOICE CLASS DATE DATE-TIME DURATION
EMBEDDED ENUMERATED EXTERNAL GeneralizedTime GeneralString GraphicString IA5String INSTANCE INTEGER
ISO646String NULL NumericString OBJECT ObjectDescriptor OCTET OID-IRI PrintableString REAL
RELATIVE-OID RELATIVE-OID-IRI SEQUENCE SET T61String TeletexString TIME TIME-OF-DAY
TYPE-IDENTIFIER ABSTRACT-SYNTAX UniversalString UTCTime UTF8String VideotexString VisibleString`)

// valueWords are reserved words that are values.
var valueWords = setOf(`TRUE FALSE NULL PLUS-INFINITY MINUS-INFINITY NOT-A-NUMBER`)

// noEnd are tokens after which an assignment's right-hand side cannot end,
// so the next token cannot start an assignment. OPTIONAL is absent: the
// Linux kernel's dialect ends types with it.
var noEnd = setOf(`OF OBJECT OCTET BIT CHARACTER EMBEDDED SEQUENCE SET CHOICE ENUMERATED SIZE
WITH FROM DEFAULT COMPONENTS COMPONENT INSTANCE IMPLICIT EXPLICIT CONSTRAINED BY DEFINED
APPLICATION PRIVATE UNIVERSAL CLASS SYNTAX INCLUDES PATTERN CONTAINING ENCODED EXCEPT
INTERSECTION UNION DEFINITIONS EXPORTS IMPORTS ::= , . & [ ( { | ^ : < @ ! [[ ..`)

func setOf(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

const (
	// lhsWindow is how many tokens before `::=` an assignment's left-hand
	// side may span.
	lhsWindow = 256
	// headerWindow bounds a module header's OID and tag default.
	headerWindow = 512
)

func (t token) is(s string) bool {
	return t.kind != tString && t.kind != tBits && t.kind != tNone && t.text == s
}

func (t token) ref() bool { return t.kind == tIdent && t.text != "" && !reserved[t.text] }

// at is the token at i, or the zero token past either end.
func (f *parsedFile) at(i int) token {
	if i < 0 || i >= len(f.toks) {
		return token{}
	}
	return f.toks[i]
}

func (t token) upper() bool { return t.ref() && t.text[0] >= 'A' && t.text[0] <= 'Z' }

func (t token) lower() bool { return t.ref() && t.text[0] >= 'a' && t.text[0] <= 'z' }

// name reports whether t can name an assignment: a reference, or one of
// the character string and useful types, which modules such as X.680's
// UsefulDefinitions and libtasn1's PKIX define. References to those are
// still never edges.
func (t token) name() bool {
	return t.ref() || t.kind == tIdent && reserved[t.text] && !allCaps(t.text)
}

// allCaps reports a name in objectclassreference form (no lower case).
func allCaps(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r >= 'a' && r <= 'z' }) < 0
}

// parsedFile is one file's modules. Assignments outside any module
// (headerless files, such as the Linux kernel's) go in a module named "".
type parsedFile struct {
	path  string
	lines int
	toks  []token
	// pair maps each brace and parenthesis to its partner, or -1.
	pair    []int32
	modules []*module
	cmts    map[int][]comment // by end line
}

type module struct {
	file          *parsedFile
	name          string
	oid, tags     string
	line, endLine int
	imports       []*importFrom
	assigns       []*assignment
	byName        map[string]*assignment
	importOf      map[string]*importFrom
	fromModule    map[string]*importFrom // first import from each module
	sig, summary  string
}

type importFrom struct {
	module  string
	line    int
	oid     string
	symbols []string
	targets []*module
	amb     bool
}

type assignment struct {
	mod           *module
	name          string
	line, endLine int
	// Token ranges in the file: [lhs, eq) is the left-hand side, with
	// params [lhs+1, gov) and governor [gov, eq); the right-hand side is
	// (eq, end).
	lhs, gov, eq, end int
	params            []string
	kind              string
	sig, summary      string
}

// parse reads a file's modules and assignments.
func parse(path string, src []byte) *parsedFile {
	toks, comments := lex(src)
	f := &parsedFile{path: path, toks: toks, cmts: map[int][]comment{}}
	f.pairs()
	f.lines = strings.Count(string(src), "\n")
	if len(src) == 0 || src[len(src)-1] != '\n' {
		f.lines++
	}
	for _, c := range comments {
		f.cmts[c.endLine] = append(f.cmts[c.endLine], c)
	}
	headers := f.headers()
	pos := 0
	for k, h := range headers {
		next := len(toks)
		if k+1 < len(headers) {
			next = headers[k+1][0]
		}
		if h[0] > pos {
			f.loose(pos, h[0])
		}
		pos = f.module(h[0], h[1], next)
	}
	if pos < len(toks) {
		f.loose(pos, len(toks))
	}
	return f
}

// headers finds module headers, `Name [{oid}] ["iri"] DEFINITIONS`, as
// [start, DEFINITIONS] token indexes.
func (f *parsedFile) headers() [][2]int {
	var out [][2]int
	last := -1
	for d, t := range f.toks {
		if !t.is("DEFINITIONS") || t.kind != tIdent {
			continue
		}
		s := d - 1
		if s >= 0 && f.toks[s].kind == tString {
			s--
		}
		if s >= 0 && f.toks[s].is("}") {
			s = f.matchBack(s, max(last+1, d-headerWindow))
			if s >= 0 {
				s--
			}
		}
		if s > last && f.toks[s].upper() {
			out = append(out, [2]int{s, d})
			last = d
		}
	}
	return out
}

// pairs matches braces and parentheses, each kind with its own stack.
func (f *parsedFile) pairs() {
	f.pair = make([]int32, len(f.toks))
	var braces, parens []int32
	for i, t := range f.toks {
		f.pair[i] = -1
		if t.kind != tPunct {
			continue
		}
		switch t.text {
		case "{":
			braces = append(braces, int32(i))
		case "(":
			parens = append(parens, int32(i))
		case "}":
			if n := len(braces); n > 0 {
				f.pair[i], f.pair[braces[n-1]] = braces[n-1], int32(i)
				braces = braces[:n-1]
			}
		case ")":
			if n := len(parens); n > 0 {
				f.pair[i], f.pair[parens[n-1]] = parens[n-1], int32(i)
				parens = parens[:n-1]
			}
		}
	}
}

// matchBack returns the index of the `{` matching the `}` at j, at or
// after lo, or -1.
func (f *parsedFile) matchBack(j, lo int) int {
	if o := int(f.pair[j]); o >= max(lo, 0) && o < j {
		return o
	}
	return -1
}

// match returns the index of the `}` or `)` matching the `{` or `(` at j,
// before hi, or -1.
func (f *parsedFile) match(j, hi int) int {
	if c := int(f.pair[j]); c > j && c < hi {
		return c
	}
	return -1
}

// module parses the module whose header starts at s, with DEFINITIONS at
// d, ending by next at the latest. It returns the index after the module.
func (f *parsedFile) module(s, d, next int) int {
	m := &module{file: f, name: f.toks[s].text, line: f.toks[s].line, byName: map[string]*assignment{}, importOf: map[string]*importFrom{}}
	f.modules = append(f.modules, m)
	if f.toks[s+1].is("{") {
		if e := f.match(s+1, d); e > 0 {
			m.oid = f.oid(s+1, e)
		}
	}
	// DEFINITIONS [encoding INSTRUCTIONS] [tag default TAGS]
	// [EXTENSIBILITY IMPLIED] ::= BEGIN
	body := d + 1
	for j := d + 1; j < min(next, d+16); j++ {
		t := f.toks[j]
		if t.is("TAGS") && j > d+1 {
			m.tags = f.toks[j-1].text
		}
		if t.is("::=") {
			body = j + 1
			if j+1 < next && f.toks[j+1].is("BEGIN") {
				body = j + 2
			}
			break
		}
	}
	m.sig = render(f.toks[s:min(body, next)], maxSignature)
	m.summary = f.summary(m.line)
	// The body ends at the END matching BEGIN; X.208 macros nest their own
	// BEGIN and END.
	end, depth := next, 1
	for j := body; j < next; j++ {
		switch t := f.toks[j]; {
		case t.is("BEGIN") && t.kind == tIdent:
			depth++
		case t.is("END") && t.kind == tIdent:
			depth--
		}
		if depth == 0 {
			end = j
			break
		}
	}
	if end < len(f.toks) {
		m.endLine = f.toks[end].line
	} else if len(f.toks) > 0 {
		m.endLine = f.toks[len(f.toks)-1].line
	}
	first := f.assignments(m, body, end)
	f.preamble(m, body, first)
	if end < next {
		return end + 1
	}
	return next
}

// loose parses assignments outside any module, as in headerless files.
func (f *parsedFile) loose(lo, hi int) {
	m := &module{file: f, byName: map[string]*assignment{}, importOf: map[string]*importFrom{}}
	f.assignments(m, lo, hi)
	if len(m.assigns) > 0 {
		f.modules = append(f.modules, m)
	}
}

// assignments splits [lo, hi) into assignments and returns the index of
// the first one's left-hand side (hi when there is none). X.208 macro
// definitions (`NAME MACRO ::= BEGIN ... END`) are skipped.
func (f *parsedFile) assignments(m *module, lo, hi int) int {
	first := hi
	seg := lo
	for j := lo; j < hi; j++ {
		t := f.toks[j]
		if !t.is("MACRO") || t.kind != tIdent || j+1 >= hi || !f.toks[j+1].is("::=") {
			continue
		}
		start := max(j-1, seg)
		if p := f.segment(m, seg, start); p < first {
			first = p
		}
		depth := 0
		k := j + 2
		for ; k < hi; k++ {
			if f.toks[k].is("BEGIN") {
				depth++
			} else if f.toks[k].is("END") {
				depth--
				if depth <= 0 {
					break
				}
			}
		}
		seg = min(k+1, hi)
		j = k
	}
	if p := f.segment(m, seg, hi); p < first {
		first = p
	}
	return first
}

// segment splits [lo, hi), which holds no macros, into assignments. Every
// `::=` ends the right-hand side before it: a left-hand side is found
// backwards from each, as the leftmost run of tokens that forms one and
// follows a token that can end an assignment.
func (f *parsedFile) segment(m *module, lo, hi int) int {
	first := hi
	var cur *assignment
	// A left-hand side never spans a `::=`, so the search starts after the
	// last one, and after at least one right-hand side token.
	from := lo
	for q := lo; q < hi; q++ {
		if !f.toks[q].is("::=") {
			continue
		}
		if cur != nil {
			from = max(from, cur.eq+2)
		}
		s, gov := -1, -1
		for c := max(from, q-lhsWindow); c < q; c++ {
			if c > lo && noEnd[f.toks[c-1].text] && f.toks[c-1].kind != tString && f.toks[c-1].kind != tBits {
				continue
			}
			if g, ok := f.lhs(c, q, hi); ok {
				s, gov = c, g
				break
			}
		}
		from = q + 1
		if s < 0 {
			continue
		}
		if cur != nil {
			f.finish(cur, s)
		}
		if first == hi {
			first = s
		}
		cur = &assignment{mod: m, name: f.toks[s].text, line: f.toks[s].line, lhs: s, gov: gov, eq: q}
		cur.params = f.params(s+1, gov)
	}
	if cur != nil {
		f.finish(cur, hi)
	}
	return first
}

// finish closes a's right-hand side before end and adds it to its module.
func (f *parsedFile) finish(a *assignment, end int) {
	a.end = end
	a.endLine = f.toks[max(end-1, a.eq)].line
	rhs := a.eq + 1
	cut := rhs
	for cut < end && cut-rhs < 64 && !f.toks[cut].is("{") {
		cut++
	}
	a.sig = render(f.toks[a.lhs:cut], maxSignature)
	a.summary = f.summary(a.line)
	m := a.mod
	if _, dup := m.byName[a.name]; dup {
		return
	}
	m.byName[a.name] = a
	m.assigns = append(m.assigns, a)
}

// lhs reports whether [s, q) is an assignment's left-hand side,
// `name [{params}] [Governor]`, compatible with the right-hand side after
// q, and returns where its governor starts.
func (f *parsedFile) lhs(s, q, hi int) (int, bool) {
	t := f.toks[s]
	if !t.name() {
		return 0, false
	}
	upper := t.text[0] >= 'A' && t.text[0] <= 'Z'
	j := s + 1
	if j < q && f.toks[j].is("{") {
		e := f.match(j, q)
		if e < 0 {
			return 0, false
		}
		j = e + 1
	}
	gov := j
	rhs := f.at(q + 1)
	if q+1 >= hi {
		rhs = token{}
	}
	if j == q {
		// Type or class assignment: the right-hand side is a type. X.680
		// type names are upper case; libtasn1 allows lower case on both
		// sides.
		return gov, typeStart(rhs) || rhs.lower()
	}
	if !f.governor(j, q) {
		return 0, false
	}
	if upper {
		// Value set or object set.
		return gov, rhs.is("{")
	}
	return gov, f.valueStart(q+1, hi)
}

// governor reports whether [j, q) is exactly a type or class: a builtin
// type, or a (module-qualified, parameterised) reference, optionally with
// field selections and constraints.
func (f *parsedFile) governor(j, q int) bool {
	t := f.toks[j]
	switch {
	case t.is("OBJECT") || t.is("OCTET") || t.is("BIT") || t.is("CHARACTER") || t.is("EMBEDDED"):
		if j+1 >= q {
			return false
		}
		if n := f.toks[j+1]; !n.is("IDENTIFIER") && !n.is("STRING") && !n.is("PDV") {
			return false
		}
		j += 2
	case t.kind == tIdent && typeWords[t.text] && !t.is("SEQUENCE") && !t.is("SET") && !t.is("CHOICE") && !t.is("CLASS"):
		j++
	case t.upper():
		j++
		if j+1 < q && f.toks[j].is(".") && f.toks[j+1].ref() {
			j += 2
		}
	default:
		return false
	}
	for j < q {
		switch t := f.toks[j]; {
		case t.is("{") || t.is("("):
			e := f.match(j, q)
			if e < 0 {
				return false
			}
			j = e + 1
		case t.is(".") && j+1 < q && f.toks[j+1].kind == tField:
			j += 2
		default:
			return false
		}
	}
	return true
}

// typeStart reports whether a type can begin with t.
func typeStart(t token) bool {
	switch {
	case t.kind != tIdent:
		return t.is("[")
	case reserved[t.text]:
		return typeWords[t.text]
	}
	return t.upper()
}

// valueStart reports whether a value (or object) can begin at j.
func (f *parsedFile) valueStart(j, hi int) bool {
	if j >= hi {
		return false
	}
	t := f.toks[j]
	switch t.kind {
	case tNumber, tString, tBits:
		return true
	case tPunct:
		return t.is("{") || t.is("-")
	case tIdent:
		if reserved[t.text] {
			return valueWords[t.text]
		}
		if t.lower() {
			return true
		}
		// Mod.value, or an open type value Type : value.
		return j+1 < hi && (f.toks[j+1].is(".") || f.toks[j+1].is(":"))
	}
	return false
}

// params returns the dummy references of a parameter list in [j, gov):
// the last reference of each comma-separated parameter (`Gov : Name`).
func (f *parsedFile) params(j, gov int) []string {
	if j >= gov || !f.toks[j].is("{") {
		return nil
	}
	var out []string
	depth := 0
	for k := j; k < gov; k++ {
		t := f.toks[k]
		switch {
		case t.is("{"):
			depth++
		case t.is("}"):
			depth--
		}
		if depth == 1 && t.ref() && k+1 < gov && (f.toks[k+1].is(",") || f.toks[k+1].is("}")) {
			out = append(out, t.text)
		}
	}
	return out
}

// preamble parses EXPORTS and IMPORTS in [lo, hi).
func (f *parsedFile) preamble(m *module, lo, hi int) {
	i := lo
	for i < hi && !f.toks[i].is("IMPORTS") {
		i++
	}
	if i >= hi {
		return
	}
	var syms []string
	for i++; i < hi && !f.toks[i].is(";"); {
		t := f.toks[i]
		switch {
		case t.is("FROM") && t.kind == tIdent && i+1 < hi && f.toks[i+1].upper():
			imp := &importFrom{module: f.toks[i+1].text, line: f.toks[i+1].line, symbols: syms}
			syms = nil
			i += 2
			// AssignedIdentifier: an OID, or a value reference unless that
			// begins the next symbol list.
			switch {
			case i < hi && f.toks[i].is("{"):
				if e := f.match(i, hi); e > 0 {
					imp.oid = f.oid(i, e)
					i = e + 1
				} else {
					i = hi
				}
			case i+1 < hi && f.toks[i].lower() && !f.toks[i+1].is(",") && !f.toks[i+1].is("FROM") && !f.toks[i+1].is("{"):
				i++
			case i+2 < hi && f.toks[i].upper() && f.toks[i+1].is(".") && f.toks[i+2].lower():
				i += 3
			}
			if i+1 < hi && f.toks[i].is("WITH") && (f.toks[i+1].is("SUCCESSORS") || f.toks[i+1].is("DESCENDANTS")) {
				i += 2
			}
			m.imports = append(m.imports, imp)
			if m.fromModule == nil {
				m.fromModule = map[string]*importFrom{}
			}
			if _, dup := m.fromModule[imp.module]; !dup {
				m.fromModule[imp.module] = imp
			}
			for _, s := range imp.symbols {
				if _, dup := m.importOf[s]; !dup {
					m.importOf[s] = imp
				}
			}
		case t.ref():
			syms = append(syms, t.text)
			i++
			if i < hi && f.toks[i].is("{") {
				if e := f.match(i, hi); e > 0 {
					i = e + 1
				}
			}
		default:
			i++
		}
	}
}

// Well-known top arcs, for OIDs written in name form ({ iso standard 8571 }).
var (
	topArcs = map[string]string{"itu-t": "0", "ccitt": "0", "itu-r": "0", "iso": "1",
		"joint-iso-itu-t": "2", "joint-iso-ccitt": "2"}
	secondArcs = map[string]map[string]string{
		"0": {"recommendation": "0", "question": "1", "administration": "2", "network-operator": "3", "identified-organization": "4"},
		"1": {"standard": "0", "registration-authority": "1", "member-body": "2", "identified-organization": "3"},
	}
)

// oid normalises the object identifier in braces [lo, hi] to dotted form:
// numbers for number and name-and-number forms and well-known names, the
// name itself otherwise ("id-pkix.1"). It is "" when the braces hold
// anything else, or nothing.
func (f *parsedFile) oid(lo, hi int) string {
	var arcs []string
	for j := lo + 1; j < hi; j++ {
		t := f.toks[j]
		switch {
		case t.kind == tNumber:
			arcs = append(arcs, number(t.text))
		case t.kind == tIdent && j+3 <= hi && f.toks[j+1].is("(") && f.toks[j+2].kind == tNumber && f.toks[j+3].is(")"):
			arcs = append(arcs, number(f.toks[j+2].text))
			j += 3
		case t.kind == tIdent:
			a := t.text
			if len(arcs) == 0 && topArcs[a] != "" {
				a = topArcs[a]
			} else if len(arcs) == 1 && secondArcs[arcs[0]][a] != "" {
				a = secondArcs[arcs[0]][a]
			}
			arcs = append(arcs, a)
		default:
			return ""
		}
	}
	return strings.Join(arcs, ".")
}

// number drops leading zeros from a decimal number.
func number(s string) string {
	if n, err := strconv.ParseUint(s, 10, 64); err == nil {
		return strconv.FormatUint(n, 10)
	}
	return s
}

// summary is the comment block directly above line.
func (f *parsedFile) summary(line int) string {
	var parts []string
	size := 0
	for l := line - 1; l > 0 && line-l <= 64 && size < maxSummary; {
		cs := f.cmts[l]
		if len(cs) == 0 || !cs[0].own {
			break
		}
		var texts []string
		for _, c := range cs {
			if t := commentText(c.text); t != "" {
				texts = append(texts, t)
			}
		}
		if len(texts) > 0 {
			parts = append([]string{strings.Join(texts, " ")}, parts...)
			size += len(parts[0])
		}
		l = cs[0].line - 1
	}
	return clip(flatten(strings.Join(parts, " ")), maxSummary)
}

// commentText strips decoration from a comment's text: block comment
// stars and rules of dashes or equals signs.
func commentText(s string) string {
	var lines []string
	s = strings.NewReplacer("/*", " ", "*/", " ").Replace(s)
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		l = strings.TrimSpace(strings.TrimPrefix(l, "*"))
		if strings.Trim(l, "-=*#~_ \t") == "" {
			continue
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, " ")
}

func flatten(s string) string { return strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ") }

// render writes tokens as source, with single spaces where the source had
// whitespace or comments, up to n bytes.
func render(toks []token, n int) string {
	var b strings.Builder
	for i, t := range toks {
		if b.Len() >= n {
			break
		}
		if i > 0 && t.space {
			b.WriteByte(' ')
		}
		b.WriteString(t.text)
	}
	return clip(flatten(b.String()), n)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
