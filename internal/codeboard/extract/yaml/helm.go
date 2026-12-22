package yaml

import (
	"path"
	"regexp"
	"slices"
	"strings"
	tparse "text/template/parse"

	goyaml "go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Helm charts: values.yaml keys are value nodes keyed by path
// (chart/values.yaml::image.repository), never with their values. Template
// files are parsed with text/template/parse, without function checks:
// {{define}} blocks are template nodes, include and template calls link to
// them within the chart and its dependencies, .Values fields reference the
// values keys they read, and .Files.Get references the chart file.

// valueKey are the values keys that become nodes: those a template can
// name as a field or through index.
var valueKey = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*$`)

// paramLine is a bitnami readme-generator `@param key description` line.
var paramLine = regexp.MustCompile(`^@param\s+(\S+)\s+(?:\[[^\]]*\]\s*)*(.*)$`)

// valueNodes adds a value node for each key of a values file, nested keys
// under their parent mapping's.
func (d *doc) valueNodes(root *goyaml.Node) {
	params := map[string]string{}
	walkComments(root, func(c string) {
		for _, l := range commentLines(c) {
			if m := paramLine.FindStringSubmatch(l); m != nil {
				params[m[1]] = strings.TrimSpace(m[2])
			}
		}
	})
	var walk func(parent, prefix string, m *goyaml.Node, depth int)
	walk = func(parent, prefix string, m *goyaml.Node, depth int) {
		if depth > maxDepth {
			return
		}
		for _, p := range pairs(m) {
			if !valueKey.MatchString(p.k.Value) {
				continue
			}
			qual := prefix + p.k.Value
			key := d.rel + "::" + qual
			v := deref(p.v)
			sum := params[qual]
			if sum == "" {
				sum = valueComment(p.k.HeadComment)
			}
			if !d.child(parent, codegraphNode(key, "value", p.k.Value, qual, valueType(v), sum, p.k.Line, endLine(p.v))) {
				continue
			}
			if v != nil && v.Kind == goyaml.MappingNode {
				walk(key, qual+".", v, depth+1)
			}
		}
	}
	walk(d.rel, "", root, 0)
}

// valueType is a value's YAML type, never the value.
func valueType(v *goyaml.Node) string {
	switch {
	case v == nil:
		return ""
	case v.Kind == goyaml.MappingNode:
		return "map"
	case v.Kind == goyaml.SequenceNode:
		return "list"
	}
	switch v.ShortTag() {
	case "!!str":
		return "string"
	case "!!int", "!!float":
		return "number"
	case "!!bool":
		return "bool"
	case "!!null":
		return "null"
	}
	return ""
}

func walkComments(n *goyaml.Node, fn func(string)) {
	var walk func(n *goyaml.Node, depth int)
	walk = func(n *goyaml.Node, depth int) {
		if n == nil || depth > maxDepth {
			return
		}
		for _, c := range []string{n.HeadComment, n.LineComment, n.FootComment} {
			if c != "" {
				fn(c)
			}
		}
		for _, c := range n.Content {
			walk(c, depth+1)
		}
	}
	walk(n, 0)
}

// commentLines are a YAML comment's lines without their # markers.
func commentLines(c string) []string {
	var out []string
	for _, l := range strings.Split(c, "\n") {
		out = append(out, strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#")))
	}
	return out
}

// valueComment summarises a key by the comment above it: helm-docs'
// `# -- description` when there is one, else the last paragraph, without
// bitnami @param, @section and similar lines.
func valueComment(c string) string {
	if c == "" {
		return ""
	}
	lines := commentLines(c)
	for i, l := range lines {
		if rest, ok := strings.CutPrefix(l, "--"); ok && (rest == "" || rest[0] == ' ') {
			parts := []string{strings.TrimSpace(rest)}
			for _, m := range lines[i+1:] {
				if m == "" || strings.HasPrefix(m, "@") {
					break
				}
				parts = append(parts, m)
			}
			return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
		}
	}
	var para []string
	for _, l := range lines {
		switch {
		case l == "":
			para = nil
		case strings.HasPrefix(l, "@"):
		default:
			para = append(para, l)
		}
	}
	return strings.Join(strings.Fields(strings.Join(para, " ")), " ")
}

// chartOf is the chart directory whose templates/ holds rel, or "".
func chartOf(rel string, charts []string) string {
	best := ""
	for _, c := range charts {
		prefix := c + "/templates/"
		if c == "." {
			prefix = "templates/"
		}
		if strings.HasPrefix(rel, prefix) && (best == "" || len(c) > len(best)) {
			best = c
		}
	}
	return best
}

func isTemplateName(name string) bool {
	return isYAML(name) || strings.HasSuffix(name, ".tpl") || name == "NOTES.txt"
}

// helmTmpl is a parsed template file, linked once every file is read.
type helmTmpl struct {
	chart string
	src   string
	trees map[string]*tparse.Tree
	nl    []int // offsets of newlines
	// defines maps a define's name to its node key.
	defines map[string]string
}

var (
	defineRe  = regexp.MustCompile(`\{\{-?\s*define\s+"([^"]+)"\s*-?\}\}`)
	commentRe = regexp.MustCompile(`\{\{-?\s*/\*((?:[^*]|\*[^/])*)\*/\s*-?\}\}\s*$`)
	kindLine  = regexp.MustCompile(`(?m)^kind:\s*([A-Z][A-Za-z0-9]*)\s*$`)
)

// helmTemplate parses a chart template file and adds its define blocks.
func (d *doc) helmTemplate(chart string, src []byte) {
	d.lang = "helm"
	t := tparse.New(d.rel)
	t.Mode = tparse.SkipFuncCheck | tparse.ParseComments
	trees := map[string]*tparse.Tree{}
	if _, err := t.Parse(string(src), "", "", trees); err != nil {
		return
	}
	h := &helmTmpl{chart: chart, src: string(src), trees: trees, defines: map[string]string{}}
	for i, b := range src {
		if b == '\n' {
			h.nl = append(h.nl, i)
		}
	}
	d.helm = h
	if top := trees[d.rel]; top != nil && top.Root != nil {
		var kinds []string
		for _, n := range top.Root.Nodes {
			if tn, ok := n.(*tparse.TextNode); ok {
				for _, m := range kindLine.FindAllStringSubmatch(string(tn.Text), -1) {
					if !slices.Contains(kinds, m[1]) {
						kinds = append(kinds, m[1])
					}
				}
			}
		}
		if len(kinds) > 0 {
			d.nodes[0].Attrs = map[string]any{"kind": strings.Join(kinds, ", ")}
		}
	}
	for _, m := range defineRe.FindAllStringSubmatchIndex(h.src, -1) {
		name := h.src[m[2]:m[3]]
		tr := trees[name]
		if tr == nil || h.defines[name] != "" {
			continue
		}
		start, end := h.line(m[0]), h.line(m[1])
		if tr.Root != nil && len(tr.Root.Nodes) > 0 {
			last := tr.Root.Nodes[len(tr.Root.Nodes)-1]
			off := int(last.Position()) + len(last.String())
			end = max(end, h.line(min(off, len(h.src)-1)))
		}
		sum := ""
		if c := commentRe.FindStringSubmatch(h.src[:m[0]]); c != nil {
			sum = firstParagraph(c[1])
		}
		key := d.rel + "::" + name
		if d.child(d.rel, codegraphNode(key, "template", name, name, `define "`+name+`"`, sum, start, end)) {
			h.defines[name] = key
		}
	}
}

// line is the 1-based line of byte offset off.
func (h *helmTmpl) line(off int) int {
	i, _ := slices.BinarySearch(h.nl, off)
	return i + 1
}

// dot is what `.` is in a template: the root context, a values path
// (inside `with .Values.x`), or unknown (inside range).
type dot struct {
	values  []string
	known   bool
	isValue bool
}

// helmRef is something a template uses: a values path, a call or a
// file, resolved in resolveHelm.
type helmRef struct {
	src  string
	kind byte // 'v' values path, 'c' call, 'f' file
	name string
	path []string
	line int
}

// walkHelm collects what d's templates use, each from its define block
// or the file.
func (d *doc) walkHelm() []helmRef {
	h := d.helm
	var out []helmRef
	var node func(src string, n tparse.Node, ctx dot, depth int)
	field := func(src string, ident []string, ctx dot, root bool, line int) {
		switch {
		case root && len(ident) > 1 && ident[0] == "Values":
			out = append(out, helmRef{src: src, kind: 'v', path: ident[1:], line: line})
		case !root && ctx.known && ctx.isValue:
			out = append(out, helmRef{src: src, kind: 'v', path: slices.Concat(ctx.values, ident), line: line})
		case !root && ctx.known && len(ident) > 1 && ident[0] == "Values":
			out = append(out, helmRef{src: src, kind: 'v', path: ident[1:], line: line})
		}
	}
	// valuesPath is the values path an argument names, if it does.
	valuesPath := func(a tparse.Node, ctx dot) ([]string, bool) {
		switch a := a.(type) {
		case *tparse.FieldNode:
			if ctx.known && ctx.isValue {
				return slices.Concat(ctx.values, a.Ident), true
			}
			if ctx.known && a.Ident[0] == "Values" {
				return a.Ident[1:], true
			}
		case *tparse.VariableNode:
			if a.Ident[0] == "$" && len(a.Ident) > 1 && a.Ident[1] == "Values" {
				return a.Ident[2:], true
			}
		}
		return nil, false
	}
	var pipe func(src string, p *tparse.PipeNode, ctx dot, depth int)
	pipe = func(src string, p *tparse.PipeNode, ctx dot, depth int) {
		if p == nil {
			return
		}
		for _, cmd := range p.Cmds {
			line := h.line(int(cmd.Position()))
			if len(cmd.Args) >= 2 {
				if id, ok := cmd.Args[0].(*tparse.IdentifierNode); ok {
					s, isStr := cmd.Args[1].(*tparse.StringNode)
					switch {
					case (id.Ident == "include" || id.Ident == "template") && isStr:
						out = append(out, helmRef{src: src, kind: 'c', name: s.Text, line: line})
					case id.Ident == "index":
						if base, ok := valuesPath(cmd.Args[1], ctx); ok {
							p := slices.Clone(base)
							for _, a := range cmd.Args[2:] {
								s, ok := a.(*tparse.StringNode)
								if !ok {
									break
								}
								p = append(p, s.Text)
							}
							if len(p) > 0 {
								out = append(out, helmRef{src: src, kind: 'v', path: p, line: line})
							}
							continue
						}
					}
				}
				if f, ok := cmd.Args[0].(*tparse.FieldNode); ok && len(f.Ident) == 2 && f.Ident[0] == "Files" && f.Ident[1] == "Get" && ctx.known && !ctx.isValue {
					if s, ok := cmd.Args[1].(*tparse.StringNode); ok {
						out = append(out, helmRef{src: src, kind: 'f', name: s.Text, line: line})
					}
				}
			}
			for _, a := range cmd.Args {
				switch a := a.(type) {
				case *tparse.FieldNode:
					field(src, a.Ident, ctx, false, line)
				case *tparse.VariableNode:
					if a.Ident[0] == "$" {
						field(src, a.Ident[1:], ctx, true, line)
					}
				case *tparse.PipeNode:
					pipe(src, a, ctx, depth+1)
				case *tparse.ChainNode:
					if p, ok := a.Node.(*tparse.PipeNode); ok {
						pipe(src, p, ctx, depth+1)
					}
				}
			}
		}
	}
	node = func(src string, n tparse.Node, ctx dot, depth int) {
		if n == nil || depth > maxDepth {
			return
		}
		switch n := n.(type) {
		case *tparse.ListNode:
			if n == nil {
				return
			}
			for _, c := range n.Nodes {
				node(src, c, ctx, depth+1)
			}
		case *tparse.ActionNode:
			pipe(src, n.Pipe, ctx, depth)
		case *tparse.TemplateNode:
			out = append(out, helmRef{src: src, kind: 'c', name: n.Name, line: h.line(int(n.Position()))})
			pipe(src, n.Pipe, ctx, depth)
		case *tparse.IfNode:
			pipe(src, n.Pipe, ctx, depth)
			node(src, n.List, ctx, depth+1)
			node(src, n.ElseList, ctx, depth+1)
		case *tparse.WithNode:
			pipe(src, n.Pipe, ctx, depth)
			inner := dot{}
			if len(n.Pipe.Decl) == 0 && len(n.Pipe.Cmds) == 1 && len(n.Pipe.Cmds[0].Args) == 1 {
				if p, ok := valuesPath(n.Pipe.Cmds[0].Args[0], ctx); ok {
					inner = dot{values: p, known: true, isValue: true}
				}
			}
			node(src, n.List, inner, depth+1)
			node(src, n.ElseList, ctx, depth+1)
		case *tparse.RangeNode:
			pipe(src, n.Pipe, ctx, depth)
			node(src, n.List, dot{}, depth+1)
			node(src, n.ElseList, ctx, depth+1)
		}
	}
	root := dot{known: true}
	for name, tr := range h.trees {
		if tr.Root == nil {
			continue
		}
		src := d.rel
		if name != d.rel {
			if src = h.defines[name]; src == "" {
				continue
			}
		}
		node(src, tr.Root, root, 0)
	}
	return out
}

// resolveHelm links template files' calls, values and files.
func (c *corpus) resolveHelm() {
	defines := map[string]map[string][]string{} // chart -> name -> keys
	for _, d := range c.docs {
		if d.helm == nil {
			continue
		}
		if defines[d.helm.chart] == nil {
			defines[d.helm.chart] = map[string][]string{}
		}
		for name, key := range d.helm.defines {
			defines[d.helm.chart][name] = append(defines[d.helm.chart][name], key)
		}
	}
	for _, d := range c.docs {
		if d.helm == nil {
			continue
		}
		chart := d.helm.chart
		values := c.byPath[path.Join(chart, "values.yaml")]
		if values == nil {
			values = c.byPath[path.Join(chart, "values.yml")]
		}
		for _, r := range d.walkHelm() {
			switch r.kind {
			case 'v':
				if values == nil {
					continue
				}
				for p := r.path; len(p) > 0; p = p[:len(p)-1] {
					if k := values.rel + "::" + strings.Join(p, "."); values.has(k) {
						d.edge(r.src, k, "references", codegraph.ProvenanceExtracted, confCertain, r.line)
						break
					}
				}
			case 'c':
				keys, prov, conf := defines[chart][r.name], codegraph.ProvenanceExtracted, confCertain
				if len(keys) == 0 {
					for _, dep := range c.chartDeps(chart) {
						keys = append(keys, defines[dep][r.name]...)
					}
				}
				if len(keys) == 0 {
					// A dependency from a repository, by name.
					prov, conf = codegraph.ProvenanceInferred, confUnique
					for _, n := range c.depNames[chart] {
						for _, dep := range c.charts[n] {
							keys = append(keys, defines[dep][r.name]...)
						}
					}
				}
				slices.Sort(keys)
				if len(keys) == 1 {
					d.edge(r.src, keys[0], "calls", prov, conf, r.line)
				} else if len(keys) <= maxAmbiguous {
					for _, k := range keys {
						d.edge(r.src, k, "calls", codegraph.ProvenanceAmbiguous, confAmbig, r.line)
					}
				}
			case 'f':
				if t, ok := joinPath(chart, r.name); ok {
					d.refs = append(d.refs, extract.Ref{Src: r.src, Kind: "references", Line: r.line, Path: t})
				}
			}
		}
		d.helm = nil
	}
}

// chartDeps are the charts a chart's templates can call into: those under
// its charts/ directory and its file:// dependencies. Failing those,
// resolveHelm looks for its other dependencies by chart name, inferred.
func (c *corpus) chartDeps(chart string) []string {
	var out []string
	sub := path.Join(chart, "charts") + "/"
	for _, d := range c.docs {
		if path.Base(d.rel) != "Chart.yaml" {
			continue
		}
		if dir := path.Dir(d.rel); strings.HasPrefix(dir, sub) && !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	for _, dep := range c.deps[chart] {
		if !slices.Contains(out, dep) {
			out = append(out, dep)
		}
	}
	return out
}
