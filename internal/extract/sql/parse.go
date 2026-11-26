package sql

import (
	"strings"
)

// qname is a possibly schema-qualified object name, normalised.
type qname struct {
	schema, name string // schema is "" when not written
	line         int
}

// schemaOr is the name's schema, PostgreSQL's default "public" when none is
// written.
func (q qname) schemaOr() string {
	if q.schema == "" {
		return "public"
	}
	return q.schema
}

func (q qname) qual() string { return q.schemaOr() + "." + q.name }

// def is a node a statement defines.
type def struct {
	kind   string
	name   string
	schema string // the schema the node is in
	qual   string // the key's suffix and the qualified name
	parent qname  // a field's table, an enum member's type, an index's, trigger's or policy's table
	sig    string
	sum    string
	start  int
	end    int
	attrs  map[string]any
	key    string // set when the file is emitted
}

// Targets of a use.
const (
	tRel   = iota // a table or view
	tFn           // a function or procedure
	tCol          // a column of a table (silently none when unknown)
	tFK           // a foreign key: the column when known, else the table's primary key, else the table
	tShape        // a table used as a row type, edge only when it resolves
	tType         // a type or domain, edge only when it resolves
)

// use is a reference from a node (or the file) to a name, resolved against
// the corpus once every file is parsed.
type use struct {
	owner int // index in defs; -1 is the file
	// ownerCol, when set, is a column of a table possibly defined in
	// another file (ALTER TABLE ... ADD FOREIGN KEY); the owner is that
	// column's node, falling back to owner.
	ownerCol *colRef
	kind     string
	target   int
	q        qname
	col      string
	line     int
}

type colRef struct {
	table qname
	col   string
}

// fileParse is one file's statements, analysed.
type fileParse struct {
	path     string
	lines    int
	summary  string
	defs     []def
	uses     []use
	comments map[string]string // COMMENT ON text by group and qualified name
	pks      []colRef          // single-column primary keys declared here
	queries  []int             // defs that are sqlc queries
}

type parser struct {
	f     *fileParse
	index map[string]int // group + "\x00" + qual -> def
}

// group is the namespace a kind's names share within a file: definitions
// in one group with one qualified name merge (overloads, re-creations).
func group(kind string) string {
	switch kind {
	case "table", "view", "sequence", "index":
		return "rel"
	case "function", "procedure":
		return "fn"
	}
	return kind
}

func parseFile(rel string, src string) *fileParse {
	toks := lex(src, 1)
	lines := strings.Count(src, "\n")
	if len(src) > 0 && !strings.HasSuffix(src, "\n") || lines == 0 {
		lines++
	}
	f := &fileParse{path: rel, lines: lines, comments: map[string]string{}}
	p := &parser{f: f, index: map[string]int{}}
	stmts, sum := split(toks)
	f.summary = sum
	for _, s := range stmts {
		p.statement(s)
	}
	for i := range f.defs {
		d := &f.defs[i]
		if c, ok := f.comments[group(d.kind)+"\x00"+d.qual]; ok {
			d.sum = c
		}
	}
	return f
}

// add records a definition, merging it into an earlier one of the same
// group and qualified name; it returns the definition's index.
func (p *parser) add(d def) int {
	if d.schema == "" && d.parent.name != "" {
		d.schema = d.parent.schemaOr()
	}
	id := group(d.kind) + "\x00" + d.qual
	if d.kind == "query" {
		id = "query\x00" + d.name
	}
	if i, ok := p.index[id]; ok {
		if p.f.defs[i].sum == "" {
			p.f.defs[i].sum = d.sum
		}
		return i
	}
	p.index[id] = len(p.f.defs)
	p.f.defs = append(p.f.defs, d)
	return len(p.f.defs) - 1
}

func (p *parser) use(u use) { p.f.uses = append(p.f.uses, u) }

func span(toks []token) (int, int) { return toks[0].line, toks[len(toks)-1].endLine }

func (p *parser) statement(s stmt) {
	t := s.toks
	if s.query != nil {
		_, end := span(t)
		i := p.add(def{kind: "query", name: s.query.name, qual: s.query.name, sig: s.query.name + " :" + s.query.cmd,
			sum: s.query.summary, start: s.query.line, end: end})
		p.f.queries = append(p.f.queries, i)
		if t[0].kw("do") {
			p.do(t, i)
		} else {
			p.scan(t, i, scanCtx{})
		}
		return
	}
	switch {
	case t[0].kw("create"):
		p.create(s)
	case t[0].kw("alter") && len(t) > 1 && t[1].kw("table"):
		p.alterTable(t)
	case t[0].kw("comment"):
		p.comment(t)
	case t[0].kw("do"):
		p.do(t, -1)
	case kwIn(t[0], "select", "insert", "update", "delete", "with", "truncate", "merge", "values", "table",
		"call", "lock", "refresh", "copy", "explain", "perform", "execute"):
		p.scan(t, -1, scanCtx{})
	}
}

func kwIn(t token, ws ...string) bool {
	for _, w := range ws {
		if t.kw(w) {
			return true
		}
	}
	return false
}

// at is toks[i], or a zero token past the end.
func at(toks []token, i int) token {
	if i < 0 || i >= len(toks) {
		return token{kind: tOp}
	}
	return toks[i]
}

func skipIfNotExists(t []token, i int) int {
	if at(t, i).kw("if") && at(t, i+1).kw("not") && at(t, i+2).kw("exists") {
		return i + 3
	}
	if at(t, i).kw("if") && at(t, i+1).kw("exists") {
		return i + 2
	}
	return i
}

// readName reads a name at toks[i]: an identifier, optionally qualified
// (schema.name, or database.schema.name). It returns the index after it.
func readName(toks []token, i int) (qname, int, bool) {
	if !at(toks, i).isName() {
		return qname{}, i, false
	}
	parts := []string{toks[i].text}
	line := toks[i].line
	j := i + 1
	for at(toks, j).op(".") && at(toks, j+1).kind == tIdent {
		parts = append(parts, toks[j+1].text)
		j += 2
	}
	q := qname{name: parts[len(parts)-1], line: line}
	if len(parts) > 1 {
		q.schema = parts[len(parts)-2]
	}
	return q, j, true
}

// matchParen is the index of the parenthesis closing the one at toks[i],
// or len(toks) when it is unclosed.
func matchParen(toks []token, i int) int {
	depth := 0
	for j := i; j < len(toks); j++ {
		switch {
		case toks[j].op("("), toks[j].op("["):
			depth++
		case toks[j].op(")"), toks[j].op("]"):
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return len(toks)
}

// splitCommas splits toks at top-level commas.
func splitCommas(toks []token) [][]token {
	var out [][]token
	depth, from := 0, 0
	for i, t := range toks {
		switch {
		case t.op("("), t.op("["):
			depth++
		case t.op(")"), t.op("]"):
			depth--
		case t.op(",") && depth == 0:
			if i > from {
				out = append(out, toks[from:i])
			}
			from = i + 1
		}
	}
	if from < len(toks) {
		out = append(out, toks[from:])
	}
	return out
}

// untilKw is the index of the first top-level token among the keywords,
// or len(toks).
func untilKw(toks []token, kws ...string) int {
	depth := 0
	for i, t := range toks {
		switch {
		case t.op("("), t.op("["):
			depth++
		case t.op(")"), t.op("]"):
			depth--
		case depth == 0 && kwIn(t, kws...):
			return i
		}
	}
	return len(toks)
}

// render is tokens as signature text: source spelling, single-spaced,
// string and dollar-quoted bodies elided.
func render(toks []token) string {
	var b strings.Builder
	var prev token
	for i, t := range toks {
		s := t.raw
		switch t.kind {
		case tDollar:
			s = "$$…$$"
		case tString:
			if len(s) > 40 {
				s = "'…'"
			}
		}
		if i > 0 && space(prev, t) {
			b.WriteByte(' ')
		}
		b.WriteString(s)
		prev = t
		if b.Len() > 2*maxSignature {
			break
		}
	}
	return b.String()
}

func space(a, b token) bool {
	switch {
	case a.op("("), a.op("["), a.op("."), a.op("::"), a.op("%"):
		return false
	case b.op(")"), b.op("]"), b.op(","), b.op("."), b.op("::"), b.op("%"), b.op(";"):
		return false
	case b.op("(") && (a.kind == tIdent && !reserved[a.text] || a.quoted):
		return false
	case b.op("["):
		return false
	}
	return true
}

// create handles CREATE statements.
func (p *parser) create(s stmt) {
	t := s.toks
	i := 1
	unique, materialized := false, false
	for i < len(t) {
		switch {
		case t[i].kw("or") && at(t, i+1).kw("replace"):
			i += 2
			continue
		case kwIn(t[i], "temp", "temporary", "unlogged", "global", "local", "recursive", "constraint", "trusted", "procedural"):
			i++
			continue
		case t[i].kw("unique"):
			unique = true
			i++
			continue
		case t[i].kw("materialized"):
			materialized = true
			i++
			continue
		}
		break
	}
	switch kw := at(t, i); {
	case kw.kw("table"):
		p.createTable(s, i+1)
	case kw.kw("view"):
		p.createView(s, i+1, materialized)
	case kw.kw("function"), kw.kw("procedure"):
		p.createFunction(s, i+1, kw.text)
	case kw.kw("type"):
		p.createType(s, i+1)
	case kw.kw("domain"):
		p.createDomain(s, i+1)
	case kw.kw("index"):
		p.createIndex(s, i+1, unique)
	case kw.kw("trigger"):
		p.createTrigger(s, i+1)
	case kw.kw("policy"):
		p.createPolicy(s, i+1)
	case kw.kw("sequence"):
		p.createSequence(s, i+1)
	}
}

// tableConstraint words start a table constraint.
var tableConstraint = []string{"constraint", "primary", "unique", "check", "foreign", "exclude"}

func (p *parser) createTable(s stmt, i int) {
	t := s.toks
	i = skipIfNotExists(t, i)
	q, j, ok := readName(t, i)
	if !ok {
		return
	}
	start, end := span(t)
	ti := p.add(def{kind: "table", name: q.name, qual: q.qual(), schema: q.schemaOr(), sum: s.lead, start: start, end: end})
	var cols []string
	if at(t, j).kw("partition") && at(t, j+1).kw("of") {
		if par, k, ok := readName(t, j+2); ok {
			p.use(use{owner: ti, kind: "references", target: tRel, q: par, line: par.line})
			j = k
		}
	}
	if at(t, j).kw("of") {
		j += 2 // OF type_name
	}
	if at(t, j).op("(") {
		e := matchParen(t, j)
		for _, el := range splitCommas(t[j+1 : min(e, len(t))]) {
			if c := p.tableElement(el, q, ti); c != "" {
				cols = append(cols, c)
			}
		}
		j = e + 1
	}
	rest := t[min(j, len(t)):]
	for k := 0; k+1 < len(rest); k++ {
		if rest[k].kw("inherits") && rest[k+1].op("(") {
			e := matchParen(rest, k+1)
			for _, el := range splitCommas(rest[k+2 : min(e, len(rest))]) {
				if par, _, ok := readName(el, 0); ok {
					p.use(use{owner: ti, kind: "references", target: tRel, q: par, line: par.line})
				}
			}
		}
	}
	p.scan(rest, ti, scanCtx{table: &q})
	name := render(t[i:min(j, len(t))])
	if k := strings.IndexByte(name, '('); k >= 0 {
		name = strings.TrimSpace(name[:k])
	}
	if d := &p.f.defs[ti]; d.sig == "" {
		d.sig = "TABLE " + name + " (" + strings.Join(cols, ", ") + ")"
	}
}

// tableElement handles a column definition or table constraint; it returns
// the column's name, or "".
func (p *parser) tableElement(el []token, table qname, ti int) string {
	if len(el) == 0 {
		return ""
	}
	if el[0].kw("like") {
		if src, _, ok := readName(el, 1); ok {
			p.use(use{owner: ti, kind: "references", target: tRel, q: src, line: src.line})
		}
		return ""
	}
	if kwIn(el[0], tableConstraint...) {
		p.constraint(el, table, ti)
		return ""
	}
	if el[0].kind != tIdent {
		return ""
	}
	p.column(el, table)
	return el[0].raw
}

// column defines a column from its definition (name type constraints...).
func (p *parser) column(el []token, table qname) {
	name := el[0]
	typeEnd := 1 + untilKw(el[1:], "constraint", "not", "null", "default", "primary", "unique", "check",
		"references", "generated", "collate", "deferrable", "initially")
	start, end := span(el)
	sig := name.raw
	if typeEnd > 1 {
		sig += " " + render(el[1:typeEnd])
	}
	ci := p.add(def{kind: "field", name: name.text, qual: table.qual() + "." + name.text, parent: table,
		sig: sig, start: start, end: end})
	if tq, n, ok := readName(el, 1); ok && (n == typeEnd || at(el, n).op("[")) {
		p.use(use{owner: ci, kind: "references", target: tType, q: tq, line: tq.line})
	}
	for k := typeEnd; k+1 < len(el); k++ {
		if el[k].kw("primary") && el[k+1].kw("key") {
			p.f.pks = append(p.f.pks, colRef{table, name.text})
		}
	}
	p.scan(el[typeEnd:], ci, scanCtx{table: &table})
}

// constraint handles a table constraint, in CREATE TABLE (owner ti) or
// ALTER TABLE ... ADD (ti -1).
func (p *parser) constraint(el []token, table qname, ti int) {
	k := 0
	if el[0].kw("constraint") {
		k = 2
	}
	switch {
	case at(el, k).kw("primary") && at(el, k+1).kw("key") && at(el, k+2).op("("):
		e := matchParen(el, k+2)
		if cols := splitCommas(el[k+3 : min(e, len(el))]); len(cols) == 1 && len(cols[0]) == 1 {
			p.f.pks = append(p.f.pks, colRef{table, cols[0][0].text})
		}
	case at(el, k).kw("foreign") && at(el, k+1).kw("key") && at(el, k+2).op("("):
		e := matchParen(el, k+2)
		local := splitCommas(el[k+3 : min(e, len(el))])
		r := e + 1
		if !at(el, r).kw("references") {
			return
		}
		dst, j, ok := readName(el, r+1)
		if !ok {
			return
		}
		var remote [][]token
		if at(el, j).op("(") {
			e2 := matchParen(el, j)
			remote = splitCommas(el[j+1 : min(e2, len(el))])
		}
		for n, lc := range local {
			if len(lc) != 1 || lc[0].kind != tIdent {
				continue
			}
			rc := ""
			if n < len(remote) && len(remote[n]) == 1 {
				rc = remote[n][0].text
			} else if len(remote) > 0 {
				continue
			}
			u := use{owner: ti, kind: "references", target: tFK, q: dst, col: rc, line: dst.line}
			if fi, ok := p.index["field\x00"+table.qual()+"."+lc[0].text]; ok {
				u.owner = fi
			} else {
				u.ownerCol = &colRef{table, lc[0].text}
			}
			p.use(u)
		}
		return
	}
	p.scan(el[k:], ti, scanCtx{table: &table})
}

func (p *parser) alterTable(t []token) {
	i := skipIfNotExists(t, 2)
	if at(t, i).kw("only") {
		i++
	}
	q, j, ok := readName(t, i)
	if !ok {
		return
	}
	p.use(use{owner: -1, kind: "references", target: tRel, q: q, line: q.line})
	if at(t, j).op("*") {
		j++
	}
	for _, a := range splitCommas(t[j:]) {
		if !a[0].kw("add") {
			p.scan(a, -1, scanCtx{table: &q})
			continue
		}
		k := 1
		if at(a, k).kw("column") {
			k++
		}
		k = skipIfNotExists(a, k)
		switch {
		case k >= len(a):
		case kwIn(a[k], tableConstraint...):
			p.constraint(a[k:], q, -1)
		case a[k].kind == tIdent:
			p.column(a[k:], q)
		}
	}
}

func (p *parser) createView(s stmt, i int, materialized bool) {
	t := s.toks
	i = skipIfNotExists(t, i)
	q, j, ok := readName(t, i)
	if !ok {
		return
	}
	if at(t, j).op("(") {
		j = matchParen(t, j) + 1
	}
	kind := "VIEW "
	var attrs map[string]any
	if materialized {
		kind, attrs = "MATERIALIZED VIEW ", map[string]any{"materialized": true}
	}
	start, end := span(t)
	vi := p.add(def{kind: "view", name: q.name, qual: q.qual(), schema: q.schemaOr(), sig: kind + render(t[i:min(j, len(t))]),
		sum: s.lead, start: start, end: end, attrs: attrs})
	if a := untilKw(t[min(j, len(t)):], "as"); j+a < len(t) {
		p.scan(t[j+a+1:], vi, scanCtx{})
	}
}

// functionOption words end a function's RETURNS clause.
var functionOption = []string{"language", "as", "immutable", "stable", "volatile", "strict", "security", "cost",
	"rows", "parallel", "set", "window", "leakproof", "called", "return", "begin", "support", "transform",
	"external", "not", "returns"}

func (p *parser) createFunction(s stmt, i int, kind string) {
	t := s.toks
	q, j, ok := readName(t, i)
	if !ok || !at(t, j).op("(") {
		return
	}
	e := matchParen(t, j)
	args := t[j+1 : min(e, len(t))]
	locals := map[string]bool{}
	var argSig []string
	for _, a := range splitCommas(args) {
		if d := untilKw(a, "default"); d < len(a) {
			a = a[:d]
		}
		for d, tk := range a {
			if tk.op("=") {
				a = a[:d]
				break
			}
		}
		if len(a) == 0 {
			continue
		}
		argSig = append(argSig, render(a))
		n := a
		if kwIn(n[0], "in", "out", "inout", "variadic") {
			n = n[1:]
		}
		if len(n) >= 2 && n[0].kind == tIdent {
			locals[n[0].text] = true
		}
	}
	sig := strings.ToUpper(kind) + " " + render(t[i:j]) + "(" + strings.Join(argSig, ", ") + ")"
	rest := t[min(e+1, len(t)):]
	var ret []token
	if r := untilKw(rest, "returns"); r < len(rest) {
		n := untilKw(rest[r+1:], functionOption...)
		ret = rest[r+1 : r+1+n]
		sig += " RETURNS " + render(ret)
	}
	start, end := span(t)
	fi := p.add(def{kind: kind, name: q.name, qual: q.qual(), schema: q.schemaOr(), sig: sig, sum: s.lead, start: start, end: end})
	if len(ret) > 0 {
		r := ret
		if r[0].kw("setof") {
			r = r[1:]
		}
		if rq, n, ok := readName(r, 0); ok && n == len(r) {
			p.use(use{owner: fi, kind: "references", target: tShape, q: rq, line: rq.line})
		}
	}
	lang := ""
	if l := untilKw(rest, "language"); l+1 < len(rest) {
		lang = lower(rest[l+1].text)
	}
	scanned := append([]token(nil), args...)
	for k := 0; k < len(rest); k++ {
		tk := rest[k]
		if (tk.kind == tString || tk.kind == tDollar) && at(rest, k-1).kw("as") {
			if !at(rest, k+1).op(",") && (lang == "" || lang == "sql" || lang == "plpgsql") {
				scanned = append(scanned, code(tk)...)
			}
			continue
		}
		scanned = append(scanned, tk)
	}
	p.scan(scanned, fi, scanCtx{locals: locals})
}

// code is the statement tokens inside a string or dollar-quoted body.
func code(body token) []token {
	var out []token
	for _, t := range lex(body.text, body.line) {
		if t.kind != tComment {
			out = append(out, t)
		}
	}
	return out
}

func (p *parser) do(t []token, owner int) {
	lang := ""
	if l := untilKw(t, "language"); l+1 < len(t) {
		lang = lower(t[l+1].text)
	}
	if lang != "" && lang != "plpgsql" && lang != "sql" {
		return
	}
	for _, tk := range t {
		if tk.kind == tDollar || tk.kind == tString {
			p.scan(code(tk), owner, scanCtx{})
			return
		}
	}
}

func (p *parser) createType(s stmt, i int) {
	t := s.toks
	q, j, ok := readName(t, i)
	if !ok {
		return
	}
	start, end := span(t)
	ti := p.add(def{kind: "type", name: q.name, qual: q.qual(), schema: q.schemaOr(), sig: "TYPE " + render(t[i:]), sum: s.lead,
		start: start, end: end})
	if at(t, j).kw("as") && at(t, j+1).kw("enum") && at(t, j+2).op("(") {
		p.f.defs[ti].attrs = map[string]any{"enum": true}
		e := matchParen(t, j+2)
		for _, l := range t[j+3 : min(e, len(t))] {
			if l.kind == tString && l.text != "" {
				p.add(def{kind: "enum_member", name: l.text, qual: q.qual() + "." + l.text, parent: q,
					sig: l.raw, start: l.line, end: l.endLine})
			}
		}
	}
}

func (p *parser) createDomain(s stmt, i int) {
	t := s.toks
	q, j, ok := readName(t, i)
	if !ok {
		return
	}
	n := j + untilKw(t[j:], "constraint", "check", "not", "null", "default", "collate")
	start, end := span(t)
	di := p.add(def{kind: "type", name: q.name, qual: q.qual(), schema: q.schemaOr(), sig: "DOMAIN " + render(t[i:n]), sum: s.lead,
		start: start, end: end, attrs: map[string]any{"domain": true}})
	p.scan(t[n:], di, scanCtx{})
}

func (p *parser) createIndex(s stmt, i int, unique bool) {
	t := s.toks
	from := i - 1
	if unique {
		from--
	}
	if at(t, i).kw("concurrently") {
		i++
	}
	i = skipIfNotExists(t, i)
	var name qname
	if !at(t, i).kw("on") {
		var ok bool
		if name, i, ok = readName(t, i); !ok {
			return
		}
	}
	if !at(t, i).kw("on") {
		return
	}
	i++
	if at(t, i).kw("only") {
		i++
	}
	table, j, ok := readName(t, i)
	if !ok {
		return
	}
	owner := -1
	if name.name != "" {
		sigEnd := j
		if at(t, j).kw("using") {
			sigEnd += 2
		}
		if at(t, sigEnd).op("(") {
			sigEnd = matchParen(t, sigEnd) + 1
		}
		start, end := span(t)
		owner = p.add(def{kind: "index", name: name.name, qual: table.schemaOr() + "." + name.name, parent: table,
			sig: render(t[from:min(sigEnd, len(t))]), sum: s.lead, start: start, end: end})
	}
	p.use(use{owner: owner, kind: "references", target: tRel, q: table, line: table.line})
	rest := t[j:]
	for k, tk := range rest {
		if tk.kind == tIdent && !at(rest, k+1).op("(") && !at(rest, k-1).kw("using") && !at(rest, k-1).op(".") &&
			!at(rest, k+1).op(".") {
			p.use(use{owner: owner, kind: "references", target: tCol, q: table, col: tk.text, line: tk.line})
		}
	}
	p.scan(rest, owner, scanCtx{table: &table})
}

func (p *parser) createTrigger(s stmt, i int) {
	t := s.toks
	name := at(t, i)
	if !name.isName() {
		return
	}
	on := i + 1 + untilKw(t[i+1:], "on")
	table, j, ok := readName(t, on+1)
	if !ok {
		return
	}
	start, end := span(t)
	ti := p.add(def{kind: "trigger", name: name.text, qual: table.qual() + "." + name.text, parent: table,
		sig: "TRIGGER " + render(t[i:j]), sum: s.lead, start: start, end: end})
	p.use(use{owner: ti, kind: "references", target: tRel, q: table, line: table.line})
	p.scan(t[j:], ti, scanCtx{table: &table})
}

func (p *parser) createPolicy(s stmt, i int) {
	t := s.toks
	name := at(t, i)
	if !name.isName() || !at(t, i+1).kw("on") {
		return
	}
	table, j, ok := readName(t, i+2)
	if !ok {
		return
	}
	n := j + untilKw(t[j:], "using", "with")
	start, end := span(t)
	pi := p.add(def{kind: "policy", name: name.text, qual: table.qual() + "." + name.text, parent: table,
		sig: "POLICY " + render(t[i:n]), sum: s.lead, start: start, end: end})
	p.use(use{owner: pi, kind: "references", target: tRel, q: table, line: table.line})
	p.scan(t[j:], pi, scanCtx{table: &table})
}

func (p *parser) createSequence(s stmt, i int) {
	t := s.toks
	i = skipIfNotExists(t, i)
	q, j, ok := readName(t, i)
	if !ok {
		return
	}
	start, end := span(t)
	si := p.add(def{kind: "sequence", name: q.name, qual: q.qual(), schema: q.schemaOr(), sig: "SEQUENCE " + render(t[i:j]), sum: s.lead,
		start: start, end: end})
	for k := j; k+2 < len(t); k++ {
		if t[k].kw("owned") && t[k+1].kw("by") {
			if c, _, ok := readName(t, k+2); ok && c.schema != "" {
				var tb qname
				parts := chain(t, k+2)
				tb.name, tb.line = parts[len(parts)-2], c.line
				if len(parts) > 2 {
					tb.schema = parts[len(parts)-3]
				}
				p.use(use{owner: si, kind: "references", target: tCol, q: tb, col: c.name, line: c.line})
				p.use(use{owner: si, kind: "references", target: tRel, q: tb, line: c.line})
			}
		}
	}
}

// chain is the dotted identifier parts starting at toks[i].
func chain(toks []token, i int) []string {
	var parts []string
	if at(toks, i).kind != tIdent {
		return nil
	}
	parts = append(parts, toks[i].text)
	for j := i + 1; at(toks, j).op(".") && at(toks, j+1).kind == tIdent; j += 2 {
		parts = append(parts, toks[j+1].text)
	}
	return parts
}

// comment records COMMENT ON text, which becomes the summary of a node
// defined in the same file.
func (p *parser) comment(t []token) {
	if !at(t, 1).kw("on") {
		return
	}
	is := untilKw(t, "is")
	if is+1 >= len(t) || t[is+1].kind != tString {
		return
	}
	text := strings.Join(strings.Fields(t[is+1].text), " ")
	i := 2
	g := ""
	switch {
	case kwIn(at(t, i), "table", "view", "sequence", "index"):
		g = "rel"
	case at(t, i).kw("materialized") || at(t, i).kw("foreign"):
		g, i = "rel", i+1
	case kwIn(at(t, i), "function", "procedure"):
		g = "fn"
	case kwIn(at(t, i), "type", "domain"):
		g = "type"
	case at(t, i).kw("column"):
		parts := chain(t, i+1)
		if len(parts) < 2 {
			return
		}
		tb := qname{name: parts[len(parts)-2]}
		if len(parts) > 2 {
			tb.schema = parts[len(parts)-3]
		}
		p.f.comments["field\x00"+tb.qual()+"."+parts[len(parts)-1]] = text
		return
	case kwIn(at(t, i), "trigger", "policy"):
		name := at(t, i+1)
		if !at(t, i+2).kw("on") {
			return
		}
		if tb, _, ok := readName(t, i+3); ok {
			p.f.comments[at(t, i).text+"\x00"+tb.qual()+"."+name.text] = text
		}
		return
	default:
		return
	}
	if q, _, ok := readName(t, i+1); ok {
		p.f.comments[g+"\x00"+q.qual()] = text
	}
}

// scanCtx is what a scan knows besides its tokens.
type scanCtx struct {
	table  *qname          // the statement's table (policy, trigger, index, column)
	locals map[string]bool // function parameters
}

// scan records the tables, columns and functions a statement's tokens use,
// as uses from owner. Names in table positions (FROM, JOIN, INTO, UPDATE,
// TABLE, TRUNCATE, REFERENCES, USING) are tables, except CTE names and
// PL/pgSQL variables; name( is a call; table.column is a column when table
// is one of the statement's tables, not an alias.
func (p *parser) scan(toks []token, owner int, ctx scanCtx) {
	n := len(toks)
	if n == 0 {
		return
	}
	ctes := cteNames(toks)
	locals := declared(toks)
	for k := range ctx.locals {
		locals[k] = true
	}
	tables, aliases := map[string]bool{}, map[string]bool{}
	if ctx.table != nil {
		tables[ctx.table.name] = true
	}
	used := make([]bool, n)
	ref := func(q qname, target int) {
		p.use(use{owner: owner, kind: "references", target: target, q: q, line: q.line})
	}
	// rels reads table names at toks[k]: one, or a comma-separated list.
	// calls allows function calls in the list (FROM, JOIN). It returns the
	// index after the last name and that name.
	rels := func(k int, list, calls bool) (int, qname) {
		var last qname
		for k < n {
			for at(toks, k).kw("only") || at(toks, k).kw("lateral") {
				k++
			}
			if at(toks, k).op("(") {
				if !calls {
					return k, last
				}
				k = matchParen(toks, k) + 1
			} else {
				q, j, ok := readName(toks, k)
				if !ok {
					return k, last
				}
				for x := k; x < j; x++ {
					used[x] = true
				}
				switch {
				case at(toks, j).op("(") && calls:
					p.use(use{owner: owner, kind: "calls", target: tFn, q: q, line: q.line})
					j = matchParen(toks, j) + 1
				case q.schema == "" && (ctes[q.name] || locals[q.name]):
				default:
					ref(q, tRel)
					tables[q.name] = true
					last = q
				}
				k = j
			}
			if at(toks, k).op("*") {
				k++
			}
			if at(toks, k).kw("as") {
				k++
			}
			if at(toks, k).isName() && !at(toks, k+1).op(".") {
				aliases[toks[k].text] = true
				k++
			}
			if !list || !at(toks, k).op(",") {
				return k, last
			}
			k++
		}
		return k, last
	}
	for i := 0; i < n; i++ {
		t := toks[i]
		if used[i] {
			continue
		}
		switch {
		case t.kw("from") && !at(toks, i-1).kw("distinct"):
			rels(i+1, true, true)
		case t.kw("join"):
			rels(i+1, false, true)
		case t.kw("into"):
			k := i + 1
			for kwIn(at(toks, k), "strict", "temp", "temporary", "unlogged", "table") {
				k++
			}
			j, q := rels(k, false, false)
			if at(toks, i-1).kw("insert") && q.name != "" && at(toks, j).op("(") {
				e := matchParen(toks, j)
				for _, c := range splitCommas(toks[j+1 : min(e, n)]) {
					if len(c) == 1 && c[0].kind == tIdent {
						p.use(use{owner: owner, kind: "references", target: tCol, q: q, col: c[0].text, line: c[0].line})
					}
				}
			}
		case t.kw("update"), t.kw("table") && !at(toks, i+1).op("("):
			rels(i+1, false, false)
		case t.kw("truncate"):
			k := i + 1
			if at(toks, k).kw("table") {
				k++
			}
			rels(k, true, false)
		case t.kw("refresh"):
			k := i + 1
			for kwIn(at(toks, k), "materialized", "view", "concurrently") {
				k++
			}
			rels(k, false, false)
		case t.kw("using") && at(toks, i+1).isName():
			if _, j, _ := readName(toks, i+1); !at(toks, j).op("(") {
				rels(i+1, false, false)
			}
		case t.kw("references"):
			q, j, ok := readName(toks, i+1)
			if !ok {
				continue
			}
			for x := i + 1; x < j; x++ {
				used[x] = true
			}
			col := ""
			if at(toks, j).op("(") {
				if e := matchParen(toks, j); e == j+2 && toks[j+1].kind == tIdent {
					col = toks[j+1].text
				}
			}
			p.use(use{owner: owner, kind: "references", target: tFK, q: q, col: col, line: q.line})
		case t.op("%") && (at(toks, i+1).kw("rowtype") || at(toks, i+1).kw("type")):
			var parts []string
			for k := i - 1; k >= 0 && toks[k].kind == tIdent; k -= 2 {
				parts = append([]string{toks[k].text}, parts...)
				if !at(toks, k-1).op(".") {
					break
				}
			}
			switch {
			case toks[i+1].text == "rowtype" && len(parts) >= 1:
				q := qname{name: parts[len(parts)-1], line: t.line}
				if len(parts) > 1 {
					q.schema = parts[len(parts)-2]
				}
				if q.schema != "" || !ctes[q.name] && !locals[q.name] {
					ref(q, tRel)
				}
			case toks[i+1].text == "type" && len(parts) >= 2:
				q := qname{name: parts[len(parts)-2], line: t.line}
				if len(parts) > 2 {
					q.schema = parts[len(parts)-3]
				}
				if !locals[q.name] {
					p.use(use{owner: owner, kind: "references", target: tCol, q: q, col: parts[len(parts)-1], line: t.line})
				}
			}
			used[i+1] = true
		}
	}
	for i := 0; i < n; i++ {
		t := toks[i]
		if used[i] || t.kind != tIdent || at(toks, i-1).op(".") && at(toks, i-2).kind == tIdent && !used[i-2] && !at(toks, i+1).op("(") {
			continue
		}
		if at(toks, i+1).op("(") {
			if at(toks, i-1).op("::") || kwIn(at(toks, i-1), "function", "procedure") &&
				kwIn(at(toks, i-2), "create", "replace", "drop", "alter", "on", "exists") {
				continue
			}
			q := qname{name: t.text, line: t.line}
			if at(toks, i-1).op(".") && at(toks, i-2).kind == tIdent {
				q.schema = toks[i-2].text
			}
			if q.schema == "sqlc" && q.name == "embed" {
				if e, _, ok := readName(toks, i+2); ok {
					ref(e, tRel)
				}
				continue
			}
			p.use(use{owner: owner, kind: "calls", target: tFn, q: q, line: t.line})
			continue
		}
		parts := chain(toks, i)
		if len(parts) < 2 || len(parts) > 3 || at(toks, i+2*len(parts)-1).op("(") {
			continue
		}
		q := qname{name: parts[len(parts)-2], line: t.line}
		if len(parts) == 3 {
			q.schema = parts[0]
		}
		if tables[q.name] && !aliases[q.name] && !ctes[q.name] && !locals[q.name] {
			p.use(use{owner: owner, kind: "references", target: tCol, q: q, col: parts[len(parts)-1], line: t.line})
		}
		i += 2*len(parts) - 2
	}
}

// cteNames are the names a statement's WITH clauses define.
func cteNames(toks []token) map[string]bool {
	out := map[string]bool{}
	for i := 1; i < len(toks); i++ {
		if prev := toks[i-1]; toks[i].kind != tIdent || !prev.kw("with") && !prev.kw("recursive") && !prev.op(",") {
			continue
		}
		j := i + 1
		if at(toks, j).op("(") {
			j = matchParen(toks, j) + 1
		}
		if !at(toks, j).kw("as") {
			continue
		}
		k := j + 1
		for kwIn(at(toks, k), "not", "materialized") {
			k++
		}
		if at(toks, k).op("(") {
			out[toks[i].text] = true
		}
	}
	return out
}

// declared are PL/pgSQL variables: DECLARE sections and loop variables.
func declared(toks []token) map[string]bool {
	out := map[string]bool{}
	for i := 0; i < len(toks); i++ {
		switch {
		case toks[i].kw("declare"):
			j := i + 1
			for j < len(toks) && !toks[j].kw("begin") {
				if toks[j].kind == tIdent {
					out[toks[j].text] = true
				}
				for j < len(toks) && !toks[j].op(";") && !toks[j].kw("begin") {
					j++
				}
				if at(toks, j).op(";") {
					j++
				}
			}
			i = j
		case kwIn(toks[i], "for", "foreach") && at(toks, i+1).kind == tIdent && kwIn(at(toks, i+2), "in", "slice"):
			out[toks[i+1].text] = true
		}
	}
	return out
}
