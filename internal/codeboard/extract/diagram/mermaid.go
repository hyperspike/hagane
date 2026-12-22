package diagram

import (
	"regexp"
	"strings"
)

// ParseMermaid reads one Mermaid diagram (a file or a fenced block holds
// one). Flowcharts, class, ER, sequence and state diagrams give shapes and
// connections; other types a diagram node only.
func ParseMermaid(src string) []*Diagram {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	d := &Diagram{Line: 1, EndLine: len(lines)}
	i := 0
	// Front matter: ---\ntitle: ...\n---
	if i < len(lines) && strings.TrimSpace(lines[i]) == "---" {
		for i++; i < len(lines) && strings.TrimSpace(lines[i]) != "---"; i++ {
			if t, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "title:"); ok {
				d.Title = strings.Trim(strings.TrimSpace(t), `"'`)
			}
		}
		i++
	}
	for ; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		word, _, _ := strings.Cut(t, " ")
		d.Kind = word
		d.Line = i + 1
		if word == "graph" || word == "flowchart" {
			d.Kind = "flowchart"
		}
		i++
		break
	}
	body := lines[min(i, len(lines)):]
	base := i // line offset of body[0] is base+1
	switch {
	case d.Kind == "flowchart":
		flowchart(d, body, base)
	case d.Kind == "classDiagram" || d.Kind == "classDiagram-v2":
		d.Types = true
		classDiagram(d, body, base)
	case d.Kind == "erDiagram":
		d.Tables = true
		erDiagram(d, body, base)
	case d.Kind == "sequenceDiagram":
		sequence(d, body, base)
	case strings.HasPrefix(d.Kind, "stateDiagram"):
		stateDiagram(d, body, base)
	}
	if d.Kind == "" {
		return nil
	}
	return []*Diagram{d}
}

// statements splits lines on ';' outside quotes and brackets, keeping
// each statement's line.
func statements(lines []string, base int) []struct {
	s    string
	line int
} {
	var out []struct {
		s    string
		line int
	}
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		depth, quote, start := 0, false, 0
		for j := 0; j < len(t); j++ {
			switch c := t[j]; {
			case c == '"':
				quote = !quote
			case quote:
			case c == '[' || c == '(' || c == '{':
				depth++
			case c == ']' || c == ')' || c == '}':
				depth--
			case c == ';' && depth <= 0:
				if s := strings.TrimSpace(t[start:j]); s != "" {
					out = append(out, struct {
						s    string
						line int
					}{s, base + i + 1})
				}
				start = j + 1
			}
		}
		if s := strings.TrimSpace(t[start:]); s != "" {
			out = append(out, struct {
				s    string
				line int
			}{s, base + i + 1})
		}
	}
	return out
}

var (
	idChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-.$"
	// Flowchart link operators, with an optional |text|.
	// Text forms (A -- text --> B) come first, so their text is not read
	// as a node.
	arrowRe   = regexp.MustCompile(`^\s*(<?--\s[^-]*?\s--+[>ox]?|<?==\s[^=]*?\s==+[>ox]?|<?-\.\s[^.]*?\s\.-[>ox]?|<?(?:-{2,}|={2,}|-\.+-|~{3,})[-=.]*[>ox]?|<?-+\.?-*[>ox])\s*(\|[^|]*\|)?\s*`)
	clickRe   = regexp.MustCompile(`^click\s+(\S+)\s+(?:href\s+)?"([^"]+)"`)
	atLabelRe = regexp.MustCompile(`label:\s*"([^"]*)"`)
)

// shapeOpen are a flowchart node's shape openers, longest first, with
// their closers.
var shapeOpen = [][2]string{{"(((", ")))"}, {"([", "])"}, {"[[", "]]"}, {"[(", ")]"}, {"((", "))"}, {"{{", "}}"},
	{"[/", "/]"}, {"[\\", "\\]"}, {"[/", "\\]"}, {"[\\", "/]"}, {"[", "]"}, {"(", ")"}, {"{", "}"}, {">", "]"}}

// node reads `id`, `id[label]` and the other shapes from s at i.
func node(s string, i int) (id, label string, j int, ok bool) {
	j = i
	for j < len(s) && strings.IndexByte(idChars, s[j]) >= 0 {
		// Stop before an arrow written without spaces (A-->B).
		if s[j] == '-' && (strings.HasPrefix(s[j:], "--") || strings.HasPrefix(s[j:], "-.")) {
			break
		}
		if s[j] == '.' && strings.HasPrefix(s[j:], ".-") {
			break
		}
		j++
	}
	if j == i {
		return "", "", i, false
	}
	id = s[i:j]
	if strings.HasPrefix(s[j:], "@{") {
		// id@{ shape: ..., label: "..." }
		end := strings.IndexByte(s[j:], '}')
		if end > 0 {
			if m := atLabelRe.FindStringSubmatch(s[j : j+end]); m != nil {
				label = m[1]
			}
			j += end + 1
		}
		return id, label, j, true
	}
	for _, o := range shapeOpen {
		if !strings.HasPrefix(s[j:], o[0]) {
			continue
		}
		k := j + len(o[0])
		if k < len(s) && s[k] == '"' {
			if q := strings.IndexByte(s[k+1:], '"'); q >= 0 {
				label = s[k+1 : k+1+q]
				k += q + 2
			}
		}
		end := strings.Index(s[k:], o[1])
		if end < 0 {
			continue
		}
		if label == "" {
			label = s[k : k+end]
		}
		return id, cleanLabel(label), k + end + len(o[1]), true
	}
	return id, "", j, true
}

var mdTagRe = regexp.MustCompile(`<[^>]*>|\*\*|__|` + "`")

func cleanLabel(s string) string {
	s = strings.Trim(s, `"`)
	return strings.Join(strings.Fields(mdTagRe.ReplaceAllString(s, " ")), " ")
}

func flowchart(d *Diagram, lines []string, base int) {
	var sections []string // open subgraphs
	cur := func() string {
		if len(sections) == 0 {
			return ""
		}
		return sections[len(sections)-1]
	}
	for _, st := range statements(lines, base) {
		s := st.s
		word, rest, _ := strings.Cut(s, " ")
		switch word {
		case "subgraph":
			id, title, _ := strings.Cut(strings.TrimSpace(rest), " ")
			if i := strings.IndexByte(id, '['); i > 0 {
				title, id = strings.TrimSuffix(id[i+1:], "]")+" "+title, id[:i]
			}
			d.Sections = append(d.Sections, &Section{ID: id, Label: cleanLabel(strings.Trim(strings.TrimSpace(title), "[]")),
				Parent: cur(), Line: st.line})
			sections = append(sections, id)
			continue
		case "end":
			if len(sections) > 0 {
				sections = sections[:len(sections)-1]
			}
			continue
		case "click":
			if m := clickRe.FindStringSubmatch(s); m != nil {
				d.shape(m[1], st.line).Link = m[2]
			}
			continue
		case "classDef", "class", "style", "linkStyle", "direction", "accTitle:", "accDescr:":
			continue
		}
		// node (& node)* (arrow node (& node)*)*
		var prev []string
		i := 0
		for i < len(s) {
			var group []string
			for {
				for i < len(s) && s[i] == ' ' {
					i++
				}
				id, lbl, j, ok := node(s, i)
				if !ok {
					break
				}
				sh := d.shape(id, st.line)
				if lbl != "" {
					sh.Label = lbl
				}
				if sh.Section == "" {
					sh.Section = cur()
				}
				group = append(group, id)
				i = j
				for i < len(s) && s[i] == ' ' {
					i++
				}
				if i < len(s) && s[i] == '&' {
					i++
					continue
				}
				break
			}
			if len(group) == 0 {
				break
			}
			for _, a := range prev {
				for _, b := range group {
					d.Connects = append(d.Connects, Connect{From: a, To: b, Line: st.line})
				}
			}
			prev = group
			m := arrowRe.FindStringIndex(s[i:])
			if m == nil {
				break
			}
			i += m[1]
		}
	}
}

var (
	classDeclRe = regexp.MustCompile(`^class\s+([A-Za-z_][\w]*)(?:~[^~]*~)?(?:\s*\[\s*"([^"]*)"\s*\])?\s*(\{)?`)
	memberRe    = regexp.MustCompile(`^([A-Za-z_][\w]*)\s*:\s*(.+)$`)
	relationRe  = regexp.MustCompile(`^([A-Za-z_][\w]*)(?:~[^~]*~)?\s*(?:"[^"]*"\s*)?(<\|--|--\|>|\*--|--\*|o--|--o|-->|<--|\.\.>|<\.\.|\.\.\|>|<\|\.\.|--|\.\.)\s*(?:"[^"]*"\s*)?([A-Za-z_][\w]*)`)
)

func classDiagram(d *Diagram, lines []string, base int) {
	var open *Shape // a class whose { body } is being read
	members := map[string][]string{}
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		line := base + i + 1
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		if open != nil {
			if t == "}" {
				open = nil
				continue
			}
			members[open.ID] = append(members[open.ID], t)
			continue
		}
		if m := classDeclRe.FindStringSubmatch(t); m != nil {
			s := d.shape(m[1], line)
			if m[2] != "" {
				s.Label = m[2]
			}
			if m[3] == "{" && !strings.HasSuffix(t, "}") {
				open = s
			}
			continue
		}
		if m := relationRe.FindStringSubmatch(t); m != nil {
			d.shape(m[1], line)
			d.shape(m[3], line)
			from, to := m[1], m[3]
			if strings.HasPrefix(m[2], "<") {
				from, to = to, from
			}
			d.Connects = append(d.Connects, Connect{From: from, To: to, Line: line})
			continue
		}
		if m := memberRe.FindStringSubmatch(t); m != nil {
			d.shape(m[1], line)
			members[m[1]] = append(members[m[1]], strings.TrimSpace(m[2]))
		}
	}
	for _, s := range d.Shapes {
		if ms := members[s.ID]; len(ms) > 0 {
			s.Signature = strings.Join(ms, "; ")
		}
	}
}

var (
	erRelRe    = regexp.MustCompile(`^("?[\w-]+"?)\s+[|}o][|o]?(?:--|\.\.)[|o][|{o]?\s+("?[\w-]+"?)(?:\s*:\s*(.*))?$`)
	erEntityRe = regexp.MustCompile(`^("?[\w-]+"?)(?:\["[^"]*"\])?\s*\{\s*$`)
)

func erDiagram(d *Diagram, lines []string, base int) {
	var open *Shape
	attrs := map[string][]string{}
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		line := base + i + 1
		if t == "" || strings.HasPrefix(t, "%%") {
			continue
		}
		if open != nil {
			if t == "}" {
				open = nil
				continue
			}
			attrs[open.ID] = append(attrs[open.ID], t)
			continue
		}
		if m := erEntityRe.FindStringSubmatch(t); m != nil {
			open = d.shape(strings.Trim(m[1], `"`), line)
			continue
		}
		if m := erRelRe.FindStringSubmatch(t); m != nil {
			a, b := strings.Trim(m[1], `"`), strings.Trim(m[2], `"`)
			d.shape(a, line)
			d.shape(b, line)
			d.Connects = append(d.Connects, Connect{From: a, To: b, Line: line})
		}
	}
	for _, s := range d.Shapes {
		if as := attrs[s.ID]; len(as) > 0 {
			s.Signature = strings.Join(as, "; ")
		}
	}
}

var (
	participantRe = regexp.MustCompile(`^(?:participant|actor)\s+(\S+?)(?:\s+as\s+(.+))?$`)
	messageRe     = regexp.MustCompile(`^([^\s:<>-]+)\s*(?:<<)?(?:-{1,2}>>|-{1,2}>|-{1,2}x|-{1,2}\))\s*[+-]?([^\s:]+)\s*:`)
)

func sequence(d *Diagram, lines []string, base int) {
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		line := base + i + 1
		if m := participantRe.FindStringSubmatch(t); m != nil {
			s := d.shape(m[1], line)
			if m[2] != "" {
				s.Label = cleanLabel(m[2])
			}
			continue
		}
		if m := messageRe.FindStringSubmatch(t); m != nil {
			d.shape(m[1], line)
			d.shape(m[2], line)
			d.Connects = append(d.Connects, Connect{From: m[1], To: m[2], Line: line})
		}
	}
}

var (
	stateAliasRe = regexp.MustCompile(`^state\s+"([^"]+)"\s+as\s+(\w+)`)
	stateBlockRe = regexp.MustCompile(`^state\s+(\w+)\s*\{`)
	transitionRe = regexp.MustCompile(`^(\[\*\]|[\w]+)\s*-->\s*(\[\*\]|[\w]+)`)
	stateDescRe  = regexp.MustCompile(`^(\w+)\s*:\s*(.+)$`)
)

func stateDiagram(d *Diagram, lines []string, base int) {
	var sections []string
	cur := func() string {
		if len(sections) == 0 {
			return ""
		}
		return sections[len(sections)-1]
	}
	add := func(id string, line int) {
		if id == "[*]" {
			return
		}
		if s := d.shape(id, line); s.Section == "" {
			s.Section = cur()
		}
	}
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		line := base + i + 1
		switch {
		case t == "}":
			if len(sections) > 0 {
				sections = sections[:len(sections)-1]
			}
		case stateBlockRe.MatchString(t):
			id := stateBlockRe.FindStringSubmatch(t)[1]
			d.Sections = append(d.Sections, &Section{ID: id, Parent: cur(), Line: line})
			sections = append(sections, id)
		case stateAliasRe.MatchString(t):
			m := stateAliasRe.FindStringSubmatch(t)
			add(m[2], line)
			d.shape(m[2], line).Label = m[1]
		case transitionRe.MatchString(t):
			m := transitionRe.FindStringSubmatch(t)
			add(m[1], line)
			add(m[2], line)
			if m[1] != "[*]" && m[2] != "[*]" {
				d.Connects = append(d.Connects, Connect{From: m[1], To: m[2], Line: line})
			}
		case stateDescRe.MatchString(t):
			m := stateDescRe.FindStringSubmatch(t)
			add(m[1], line)
		}
	}
}
