package diagram

import (
	"html"
	"regexp"
	"strings"
)

// DOT tokens.
type tok struct {
	kind byte // 'i' id, '{', '}', '[', ']', '=', ';', ',', ':', 'e' edge op, 0 end
	s    string
	line int
}

type lexer struct {
	src  string
	i    int
	line int
}

func (l *lexer) next() tok {
	for l.i < len(l.src) {
		c := l.src[l.i]
		switch {
		case c == '\n':
			l.line++
			l.i++
		case c == ' ' || c == '\t' || c == '\r':
			l.i++
		case c == '#' && (l.i == 0 || l.src[l.i-1] == '\n'):
			for l.i < len(l.src) && l.src[l.i] != '\n' {
				l.i++
			}
		case strings.HasPrefix(l.src[l.i:], "//"):
			for l.i < len(l.src) && l.src[l.i] != '\n' {
				l.i++
			}
		case strings.HasPrefix(l.src[l.i:], "/*"):
			end := strings.Index(l.src[l.i+2:], "*/")
			if end < 0 {
				l.i = len(l.src)
				break
			}
			l.line += strings.Count(l.src[l.i:l.i+2+end], "\n")
			l.i += end + 4
		default:
			return l.token()
		}
	}
	return tok{line: l.line}
}

func (l *lexer) token() tok {
	c := l.src[l.i]
	line := l.line
	switch {
	case strings.ContainsRune("{}[]=;,:", rune(c)):
		l.i++
		return tok{kind: c, s: string(c), line: line}
	case strings.HasPrefix(l.src[l.i:], "->") || strings.HasPrefix(l.src[l.i:], "--"):
		l.i += 2
		return tok{kind: 'e', s: "->", line: line}
	case c == '"':
		var b strings.Builder
		j := l.i + 1
		for j < len(l.src) && l.src[j] != '"' {
			if l.src[j] == '\\' && j+1 < len(l.src) {
				if l.src[j+1] == '"' {
					b.WriteByte('"')
				} else if l.src[j+1] != '\n' {
					b.WriteByte(l.src[j])
					b.WriteByte(l.src[j+1])
				}
				j += 2
				continue
			}
			if l.src[j] == '\n' {
				l.line++
			}
			b.WriteByte(l.src[j])
			j++
		}
		l.i = j + 1
		s := b.String()
		// "a" + "b" concatenates.
		save, saveLine := l.i, l.line
		if t := l.next(); t.kind == 'i' && t.s == "+" {
			if u := l.next(); u.kind == 'i' {
				return tok{kind: 'i', s: s + u.s, line: line}
			}
		}
		l.i, l.line = save, saveLine
		return tok{kind: 'i', s: s, line: line}
	case c == '<':
		depth := 0
		j := l.i
		for j < len(l.src) {
			if l.src[j] == '<' {
				depth++
			} else if l.src[j] == '>' {
				depth--
				if depth == 0 {
					break
				}
			} else if l.src[j] == '\n' {
				l.line++
			}
			j++
		}
		s := l.src[l.i+1 : min(j, len(l.src))]
		l.i = min(j+1, len(l.src))
		return tok{kind: 'i', s: htmlText(s), line: line}
	default:
		j := l.i
		for j < len(l.src) && !strings.ContainsRune(" \t\r\n{}[]=;,:\"<#", rune(l.src[j])) &&
			!strings.HasPrefix(l.src[j:], "->") && !strings.HasPrefix(l.src[j:], "--") && !strings.HasPrefix(l.src[j:], "//") {
			j++
		}
		if j == l.i {
			j++
		}
		s := l.src[l.i:j]
		l.i = j
		return tok{kind: 'i', s: s, line: line}
	}
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

// htmlText is an HTML-like label's text.
func htmlText(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tagRe.ReplaceAllString(s, " "))), " ")
}

// label is a DOT label's text: escapes such as \n and \l are line breaks.
func label(s string) string {
	s = strings.NewReplacer(`\n`, " ", `\l`, " ", `\r`, " ", `\N`, "", `\G`, "").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

type dotParser struct {
	lx  *lexer
	tok tok
	d   *Diagram
	// mentions collect the node ids each open subgraph mentions: a
	// subgraph used as an edge operand stands for them.
	mentions []map[string]bool
	order    [][]string
}

func (p *dotParser) advance() { p.tok = p.lx.next() }

// ParseDOT reads the graphs of a DOT file.
func ParseDOT(src string) []*Diagram {
	p := &dotParser{lx: &lexer{src: src, line: 1}}
	p.advance()
	var out []*Diagram
	for p.tok.kind != 0 {
		// [strict] (graph|digraph) [ID] { ... }
		start := p.tok.line
		if p.tok.kind == 'i' && strings.EqualFold(p.tok.s, "strict") {
			p.advance()
		}
		if p.tok.kind != 'i' || !strings.EqualFold(p.tok.s, "graph") && !strings.EqualFold(p.tok.s, "digraph") {
			p.advance()
			continue
		}
		p.advance()
		p.d = &Diagram{Kind: "graphviz", Line: start}
		if p.tok.kind == 'i' {
			p.d.Name = p.tok.s
			p.advance()
		}
		if p.tok.kind != '{' {
			continue
		}
		p.advance()
		p.stmts("")
		p.d.EndLine = p.tok.line
		if p.tok.kind == '}' {
			p.advance()
		}
		out = append(out, p.d)
	}
	return out
}

// stmts reads statements up to the closing brace; section is the
// enclosing cluster.
func (p *dotParser) stmts(section string) {
	for p.tok.kind != 0 && p.tok.kind != '}' {
		if p.tok.kind == ';' || p.tok.kind == ',' {
			p.advance()
			continue
		}
		p.stmt(section)
	}
}

// stmt reads one statement.
func (p *dotParser) stmt(section string) {
	line := p.tok.line
	if p.tok.kind == 'i' {
		switch strings.ToLower(p.tok.s) {
		case "graph", "node", "edge":
			kw := strings.ToLower(p.tok.s)
			p.advance()
			if p.tok.kind == '[' {
				attrs := p.attrs()
				if kw == "graph" && p.d != nil {
					p.graphAttrs(section, attrs)
				}
				return
			}
		}
	}
	// An ID = ID graph attribute.
	if p.tok.kind == 'i' {
		save := *p.lx
		saveTok := p.tok
		id := p.tok.s
		p.advance()
		if p.tok.kind == '=' {
			p.advance()
			if p.tok.kind == 'i' {
				p.graphAttrs(section, map[string]string{id: p.tok.s})
				p.advance()
			}
			return
		}
		*p.lx, p.tok = save, saveTok
	}
	// node_stmt or edge_stmt: operands joined by edge operators.
	var groups [][]string
	for {
		ids := p.operand(section)
		if ids == nil {
			p.advance() // skip what cannot start an operand
			return
		}
		groups = append(groups, ids)
		if p.tok.kind != 'e' {
			break
		}
		p.advance()
	}
	attrs := map[string]string{}
	if p.tok.kind == '[' {
		attrs = p.attrs()
	}
	if len(groups) == 1 {
		for _, id := range groups[0] {
			p.nodeAttrs(id, attrs)
		}
		return
	}
	for i := 0; i+1 < len(groups); i++ {
		for _, a := range groups[i] {
			for _, b := range groups[i+1] {
				p.d.Connects = append(p.d.Connects, Connect{From: a, To: b, Line: line})
			}
		}
	}
}

// operand reads a node id (with an optional port) or a subgraph, and
// returns the node ids it stands for.
func (p *dotParser) operand(section string) []string {
	switch {
	case p.tok.kind == '{' || p.tok.kind == 'i' && strings.EqualFold(p.tok.s, "subgraph"):
		return p.subgraph(section)
	case p.tok.kind == 'i':
		id := p.tok.s
		line := p.tok.line
		p.advance()
		for p.tok.kind == ':' { // port
			p.advance()
			if p.tok.kind == 'i' {
				p.advance()
			}
		}
		s := p.d.shape(id, line)
		if s.Section == "" {
			s.Section = section
		}
		for i, m := range p.mentions {
			if !m[id] {
				m[id] = true
				p.order[i] = append(p.order[i], id)
			}
		}
		return []string{id}
	}
	return nil
}

// subgraph reads [subgraph [ID]] { ... }: a cluster is a section.
func (p *dotParser) subgraph(section string) []string {
	line := p.tok.line
	name := ""
	if p.tok.kind == 'i' {
		p.advance()
		if p.tok.kind == 'i' {
			name = p.tok.s
			p.advance()
		}
	}
	if p.tok.kind != '{' {
		return []string{}
	}
	p.advance()
	inner := section
	if strings.HasPrefix(name, "cluster") {
		p.d.Sections = append(p.d.Sections, &Section{ID: name, Parent: section, Line: line})
		inner = name
	}
	p.mentions = append(p.mentions, map[string]bool{})
	p.order = append(p.order, nil)
	p.stmts(inner)
	if p.tok.kind == '}' {
		p.advance()
	}
	// The subgraph stands for the nodes it mentions.
	ids := p.order[len(p.order)-1]
	p.mentions, p.order = p.mentions[:len(p.mentions)-1], p.order[:len(p.order)-1]
	return ids
}

// attrs reads [a=b, c=d] lists.
func (p *dotParser) attrs() map[string]string {
	out := map[string]string{}
	for p.tok.kind == '[' {
		p.advance()
		for p.tok.kind != ']' && p.tok.kind != 0 {
			if p.tok.kind != 'i' {
				p.advance()
				continue
			}
			k := p.tok.s
			p.advance()
			if p.tok.kind == '=' {
				p.advance()
				if p.tok.kind == 'i' {
					out[strings.ToLower(k)] = p.tok.s
					p.advance()
				}
			}
		}
		if p.tok.kind == ']' {
			p.advance()
		}
	}
	return out
}

func (p *dotParser) nodeAttrs(id string, attrs map[string]string) {
	s := p.d.shape(id, 0)
	if l, ok := attrs["label"]; ok && label(l) != "" {
		s.Label = label(l)
	}
	if u := attrs["url"]; u != "" {
		s.Link = u
	} else if h := attrs["href"]; h != "" {
		s.Link = h
	}
}

// graphAttrs applies graph attributes: a cluster's label, the graph's.
func (p *dotParser) graphAttrs(section string, attrs map[string]string) {
	l, ok := attrs["label"]
	if !ok {
		return
	}
	if section == "" {
		p.d.Title = label(l)
		return
	}
	for _, s := range p.d.Sections {
		if s.ID == section {
			s.Label = label(l)
		}
	}
}
