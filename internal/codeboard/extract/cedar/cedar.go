// Package cedar extracts Cedar policies (`.cedar`) and schemas
// (`.cedarschema`, `.cedarschema.json`) into the code graph with a
// hand-written scanner: a `policy` per policy, keyed by its @id or
// position, with the effect and scope's entity types and actions as its
// signature; `namespace`, `entity`, `action` and common `type` nodes and
// entity attributes as `field`s. Policies reference the entity types,
// actions and attributes they use; schemas reference parent types and
// the types actions apply to. Entity ids (`User::"alice"`) are data and
// never leave the client. See docs/decisions/extraction-coverage.md.
package cedar

import (
	"context"
	"io/fs"
	gopath "path"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the Cedar extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "cedar" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// Kind of a Cedar file.
func Kind(name string) string {
	switch {
	case strings.HasSuffix(name, ".cedar"):
		return "policy"
	case strings.HasSuffix(name, ".cedarschema"):
		return "schema"
	case strings.HasSuffix(name, ".cedarschema.json"):
		return "json"
	}
	return ""
}

const (
	maxFile  = 4 << 20
	maxDepth = 8
)

// file is one Cedar file being extracted.
type file struct {
	rel   string
	out   codegraph.File
	keys  map[string]bool
	edges map[[3]string]bool
	// pending references, resolved once every schema is read.
	pend []pending
	// scopes of the policies: variable -> entity type, by policy key.
	scopes map[string]map[string]string
}

// pending is a reference by qualified name.
type pending struct {
	src, kind string // edge kind
	names     []string
	attr      string // with a type: its attribute
	line      int
}

type state struct {
	files    []*file
	byQual   map[string][]string // qualified name -> keys (entities, actions, types)
	warnings []string
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(n string) bool { return Kind(n) != "" }, func(rel string) error {
		paths = append(paths, rel)
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	s := &state{byQual: map[string][]string{}}
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		src, err := fs.ReadFile(fsys, p)
		if err != nil {
			s.warnings = append(s.warnings, p+": "+err.Error())
			continue
		}
		lines := strings.Count(string(src), "\n")
		if len(src) > 0 && src[len(src)-1] != '\n' {
			lines++
		}
		f := &file{rel: p, keys: map[string]bool{p: true}, edges: map[[3]string]bool{}, scopes: map[string]map[string]string{}}
		lang := "cedar"
		if Kind(p) == "json" {
			lang = "json"
		}
		f.out = codegraph.File{Path: p, Language: lang, Nodes: []codegraph.Node{{Key: p, Kind: "file", Name: gopath.Base(p),
			StartLine: 1, EndLine: max(lines, 1)}}}
		s.files = append(s.files, f)
		if len(src) > maxFile {
			s.warnings = append(s.warnings, p+": skipped: too large")
			continue
		}
		switch Kind(p) {
		case "policy":
			s.policies(f, string(src))
		case "schema":
			s.schema(f, string(src))
		case "json":
			if err := s.jsonSchema(f, string(src)); err != nil {
				s.warnings = append(s.warnings, p+": "+err.Error())
			}
		}
	}
	var refs []extract.Ref
	out := make([]codegraph.File, 0, len(s.files))
	for _, f := range s.files {
		refs = append(refs, s.resolve(f)...)
		slices.SortFunc(f.out.Edges, func(a, b codegraph.Edge) int {
			return strings.Compare(a.Src+"\x00"+a.Dst+"\x00"+a.Kind, b.Src+"\x00"+b.Dst+"\x00"+b.Kind)
		})
		out = append(out, f.out)
	}
	return out, refs, s.warnings, nil
}

func (f *file) node(n codegraph.Node, parent string) bool {
	if f.keys[n.Key] || n.Name == "" {
		return false
	}
	f.keys[n.Key] = true
	n.Name = clip(n.Name, 200)
	n.Signature = clip(n.Signature, 400)
	n.Summary = clip(n.Summary, 2000)
	f.out.Nodes = append(f.out.Nodes, n)
	f.edge(parent, n.Key, "contains", n.StartLine, codegraph.ProvenanceExtracted)
	return true
}

func (f *file) edge(src, dst, kind string, line int, prov string) {
	if src == dst || f.edges[[3]string{src, dst, kind}] {
		return
	}
	f.edges[[3]string{src, dst, kind}] = true
	conf := 100
	if prov == codegraph.ProvenanceAmbiguous {
		conf = 25
	}
	f.out.Edges = append(f.out.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: prov, Confidence: conf, Line: line})
}

func (s *state) declare(qual, key string) { s.byQual[qual] = append(s.byQual[qual], key) }

// nearest keeps the keys nearest the file rel: in it, else its
// directory, else under the deepest ancestor holding any (an example
// app's own schema, not a copy elsewhere); one reports a single
// directory.
func nearest(rel string, keys []string) (kept []string, one bool) {
	fileOf := func(k string) string { f, _, _ := strings.Cut(k, "::"); return f }
	if len(keys) <= 1 {
		return keys, true
	}
	var same []string
	for _, k := range keys {
		if fileOf(k) == rel {
			same = append(same, k)
		}
	}
	if len(same) > 0 {
		return same, true
	}
	for dir := gopath.Dir(rel); ; dir = gopath.Dir(dir) {
		var in []string
		for _, k := range keys {
			if d := gopath.Dir(fileOf(k)); dir == "." || d == dir || strings.HasPrefix(d, dir+"/") {
				in = append(in, k)
			}
		}
		if len(in) > 0 {
			one = true
			for _, k := range in[1:] {
				one = one && gopath.Dir(fileOf(k)) == gopath.Dir(fileOf(in[0]))
			}
			return in, one
		}
		if dir == "." || dir == "/" {
			return nil, false
		}
	}
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// docAbove is the // comment block ending on the line above.
func docAbove(coms []comment, line int) string {
	i := slices.IndexFunc(coms, func(c comment) bool { return c.line >= line })
	if i < 0 {
		i = len(coms)
	}
	j := i
	for j > 0 && coms[j-1].line == line-(i-j)-1 {
		j--
	}
	var parts []string
	for _, c := range coms[j:i] {
		parts = append(parts, c.text)
	}
	return strings.Join(parts, "\n")
}

// annotations reads @name("value") ... at i.
func annotations(toks []token, i int) (map[string]string, int) {
	out := map[string]string{}
	for i+1 < len(toks) && toks[i].s == "@" && toks[i+1].kind == tIdent {
		name := toks[i+1].s
		i += 2
		if toks[i].s == "(" && toks[i+1].kind == tString && toks[i+2].s == ")" {
			out[name] = toks[i+1].s
			i += 3
		} else {
			out[name] = ""
		}
	}
	return out, i
}

// resolve turns f's pending references into edges, or refs for names no
// schema here declares.
func (s *state) resolve(f *file) []extract.Ref {
	for _, p := range f.pend {
		var keys []string
		for _, n := range p.names {
			if ks := s.byQual[n]; len(ks) > 0 {
				keys = ks
				break
			}
		}
		if p.attr != "" {
			var fields []string
			for _, k := range keys {
				fields = append(fields, k+"."+p.attr)
			}
			keys = slices.DeleteFunc(fields, func(k string) bool { return !s.has(k) })
		}
		keys, one := nearest(f.rel, keys)
		switch {
		case len(keys) == 1:
			f.edge(p.src, keys[0], p.kind, p.line, codegraph.ProvenanceExtracted)
		case one && len(keys) <= 3:
			for _, k := range keys {
				f.edge(p.src, k, p.kind, p.line, codegraph.ProvenanceExtracted)
			}
		case len(keys) > 1 && len(keys) <= 3:
			for _, k := range keys {
				f.edge(p.src, k, p.kind, p.line, codegraph.ProvenanceAmbiguous)
			}
		}
	}
	return nil
}

func (s *state) has(key string) bool {
	for _, f := range s.files {
		if f.keys[key] {
			return true
		}
	}
	return false
}

// ---- Policies ----

var scopeVars = []string{"principal", "action", "resource"}

func (s *state) policies(f *file, src string) {
	toks, coms := scan(src)
	n := 0
	for i := 0; i < len(toks) && toks[i].kind != tEOF; {
		start := i
		ann, j := annotations(toks, i)
		if toks[j].kind != tIdent || toks[j].s != "permit" && toks[j].s != "forbid" || toks[j+1].s != "(" {
			i = j + 1
			continue
		}
		effect, line := toks[j].s, toks[start].line
		// The policy runs to the ; at depth 0.
		end, depth := j+1, 0
		for ; end < len(toks) && toks[end].kind != tEOF; end++ {
			switch toks[end].s {
			case "(", "{", "[":
				depth++
			case ")", "}", "]":
				depth--
			case ";":
				if depth == 0 {
					goto done
				}
			}
		}
	done:
		name := "policy" + strconv.Itoa(n)
		if id := ann["id"]; id != "" {
			name = id
		}
		n++
		key := f.rel + "::" + name
		sum := ann["description"]
		if sum == "" {
			sum = docAbove(coms, line)
		}
		pol := toks[j+2 : min(end, len(toks))]
		closeAt := scopeEnd(pol)
		parts := splitScope(pol[:closeAt])
		sig := make([]string, 0, 3)
		types := map[string]string{}
		var pend []pending
		for k, part := range parts {
			if k >= 3 {
				break
			}
			text, typ, ps := scopePart(scopeVars[k], part, key)
			sig = append(sig, text)
			if typ != "" {
				types[scopeVars[k]] = typ
			}
			pend = append(pend, ps...)
		}
		pend = append(pend, conditions(pol[min(closeAt+1, len(pol)):], key, types)...)
		if f.node(codegraph.Node{Key: key, Kind: "policy", Name: name, Signature: effect + " (" + strings.Join(sig, ", ") + ")",
			Summary: sum, StartLine: line, EndLine: toks[min(end, len(toks)-1)].line}, f.rel) {
			f.pend = append(f.pend, pend...)
		}
		i = end + 1
	}
}

// scopeEnd is the index of the scope's closing parenthesis.
func scopeEnd(toks []token) int {
	depth := 0
	for i, t := range toks {
		switch t.s {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return len(toks)
}

// splitScope splits at commas outside brackets.
func splitScope(toks []token) [][]token {
	var out [][]token
	depth, start := 0, 0
	for i, t := range toks {
		switch t.s {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		case ",":
			if depth == 0 {
				out = append(out, toks[start:i])
				start = i + 1
			}
		}
	}
	return append(out, toks[start:])
}

// scopePart renders one scope constraint without entity ids and returns
// the variable's entity type, when the scope fixes it.
func scopePart(v string, toks []token, src string) (text, typ string, pend []pending) {
	if len(toks) == 0 {
		return v, "", nil
	}
	ref := func(t, id string, line int) string {
		if isAction(t) {
			pend = append(pend, pending{src: src, kind: "references", names: []string{actionName(t, id)}, line: line})
			return actionName(t, id)
		}
		pend = append(pend, pending{src: src, kind: "references", names: []string{t}, line: line})
		return t
	}
	var b []string
	for i := 1; i < len(toks); i++ {
		t := toks[i]
		switch t.s {
		case "==", "in":
			if t.s == "in" {
				b = append(b, "in")
			}
			if i+1 < len(toks) && toks[i+1].s == "[" {
				var xs []string
				for j := i + 2; j < len(toks) && toks[j].s != "]"; j++ {
					if et, id, n, ok := uid(toks, j); ok {
						xs = append(xs, ref(et, id, toks[j].line))
						j += n - 1
					}
				}
				b = append(b, "["+strings.Join(xs, ", ")+"]")
				i = len(toks)
				continue
			}
			if et, id, n, ok := uid(toks, i+1); ok {
				name := ref(et, id, toks[i+1].line)
				b = append(b, name)
				if t.s == "==" && !isAction(et) {
					typ = et
				}
				i += n
			} else if i+1 < len(toks) && toks[i+1].s == "?" {
				b = append(b, "?"+toks[min(i+2, len(toks)-1)].s)
				i += 2
			}
		case "is":
			if p, n := path(toks, i+1); n > 0 {
				typ = p
				b = append(b, p)
				pend = append(pend, pending{src: src, kind: "references", names: []string{p}, line: toks[i+1].line})
				i += n
			}
		}
	}
	if len(b) == 0 {
		return v, typ, pend
	}
	return strings.Join(b, " "), typ, pend
}

// conditions records the entity types, actions and attributes a
// policy's when and unless clauses use.
func conditions(toks []token, src string, types map[string]string) []pending {
	var pend []pending
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind != tIdent {
			continue
		}
		if et, id, n, ok := uid(toks, i); ok {
			if isAction(et) {
				pend = append(pend, pending{src: src, kind: "references", names: []string{actionName(et, id)}, line: t.line})
			} else {
				pend = append(pend, pending{src: src, kind: "references", names: []string{et}, line: t.line})
			}
			i += n - 1
			continue
		}
		if t.s == "is" {
			if p, n := path(toks, i+1); n > 0 {
				pend = append(pend, pending{src: src, kind: "references", names: []string{p}, line: t.line})
				i += n
			}
			continue
		}
		typ := types[t.s]
		if typ == "" || i > 0 && toks[i-1].s == "." {
			continue
		}
		// principal.attr, resource has attr
		if i+2 < len(toks) && (toks[i+1].s == "." && toks[i+2].kind == tIdent || toks[i+1].s == "has" &&
			(toks[i+2].kind == tIdent || toks[i+2].kind == tString)) {
			pend = append(pend, pending{src: src, kind: "references", names: []string{typ}, attr: toks[i+2].s,
				line: toks[i+2].line})
		} else if i+2 < len(toks) && toks[i+1].s == "[" && toks[i+2].kind == tString {
			pend = append(pend, pending{src: src, kind: "references", names: []string{typ}, attr: toks[i+2].s,
				line: toks[i+2].line})
		}
	}
	return pend
}

// ---- Schemas ----

type schemaParser struct {
	s    *state
	f    *file
	toks []token
	coms []comment
	i    int
}

func (p *schemaParser) tok() token { return p.toks[min(p.i, len(p.toks)-1)] }

func (s *state) schema(f *file, src string) {
	toks, coms := scan(src)
	p := &schemaParser{s: s, f: f, toks: toks, coms: coms}
	p.decls("", f.rel, false)
}

// decls reads declarations up to EOF (or "}" in a namespace).
func (p *schemaParser) decls(ns, parent string, inNS bool) {
	for p.tok().kind != tEOF {
		if inNS && p.tok().s == "}" {
			p.i++
			return
		}
		start := p.i
		ann, j := annotations(p.toks, p.i)
		p.i = j
		t := p.tok()
		line := p.toks[start].line
		doc := ann["doc"]
		if doc == "" {
			doc = docAbove(p.coms, line)
		}
		switch {
		case t.kind == tIdent && t.s == "namespace":
			name, n := path(p.toks, p.i+1)
			p.i += 1 + n
			if p.tok().s != "{" {
				continue
			}
			p.i++
			key := p.f.rel + "::" + name
			p.f.node(codegraph.Node{Key: key, Kind: "namespace", Name: name, QualifiedName: name, Summary: doc, StartLine: line,
				EndLine: line}, parent)
			p.decls(name, key, true)
		case t.kind == tIdent && t.s == "entity":
			p.entity(ns, parent, doc, line)
		case t.kind == tIdent && t.s == "action":
			p.action(ns, parent, doc, line)
		case t.kind == tIdent && t.s == "type":
			p.i++
			name := p.tok().s
			p.i++
			if p.tok().s == "=" {
				p.i++
			}
			key, qual := qualify(p.f.rel, ns, name)
			if p.f.node(codegraph.Node{Key: key, Kind: "type", Name: name, QualifiedName: qual, Summary: doc,
				StartLine: line, EndLine: line}, parent) {
				p.s.declare(qual, key)
			}
			sig := p.typ(ns, key, 0)
			p.setSig(key, sig)
			p.skipTo(";")
		default:
			p.i++
		}
	}
}

// qualify is a declaration's key and qualified name.
func qualify(rel, ns, name string) (key, qual string) {
	qual = name
	if ns != "" {
		qual = ns + "::" + name
	}
	return rel + "::" + qual, qual
}

func (p *schemaParser) setSig(key, sig string) {
	for i := range p.f.out.Nodes {
		if p.f.out.Nodes[i].Key == key {
			p.f.out.Nodes[i].Signature = clip(sig, 400)
			p.f.out.Nodes[i].EndLine = max(p.f.out.Nodes[i].EndLine, p.toks[max(p.i-1, 0)].line)
		}
	}
}

func (p *schemaParser) skipTo(s string) {
	depth := 0
	for p.tok().kind != tEOF {
		switch p.tok().s {
		case "{", "[", "(", "<":
			depth++
		case "}", "]", ")", ">":
			if depth == 0 && s != p.tok().s {
				return
			}
			depth--
		}
		if depth <= 0 && p.tok().s == s {
			p.i++
			return
		}
		p.i++
	}
}

// names reads Name or [Name, ...] (paths, or action names).
func (p *schemaParser) names() (out []token) {
	if p.tok().s == "[" {
		p.i++
		for p.tok().kind != tEOF && p.tok().s != "]" {
			if p.tok().s != "," {
				out = append(out, p.name())
				continue
			}
			p.i++
		}
		p.i++
		return out
	}
	return []token{p.name()}
}

// name reads a path, a string or Path::"id" as one token.
func (p *schemaParser) name() token {
	t := p.tok()
	if t.kind == tString {
		p.i++
		return t
	}
	if et, id, n, ok := uid(p.toks, p.i); ok {
		p.i += n
		return token{kind: tString, s: actionName(et, id), line: t.line}
	}
	if s, n := path(p.toks, p.i); n > 0 {
		p.i += n
		return token{kind: tIdent, s: s, line: t.line}
	}
	p.i++
	return token{line: t.line}
}

// typeRef records a reference to a named type from src, relative to ns.
func (p *schemaParser) typeRef(ns, src, name string, line int) {
	switch name {
	case "String", "Long", "Bool", "Boolean", "Set", "Record", "Entity", "Extension", "ipaddr", "decimal", "datetime",
		"duration", "__cedar::String", "__cedar::Long", "__cedar::Bool":
		return
	}
	names := []string{name}
	if ns != "" {
		names = []string{ns + "::" + name, name}
	}
	p.f.pend = append(p.f.pend, pending{src: src, kind: "references", names: names, line: line})
}

// typ reads a type, records its references and returns its text;
// records' attributes become fields of owner.
func (p *schemaParser) typ(ns, owner string, depth int) string {
	t := p.tok()
	switch {
	case t.s == "{":
		p.i++
		p.record(ns, owner, depth+1)
		return "Record"
	case t.kind == tIdent && t.s == "Set" && p.toks[p.i+1].s == "<":
		p.i += 2
		inner := p.typ(ns, owner, depth)
		if p.tok().s == ">" {
			p.i++
		}
		return "Set<" + inner + ">"
	case t.kind == tIdent:
		name, n := path(p.toks, p.i)
		p.i += n
		p.typeRef(ns, owner, name, t.line)
		return name
	}
	p.i++
	return ""
}

// record reads { name?: Type, ... } after "{" as fields of owner.
func (p *schemaParser) record(ns, owner string, depth int) {
	for p.tok().kind != tEOF && p.tok().s != "}" {
		start := p.i
		ann, j := annotations(p.toks, p.i)
		p.i = j
		t := p.tok()
		if t.kind != tIdent && t.kind != tString {
			p.i++
			continue
		}
		p.i++
		opt := ""
		if p.tok().s == "?" {
			opt = "?"
			p.i++
		}
		if p.tok().s != ":" {
			continue
		}
		p.i++
		key := owner + "." + t.s
		doc := ann["doc"]
		if doc == "" {
			doc = docAbove(p.coms, p.toks[start].line)
		}
		added := depth <= maxDepth && p.f.node(codegraph.Node{Key: key, Kind: "field", Name: t.s, Summary: doc,
			StartLine: t.line, EndLine: t.line}, owner)
		src := owner
		if added {
			src = key
		}
		sig := p.typ(ns, src, depth)
		if added {
			p.setSig(key, t.s+opt+": "+sig)
		}
		if p.tok().s == "," {
			p.i++
		}
	}
	p.i++
}

func (p *schemaParser) entity(ns, parent, doc string, line int) {
	p.i++
	names := p.declNames()
	var keys []string
	for _, n := range names {
		key, qual := qualify(p.f.rel, ns, n.s)
		if p.f.node(codegraph.Node{Key: key, Kind: "entity", Name: n.s, QualifiedName: qual, Summary: doc,
			StartLine: line, EndLine: line}, parent) {
			p.s.declare(qual, key)
			keys = append(keys, key)
		}
	}
	sig := "entity " + joinTok(names)
	if p.tok().s == "in" {
		p.i++
		parents := p.names()
		sig += " in [" + joinTok(parents) + "]"
		for _, k := range keys {
			for _, t := range parents {
				p.typeRef(ns, k, t.s, t.line)
			}
		}
	}
	if p.tok().s == "enum" {
		sig += " enum"
		p.skipTo(";")
		for _, k := range keys {
			p.setSig(k, sig)
		}
		return
	}
	if p.tok().s == "=" {
		p.i++
	}
	if p.tok().s == "{" && len(keys) > 0 {
		p.i++
		p.record(ns, keys[0], 1)
		// Attributes are declared once, on the first entity.
	}
	if p.tok().kind == tIdent && p.tok().s == "tags" {
		p.i++
		if len(keys) > 0 {
			sig += " tags " + p.typ(ns, keys[0], 0)
		}
	}
	p.skipTo(";")
	for _, k := range keys {
		p.setSig(k, sig)
	}
}

// declNames reads Name, Name, ... (identifiers or strings).
func (p *schemaParser) declNames() []token {
	var names []token
	for p.tok().kind == tIdent || p.tok().kind == tString {
		names = append(names, p.tok())
		p.i++
		if p.tok().s != "," {
			break
		}
		p.i++
	}
	return names
}

func joinTok(ts []token) string {
	var out []string
	for _, t := range ts {
		out = append(out, t.s)
	}
	return strings.Join(out, ", ")
}

func (p *schemaParser) action(ns, parent, doc string, line int) {
	p.i++
	names := p.declNames()
	typ := "Action"
	if ns != "" {
		typ = ns + "::Action"
	}
	var keys []string
	for _, n := range names {
		qual := actionName(typ, n.s)
		key := p.f.rel + "::" + qual
		if p.f.node(codegraph.Node{Key: key, Kind: "action", Name: n.s, QualifiedName: qual, Summary: doc,
			StartLine: line, EndLine: line}, parent) {
			p.s.declare(qual, key)
			keys = append(keys, key)
		}
	}
	sig := "action " + joinTok(names)
	if p.tok().s == "in" {
		p.i++
		groups := p.names()
		for _, k := range keys {
			for _, g := range groups {
				n := g.s
				if g.kind == tIdent || !strings.Contains(n, "::") {
					n = actionName(typ, n) // a bare name is an action of this namespace
				}
				p.f.pend = append(p.f.pend, pending{src: k, kind: "references", names: []string{n}, line: g.line})
			}
		}
	}
	if p.tok().kind == tIdent && p.tok().s == "appliesTo" && p.toks[p.i+1].s == "{" {
		p.i += 2
		for p.tok().kind != tEOF && p.tok().s != "}" {
			field := p.tok().s
			p.i++
			if p.tok().s != ":" {
				continue
			}
			p.i++
			switch field {
			case "principal", "resource":
				for _, t := range p.names() {
					for _, k := range keys {
						p.typeRef(ns, k, t.s, t.line)
					}
				}
			case "context":
				if len(keys) > 0 {
					mark := len(p.f.pend)
					p.typ(ns, keys[0], maxDepth) // references only: no context fields
					added := slices.Clone(p.f.pend[mark:])
					for _, k := range keys[1:] {
						for _, r := range added {
							r.src = k
							p.f.pend = append(p.f.pend, r)
						}
					}
				}
			}
			if p.tok().s == "," {
				p.i++
			}
		}
		p.i++
	}
	p.skipTo(";")
	for _, k := range keys {
		p.setSig(k, sig)
	}
}
