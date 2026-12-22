package x86asm

import (
	"regexp"
	"slices"
	"strings"
)

// A line scanner for NASM and MASM. Both are line-oriented: an optional
// label, a mnemonic or directive, and operands, with `;` comments. Only
// symbol names are kept; data values, strings and constants' values are
// never read into the graph.

// Dialects.
const (
	nasm = "nasm"
	masm = "masm"
)

var (
	nasmMarker = regexp.MustCompile(`(?im)^\s*(?:section|segment\s+\.|global|extern|bits\s+\d|default\s+rel|%include|%macro|%imacro|%define|%assign|struc\s|endstruc|cpu\s)\b`)
	masmMarker = regexp.MustCompile(`(?im)^\s*(?:[A-Za-z_?@$][\w?@$]*\s+(?:proc|endp|macro|struct|segment|proto|ends)\b|\.(?:model|code|data|const|stack|386|486|586|686|x64|xmm|mmx)\b|(?:public|extrn|externdef|includelib|invoke|option|assume)\s|include\s+[^"'<\s]|(?:ifn?def|if|else|endif)\b|end\s*$)`)
)

// dialect guesses a file's dialect from its directives, or "" when it has
// none of either.
func dialect(src string) string {
	n := len(nasmMarker.FindAllStringIndex(src, 200))
	m := len(masmMarker.FindAllStringIndex(src, 200))
	switch {
	case m > n:
		return masm
	case n > 0:
		return nasm
	}
	return ""
}

// symbol kinds.
const (
	kCode   = "label" // a code label: a function once global or called
	kFunc   = "function"
	kData   = "variable"
	kConst  = "constant"
	kMacro  = "macro"
	kStruct = "struct"
	kField  = "field"
)

type sym struct {
	key, name, kind string
	parent          string // a field's struct
	line, end       int
	global          bool
	summary, sig    string
	file            *file
	called          bool
	open            bool // a code label whose kind waits for its first instruction
	// A macro's parameters (lower-cased, MASM), and what its body
	// declares with them.
	params []string
	decl   *declMacro
}

// declMacro is a macro that declares a procedure with one of its
// parameters: DOS's `procedure MACRO name,distance` holds `name PROC
// distance`, and its EndProc `name ENDP`; a NASM macro holds `%1:` or
// `global %1`. Each invocation then declares that procedure.
type declMacro struct {
	proc, end int // parameter indexes, or -1
	public    bool
}

func (s *scanner) declOf() *declMacro {
	if s.macro.decl == nil {
		s.macro.decl = &declMacro{proc: -1, end: -1}
	}
	return s.macro.decl
}

// declKey is how invocations find a declaring macro: by name, ignoring
// case in MASM.
func declKey(lang, name string) string {
	if lang == masm {
		name = strings.ToLower(name)
	}
	return lang + ":" + name
}

// use is a name a line uses, resolved once every file is read.
type use struct {
	src  string // owner key
	name string
	kind byte // 'c' call, 'j' jmp, 'b' conditional branch, 'r' operand, 'm' mnemonic (a macro?), 't' struct type
	line int
}

type include struct {
	path string
	line int
}

type file struct {
	rel, lang string
	lines     int
	syms      map[string]*sym // non-local symbols by name
	fold      map[string]*sym // by lower-cased name, built on first use
	order     []*sym
	externs   map[string]int // declared external, with their lines
	globals   map[string]bool
	includes  []include
	uses      []use
}

var (
	identRe = regexp.MustCompile(`[A-Za-z_.?$@][\w.?$@#~]*`)
	// dataDirs are data and reservation directives: what follows a data
	// label.
	dataDirs = map[string]bool{
		"db": true, "dw": true, "dd": true, "dq": true, "dt": true, "do": true, "dy": true, "dz": true,
		"resb": true, "resw": true, "resd": true, "resq": true, "rest": true, "reso": true, "resy": true, "resz": true,
		"incbin": true, "times": true,
		"byte": true, "sbyte": true, "word": true, "sword": true, "dword": true, "sdword": true, "fword": true,
		"qword": true, "sqword": true, "tbyte": true, "oword": true, "real4": true, "real8": true, "real10": true,
		"xmmword": true, "ymmword": true, "zmmword": true, "df": true,
	}
	// operandWords are operand keywords, never symbols.
	operandWords = map[string]bool{
		"byte": true, "word": true, "dword": true, "qword": true, "tword": true, "oword": true, "yword": true, "zword": true,
		"ptr": true, "near": true, "far": true, "short": true, "rel": true, "abs": true, "offset": true, "addr": true,
		"seg": true, "wrt": true, "strict": true, "nosplit": true, "type": true, "sizeof": true, "lengthof": true,
		"$": true, "$$": true, "flat": true, "large": true, "small": true,
	}
	masmBlock = map[string]bool{"rept": true, "repeat": true, "irp": true, "irpc": true, "for": true, "forc": true, "while": true}
)

// stripComment drops a `;` comment, outside quotes.
func stripComment(l string) string {
	var q byte
	for i := 0; i < len(l); i++ {
		c := l[i]
		switch {
		case q != 0:
			if c == q {
				q = 0
			}
		case c == '\'' || c == '"' || c == '`':
			q = c
		case c == ';':
			return l[:i]
		}
	}
	return l
}

// stripStrings blanks quoted strings, so their words are not symbols.
func stripStrings(l string) string {
	b := []byte(l)
	var q byte
	for i, c := range b {
		switch {
		case q != 0:
			if c == q {
				q = 0
			} else {
				b[i] = ' '
			}
		case c == '\'' || c == '"' || c == '`':
			q = c
		}
	}
	return string(b)
}

func isLocal(name string) bool {
	return (strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "..@")) || strings.HasPrefix(name, "%%") ||
		strings.HasPrefix(name, "@@") || strings.HasPrefix(name, "..")
}

var nameRe = regexp.MustCompile(`^[A-Za-z_?$@][\w.?$@#~]*$`)

// scanner state for one file.
type scanner struct {
	f       *file
	lines   []string
	comment []string // the comment block above the current line
	owner   string   // key of the symbol uses belong to
	last    *sym     // the last non-local label, closed by the next
	macro   *sym     // inside a macro definition
	depth   int      // MASM blocks closed by ENDM inside a macro
	strc    *sym     // inside a struc or STRUCT
	proc    *sym     // inside a MASM PROC
	// decls are the corpus's declaring macros, by declKey.
	decls map[string]*declMacro
}

// scan reads a file in lang.
func scan(rel, src, lang string, decls map[string]*declMacro) *file {
	f := &file{rel: rel, lang: lang, syms: map[string]*sym{}, externs: map[string]int{}, globals: map[string]bool{}}
	s := &scanner{f: f, lines: strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n"), owner: rel, decls: decls}
	f.lines = len(s.lines)
	if f.lines > 0 && s.lines[f.lines-1] == "" {
		f.lines--
	}
	commentDelim := ""
	for i, raw := range s.lines {
		ln := i + 1
		if commentDelim != "" { // MASM COMMENT block
			if strings.Contains(raw, commentDelim) {
				commentDelim = ""
			}
			continue
		}
		t := strings.TrimSpace(raw)
		if strings.HasPrefix(t, ";") {
			s.comment = append(s.comment, strings.TrimSpace(strings.TrimLeft(t, ";")))
			continue
		}
		code := strings.TrimSpace(stripComment(raw))
		if code == "" {
			s.comment = nil
			continue
		}
		if f.lang == masm {
			if fs := strings.Fields(code); strings.EqualFold(fs[0], "comment") && len(fs) > 1 {
				d := fs[1][:1]
				if !strings.Contains(code[strings.Index(code, d)+1:], d) {
					commentDelim = d
				}
				s.comment = nil
				continue
			}
		}
		var stop bool
		if f.lang == masm {
			stop = s.masmLine(code, ln)
		} else {
			s.nasmLine(code, ln)
		}
		s.comment = nil
		if stop {
			break
		}
	}
	s.close(f.lines)
	return f
}

// summary is the comment block above a declaration.
func (s *scanner) summary() string {
	var out []string
	for _, l := range s.comment {
		l = strings.Trim(l, "-=*# \t")
		if l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(strings.Fields(strings.Join(out, " ")), " ")
}

// add declares a non-local symbol; the first declaration of a name wins.
func (s *scanner) add(name, kind string, line int, sig string) *sym {
	if !nameRe.MatchString(name) || len(name) > 512 {
		return nil
	}
	if x := s.f.syms[name]; x != nil {
		return nil
	}
	x := &sym{key: s.f.rel + "::" + name, name: name, kind: kind, line: line, end: line, summary: s.summary(), sig: sig, file: s.f}
	s.f.syms[name] = x
	s.f.order = append(s.f.order, x)
	return x
}

// label starts a code or data label, closing the previous one.
func (s *scanner) label(name string, line int, kind string) {
	s.close(line - 1)
	x := s.add(name, kind, line, "")
	if x == nil {
		return
	}
	x.open = kind == kCode
	s.last, s.owner = x, x.key
}

// close ends the current label's span at line.
func (s *scanner) close(line int) {
	if s.last != nil && line >= s.last.line {
		s.last.end = line
	}
	s.last = nil
}

// instr records an instruction's uses.
func (s *scanner) instr(mn, ops string, line int) {
	s.instrAs(mn, mn, ops, line)
}

// instrAs is instr with the mnemonic as written, for macro names.
func (s *scanner) instrAs(mn, raw, ops string, line int) {
	if s.last != nil && s.last.open {
		s.last.open = false
		if dataDirs[mn] {
			s.last.kind = kData
		}
	}
	if s.last != nil {
		s.last.end = line
	}
	if dataDirs[mn] {
		s.operands(ops, 'r', line)
		return
	}
	s.f.uses = append(s.f.uses, use{s.owner, raw, 'm', line})
	switch {
	case mn == "call" || mn == "invoke":
		if mn == "invoke" {
			name, rest, _ := strings.Cut(ops, ",")
			s.target(strings.TrimSpace(name), 'c', line)
			s.operands(rest, 'r', line)
			return
		}
		s.target(ops, 'c', line)
	case mn == "jmp":
		s.target(ops, 'j', line)
	case strings.HasPrefix(mn, "j") || strings.HasPrefix(mn, "loop"):
		s.target(ops, 'b', line)
	default:
		s.operands(ops, 'r', line)
	}
}

// target records a branch target: a lone symbol is the branch, anything
// else (an indirect call through [table]) its operands.
func (s *scanner) target(ops string, kind byte, line int) {
	fs := strings.Fields(strings.ReplaceAll(stripStrings(ops), ",", " "))
	var names []string
	for _, f := range fs {
		if !operandWords[strings.ToLower(f)] {
			names = append(names, f)
		}
	}
	if len(names) == 1 && nameRe.MatchString(names[0]) {
		if !isLocal(names[0]) {
			s.f.uses = append(s.f.uses, use{s.owner, names[0], kind, line})
		}
		return
	}
	s.operands(ops, 'r', line)
}

// operands records the symbols an operand list names.
func (s *scanner) operands(ops string, kind byte, line int) {
	for _, w := range identRe.FindAllString(stripStrings(ops), -1) {
		if s.f.lang == masm {
			w = strings.TrimPrefix(w, ".") // [ebx].POINT.x
		}
		if w == "" || isLocal(w) || operandWords[strings.ToLower(w)] {
			continue
		}
		s.f.uses = append(s.f.uses, use{s.owner, w, kind, line})
	}
}

// names splits a directive's symbol list: `a, b:function`, `x:PROC`.
func names(ops string) []string {
	var out []string
	for _, p := range strings.Split(ops, ",") {
		p = strings.TrimSpace(p)
		if i := strings.IndexAny(p, ": \t"); i >= 0 {
			p = p[:i]
		}
		if nameRe.MatchString(p) {
			out = append(out, p)
		}
	}
	return out
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'' || s[0] == '<') {
		end := s[0]
		if end == '<' {
			end = '>'
		}
		if i := strings.IndexByte(s[1:], end); i >= 0 {
			return s[1 : 1+i]
		}
	}
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

var nasmParam = regexp.MustCompile(`^%[1-9]:$`)

var labelRe = regexp.MustCompile(`^([A-Za-z_.?$@%][\w.?$@#~%]*)(::?)\s*(.*)$`)

func (s *scanner) nasmLine(code string, ln int) {
	if m := labelRe.FindStringSubmatch(code); m != nil && !strings.HasPrefix(code, "%") {
		name, rest := m[1], m[3]
		s.defineLabel(name, ln, rest)
		if rest == "" {
			return
		}
		code = rest
	}
	if strings.HasPrefix(code, "[") && strings.HasSuffix(code, "]") {
		code = strings.TrimSpace(code[1 : len(code)-1]) // [extern main], [bits 16]
	}
	head, ops := splitHead(code)
	lh := strings.ToLower(head)
	switch {
	case s.macro == nil && (lh == "cglobal" || lh == "cvisible"):
		// x86inc.asm (FFmpeg, x264, dav1d): a function, exported.
		if n := names(ops); len(n) > 0 {
			s.label(n[0], ln, kFunc)
			if s.last != nil {
				s.last.global = true
				s.last.sig = strings.TrimSpace(head + " " + ops)
			}
		}
		return
	case s.macro == nil && lh == "cextern":
		for _, n := range names(ops) {
			if _, ok := s.f.externs[n]; !ok {
				s.f.externs[n] = ln
			}
		}
		return
	case lh == "%macro" || lh == "%imacro":
		f := strings.Fields(ops)
		if len(f) > 0 && s.macro == nil {
			s.close(ln - 1)
			s.macro = s.add(f[0], kMacro, ln, strings.TrimSpace(head+" "+ops))
			if s.macro != nil {
				s.owner = s.macro.key
			}
		}
		return
	case lh == "%endmacro" || lh == "%endm":
		if s.macro != nil {
			s.macro.end = ln
		}
		s.macro, s.owner = nil, s.f.rel
		return
	case lh == "%include":
		if p := unquote(ops); p != "" {
			s.f.includes = append(s.f.includes, include{p, ln})
		}
		return
	case s.macro != nil && s.macro.key != "" && nasmParam.MatchString(lh):
		// %1: declares a label named by the invocation.
		s.declOf().proc = int(lh[1]-'0') - 1
		return
	case strings.HasPrefix(lh, "%"):
		return // other preprocessor directives
	case s.macro != nil:
		// A macro body: its uses are the macro's; its labels are per
		// expansion.
		if (lh == "global" || lh == "export") && s.macro.key != "" {
			for _, n := range strings.Split(ops, ",") {
				if n = strings.TrimSpace(n); len(n) >= 2 && n[0] == '%' && n[1] >= '1' && n[1] <= '9' {
					s.declOf().public = true
				}
			}
		}
		s.instrAs(lh, head, ops, ln)
		return
	case s.decls[declKey(nasm, head)] != nil:
		d := s.decls[declKey(nasm, head)]
		s.f.uses = append(s.f.uses, use{s.owner, head, 'm', ln})
		if args := splitArgs(ops); d.proc >= 0 && d.proc < len(args) && !isLocal(args[d.proc]) {
			s.label(args[d.proc], ln, kFunc)
			if s.last != nil && s.last.name == args[d.proc] {
				s.last.global = d.public
				s.last.sig = code
			}
		}
		return
	case lh == "struc":
		f := strings.Fields(ops)
		if len(f) > 0 {
			s.close(ln - 1)
			s.strc = s.add(f[0], kStruct, ln, "struc "+f[0])
			if s.strc != nil {
				s.owner = s.strc.key
			}
		}
		return
	case lh == "endstruc":
		if s.strc != nil {
			s.strc.end = ln
		}
		s.strc, s.owner = nil, s.f.rel
		return
	case lh == "global" || lh == "export":
		for _, n := range names(ops) {
			s.f.globals[n] = true
		}
		return
	case lh == "extern" || lh == "import" || lh == "common":
		for _, n := range names(ops) {
			if _, ok := s.f.externs[n]; !ok {
				s.f.externs[n] = ln
			}
		}
		return
	case lh == "section" || lh == "segment" || lh == "bits" || lh == "default" || lh == "cpu" || lh == "org" ||
		lh == "align" || lh == "alignb" || lh == "absolute" || lh == "use16" || lh == "use32" || lh == "use64" || lh == "[bits" ||
		strings.HasPrefix(lh, "["):
		return
	}
	if next, _ := splitHead(ops); s.strc != nil && dataDirs[strings.ToLower(next)] {
		s.field(head, ln, strings.ToLower(next)) // .y resd 1
		return
	}
	// A data label without a colon: `msg db "hi"`, `n equ 4`.
	if next, rest := splitHead(ops); head != "" && nameRe.MatchString(head) && !isLocal(head) {
		ln2 := strings.ToLower(next)
		if dataDirs[ln2] || ln2 == "equ" {
			kind := kData
			if ln2 == "equ" {
				kind = kConst
			}
			if s.strc != nil {
				s.field(head, ln, ln2)
				return
			}
			s.label(head, ln, kind)
			if kind == kData {
				s.instr(ln2, rest, ln)
			}
			return
		}
	}
	s.instrAs(lh, head, ops, ln)
}

// defineLabel handles `name:` in either dialect.
func (s *scanner) defineLabel(name string, ln int, rest string) {
	switch {
	case s.strc != nil && s.f.lang == nasm:
		next, _ := splitHead(rest)
		s.field(name, ln, strings.ToLower(next))
	case s.macro != nil || isLocal(name):
	case s.proc != nil:
		// MASM PROC labels are local to the PROC, except name::.
	default:
		kind := kCode
		switch next, _ := splitHead(rest); strings.ToLower(next) {
		case "equ", "=":
			kind = kConst
		}
		s.label(name, ln, kind)
	}
}

// field adds a struct field, keyed under its struct.
func (s *scanner) field(name string, ln int, dir string) {
	name = strings.TrimPrefix(name, ".")
	if s.strc == nil || !nameRe.MatchString(name) {
		return
	}
	k := s.strc.key + "." + name
	full := s.strc.name + "." + name
	if s.f.syms[full] != nil {
		return
	}
	x := &sym{key: k, name: full, kind: kField, parent: s.strc.key, line: ln, end: ln, summary: s.summary(), sig: dir, file: s.f}
	s.f.syms[full] = x
	s.f.order = append(s.f.order, x)
	s.strc.end = ln
}

func splitHead(code string) (string, string) {
	code = strings.TrimSpace(code)
	i := strings.IndexAny(code, " \t")
	if i < 0 {
		return code, ""
	}
	return code[:i], strings.TrimSpace(code[i+1:])
}

// masmLine scans a MASM line, and reports END, after which nothing is
// read.
func (s *scanner) masmLine(code string, ln int) bool {
	if m := labelRe.FindStringSubmatch(code); m != nil && !strings.Contains(m[1], "%") {
		if m[2] == "::" && s.proc != nil {
			s.f.globals[m[1]] = true
			if x := s.add(m[1], kCode, ln, ""); x != nil {
				x.global = true
			}
		} else {
			s.defineLabel(m[1], ln, m[3])
		}
		if m[3] == "" {
			return false
		}
		code = m[3]
	}
	head, ops := splitHead(code)
	lh := strings.ToLower(head)
	next, rest := splitHead(ops)
	ln2 := strings.ToLower(next)
	// Blocks inside a macro.
	if s.macro != nil {
		switch {
		case masmBlock[lh]:
			s.depth++
		case lh == "endm":
			if s.depth > 0 {
				s.depth--
				return false
			}
			s.macro.end = ln
			s.macro, s.owner = nil, s.f.rel
			return false
		case ln2 == "macro":
			s.depth++ // a nested macro definition
			return false
		case s.macro.key != "" && (ln2 == "proc" || ln2 == "endp") && slices.Contains(s.macro.params, lh):
			if ln2 == "proc" {
				s.declOf().proc = slices.Index(s.macro.params, lh)
			} else {
				s.declOf().end = slices.Index(s.macro.params, lh)
			}
			return false
		case s.macro.key != "" && lh == "public":
			for _, n := range names(ops) {
				if slices.Contains(s.macro.params, strings.ToLower(n)) {
					s.declOf().public = true
				}
			}
		}
		s.instrAs(lh, head, ops, ln)
		return false
	}
	// An invocation of a declaring macro: `procedure Foo,NEAR`.
	if d := s.decls[declKey(masm, head)]; d != nil {
		s.f.uses = append(s.f.uses, use{s.owner, head, 'm', ln})
		args := splitArgs(ops)
		if d.end >= 0 && d.end < len(args) && s.proc != nil {
			s.proc.end = ln
			s.proc, s.owner = nil, s.f.rel
		}
		if d.proc >= 0 && d.proc < len(args) {
			s.close(ln - 1)
			if s.proc = s.add(args[d.proc], kFunc, ln, code); s.proc != nil {
				s.owner = s.proc.key
				s.proc.global = d.public
			}
		}
		return false
	}
	switch lh {
	case "end":
		return true
	case "public":
		for _, n := range names(ops) {
			s.f.globals[n] = true
		}
		return false
	case "extrn", "extern", "externdef":
		for _, n := range names(ops) {
			if _, ok := s.f.externs[n]; !ok {
				s.f.externs[n] = ln
			}
		}
		return false
	case "include":
		if p := unquote(ops); p != "" {
			s.f.includes = append(s.f.includes, include{p, ln})
		}
		return false
	case "includelib", "option", "assume", "align", "even", "org", "title", "subtitle", "page", ".list", ".nolist":
		return false
	}
	if strings.HasPrefix(lh, ".") || strings.HasPrefix(lh, "if") || strings.HasPrefix(lh, "else") || lh == "endif" {
		return false // .model, .code, .data, conditionals
	}
	if nameRe.MatchString(head) {
		switch ln2 {
		case "proc":
			s.close(ln - 1)
			s.proc = s.add(head, kFunc, ln, strings.TrimSpace(head+" "+ops))
			if s.proc != nil {
				s.owner = s.proc.key
				s.proc.global = !strings.Contains(strings.ToLower(rest), "private")
			}
			return false
		case "endp":
			if s.proc != nil {
				s.proc.end = ln
			}
			s.proc, s.owner = nil, s.f.rel
			return false
		case "proto":
			if _, ok := s.f.externs[head]; !ok {
				s.f.externs[head] = ln
			}
			return false
		case "macro":
			s.close(ln - 1)
			s.macro = s.add(head, kMacro, ln, strings.TrimSpace(head+" MACRO "+rest))
			s.depth = 0
			if s.macro != nil {
				for _, p := range names(rest) {
					s.macro.params = append(s.macro.params, strings.ToLower(p))
				}
				s.owner = s.macro.key
			} else {
				s.macro = &sym{} // a duplicate: skip its body
			}
			return false
		case "struct", "struc", "union", "record":
			if s.strc == nil {
				s.close(ln - 1)
				s.strc = s.add(head, kStruct, ln, head+" "+strings.ToUpper(ln2))
				if s.strc != nil {
					s.owner = s.strc.key
				}
			}
			return false
		case "ends":
			if s.strc != nil && strings.EqualFold(s.strc.name, head) {
				s.strc.end = ln
				s.strc, s.owner = nil, s.f.rel
			}
			return false // or a SEGMENT's end
		case "segment", "group", "typedef", "textequ", "catstr", "substr", "sizestr", "instr":
			return false
		case "equ", "=":
			if s.strc == nil && s.proc == nil {
				s.label(head, ln, kConst)
				s.last = nil
			}
			return false
		case "label":
			if s.proc == nil {
				kind := kData
				if strings.EqualFold(strings.Fields(rest + " x")[0], "near") || strings.EqualFold(strings.Fields(rest + " x")[0], "proc") {
					kind = kCode
				}
				s.label(head, ln, kind)
			}
			return false
		}
		if s.strc != nil && ln2 != "" {
			s.field(head, ln, ln2)
			if !dataDirs[ln2] {
				s.f.uses = append(s.f.uses, use{s.strc.key, next, 't', ln})
			}
			return false
		}
		if dataDirs[ln2] && s.proc == nil {
			s.label(head, ln, kData)
			s.instr(ln2, rest, ln)
			return false
		}
		if dataDirs[ln2] {
			return false // a PROC's LOCAL-like data
		}
	}
	if lh == "local" || lh == "uses" {
		return false
	}
	s.instrAs(lh, head, ops, ln)
	// `name StructType <...>`: a struct instance, resolved later.
	if s.proc == nil && nameRe.MatchString(head) && next != "" && nameRe.MatchString(next) &&
		(strings.HasPrefix(rest, "<") || strings.HasPrefix(rest, "{") || rest == "?" || strings.HasPrefix(rest, "dup")) {
		s.f.uses = append(s.f.uses, use{s.f.rel, head, 'd', ln}, use{s.f.rel + "::" + head, next, 't', ln})
	}
	return false
}

// splitArgs are a macro invocation's comma-separated arguments.
func splitArgs(ops string) []string {
	var out []string
	for _, a := range strings.Split(ops, ",") {
		out = append(out, strings.TrimSpace(a))
	}
	return out
}
