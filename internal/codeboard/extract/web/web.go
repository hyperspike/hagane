// Package web extracts HTML pages and CSS stylesheets with tree-sitter.
//
// Pages give a file node (summarised by its <title>), an anchor node per
// element id (`site/docs.html::#install`), imports of their scripts and
// stylesheets, and references from links, images and frames. Stylesheets
// give selector nodes for class and id selectors (`web/app.css::.btn`),
// custom property variables (`::--accent`) and keyframes (`::@spin`).
//
// A page's class attributes link to the selectors that style them: those
// in the page's own <style> blocks and in the stylesheets it loads (with
// their @imports) are extracted; otherwise a selector unique in the corpus
// is inferred, and two or three are ambiguous. var() and animation names
// resolve the same way. Paths go through extract.Link, so a page can import
// a script another extractor produced. See
// docs/decisions/extraction-coverage.md.
//
// Vue components (.vue) are read for their HTML template and CSS <style>
// blocks, with everything else blanked (package sfc); the TypeScript
// extractor reads their scripts, and extract.Extract merges the two. Both
// give the component's node (path::Name), which its template's class and
// :class names and links come from. They resolve like a page's, with the
// stylesheets the component's script imports and, in a Vite project, the
// app's global stylesheets (appsheets.go) as loaded sheets. Classes and
// keyframes of <style scoped> and <style module> blocks apply only to their
// component, so no other file resolves to them by name; a template's
// $style.btn (or the name a <style module="name"> block gives) references
// the module's selector.
//
// Svelte (.svelte) and Astro (.astro) components are read the same way,
// with their {...} expressions blanked (markup.go); their styles are
// scoped unless marked global.
//
// In a Vite project (package vite), a path starting with "/" in a page or
// template resolves from the project's root, then its public directory,
// rather than from the repository root.
package web

import (
	"context"
	"html"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/sfc"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
	"github.com/hyperspike/hagane/internal/codeboard/extract/vite"
)

// Extractor is the HTML and CSS extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "web" }

// Extract implements extract.Extractor. Run alone, paths resolve only to
// HTML and CSS files and bare file nodes; extract.Extract resolves them
// against every extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, refs, warnings, err := x.ExtractRefs(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	return extract.Link(opts, files, refs), warnings, nil
}

const (
	maxSummary   = 1000
	maxSignature = 300
	maxName      = 1024
	confCertain  = 100
	confUnique   = 60
	confAmbig    = 25
	maxAmbiguous = 3
)

var (
	cssIdent  = regexp.MustCompile(`^-?[_a-zA-Z\x{80}-\x{10FFFF}][_a-zA-Z0-9\x{80}-\x{10FFFF}-]*$`)
	templateX = regexp.MustCompile(`\{\{.*?\}\}|\{%.*?%\}`)
	// cssURL matches url() in any spelling; the grammar turns unquoted
	// relative ones (url(../a.png)) into errors.
	cssURL = regexp.MustCompile(`(?i)\burl\(\s*(?:"([^"]*)"|'([^']*)'|([^)'"\s]*))\s*\)`)
)

func language(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".html"), strings.HasSuffix(lower, ".htm"):
		return "html"
	case strings.HasSuffix(lower, ".css") && !strings.HasSuffix(lower, ".min.css"):
		return "css"
	case strings.HasSuffix(name, ".vue"):
		return "vue"
	case strings.HasSuffix(name, ".svelte"):
		return "svelte"
	case strings.HasSuffix(name, ".astro"):
		return "astro"
	case strings.HasSuffix(lower, ".scss"):
		return "scss"
	}
	return ""
}

// vueView keeps a component's HTML template and CSS style blocks, whole,
// and blanks the rest: scripts, Pug templates, Sass and Less styles and
// custom blocks.
func vueView(src []byte) []byte {
	var keep [][2]int
	template := false
	for _, b := range sfc.Parse(src) {
		switch {
		case b.Tag == "template" && !template && (b.Lang() == "" || b.Lang() == "html"):
			template = true
			keep = append(keep, [2]int{b.Open, b.Close})
		case b.Tag == "style" && (b.Lang() == "" || b.Lang() == "css" || b.Lang() == "postcss" || b.Lang() == "scss"):
			keep = append(keep, [2]int{b.Open, b.Close})
		}
	}
	return sfc.Blank(src, keep)
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	projects := vite.Projects(fsys, opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool { return language(name) != "" },
		func(rel string) error { paths = append(paths, rel); return nil }); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	// Class names Svelte and Astro markup states in expressions, by
	// path, found while the view is made.
	var mu sync.Mutex
	markupClasses := map[string][]markupClass{}
	// Stylesheets components' scripts import, by path (appsheets.go).
	importedSheets := map[string][]string{}
	docs, ok, warnings, err := ts.ParseFilesPrep(ctx, fsys, paths, func(p string) *ts.Language {
		if l := language(p); l == "css" || l == "scss" {
			return ts.CSS
		}
		return ts.HTML
	}, func(rel string, src []byte) []byte {
		if l := language(rel); componentLang(l) {
			if sheets := scriptSheets(componentScripts(src, l), rel, vite.For(projects, rel)); len(sheets) > 0 {
				mu.Lock()
				importedSheets[rel] = sheets
				mu.Unlock()
			}
		}
		switch language(rel) {
		case "vue":
			return vueView(src)
		case "svelte", "astro":
			dialect := sfc.Svelte
			if language(rel) == "astro" {
				dialect = sfc.Astro
			}
			view, classes := markupView(src, dialect)
			mu.Lock()
			markupClasses[rel] = classes
			mu.Unlock()
			return view
		}
		return src
	}, func(rel string, tree *ts.Tree) *doc {
		d := newDoc(rel, language(rel), tree)
		mu.Lock()
		for _, c := range markupClasses[rel] {
			if cssIdent.MatchString(c.name) {
				d.uses = append(d.uses, use{src: d.owner(), kind: ".", name: c.name, line: c.line})
			}
		}
		d.sheets = append(d.sheets, importedSheets[rel]...)
		mu.Unlock()
		if p := vite.For(projects, rel); p != nil && componentLang(d.lang) {
			d.project = p.Dir
		}
		if d.lang == "scss" || componentLang(d.lang) {
			d.sassFile = sassResolver(fsys, rel)
		}
		if d.lang == "scss" {
			d.scss(string(tree.Source()), 0)
			return d
		}
		if p := vite.For(projects, rel); p != nil && d.lang != "css" {
			d.site = siteResolver(fsys, *p)
		}
		if d.lang != "css" {
			d.page(tree.Root())
		} else {
			d.sheet(tree.Root(), 0)
		}
		return d
	})
	if err != nil {
		return nil, nil, nil, err
	}
	var parsed []*doc
	for i, d := range docs {
		if ok[i] {
			parsed = append(parsed, d)
		}
	}
	if err := parseInlineStyles(ctx, parsed); err != nil {
		return nil, nil, nil, err
	}
	c := newCorpus(parsed)
	c.app = appSheets(fsys, projects, parsed)
	// An app-global stylesheet is on the same page as the others: its
	// var() and animation names resolve against them too.
	dirs := slices.Sorted(maps.Keys(c.app))
	for _, dir := range dirs {
		for _, sheet := range c.app[dir] {
			if t := c.byPath[sheet]; t != nil && t.project == "" {
				t.project = dir
			}
		}
	}
	c.resolve()
	files := make([]codegraph.File, 0, len(parsed))
	var refs []extract.Ref
	for _, d := range parsed {
		files = append(files, d.finish())
		refs = append(refs, d.refs...)
	}
	return files, refs, warnings, nil
}

// parseInlineStyles parses pages' <style> blocks with one CSS parser, after
// the pages themselves, in path order.
func parseInlineStyles(ctx context.Context, docs []*doc) error {
	var p *ts.Parser
	defer func() {
		if p != nil {
			p.Close(ctx)
		}
	}()
	for _, d := range docs {
		for _, s := range d.styles {
			if s.scss {
				d.scopedNow = s.scoped
				d.scss(string(s.src), s.line-1)
				d.scopedNow = false
				continue
			}
			if p == nil {
				var err error
				if p, err = ts.NewParser(ctx, ts.CSS); err != nil {
					return err
				}
			}
			tree, err := p.Parse(ctx, s.src)
			if err != nil {
				// A trap costs this block; the next gets a fresh parser.
				p.Close(ctx)
				p = nil
				continue
			}
			d.scopedNow = s.scoped
			d.sheet(tree.Root(), s.line-1)
			d.scopedNow = false
		}
		d.styles = nil
	}
	return nil
}

// use is a reference to a CSS name: a class from a page, or a variable or
// keyframes from a declaration.
type use struct {
	src, kind, name string // kind: "." (class), "--" (variable), "@" (keyframes)
	line            int
}

type style struct {
	src    []byte
	line   int
	scoped bool // a Vue <style scoped> block
	scss   bool // a Vue <style lang="scss"> block
}

// doc is one file being extracted.
type doc struct {
	rel, lang string
	nodes     []codegraph.Node
	index     map[string]int // key -> nodes index
	edges     map[[3]string]codegraph.Edge
	refs      []extract.Ref
	uses      []use
	// defs maps "." / "--" / "@" + name to the key defining it here.
	defs map[string]string
	// sheets are the stylesheets a page loads, or a stylesheet's @imports.
	sheets []string
	styles []style
	// scoped are defs ("." and "@" names) only <style scoped> blocks make,
	// which other files never resolve to; scopedNow is set while one is
	// walked.
	scoped    map[string]bool
	scopedNow bool
	// globalNow is set inside a :global(...) selector (Svelte, Astro).
	globalNow bool
	// modules are the names a Vue template reads CSS module classes
	// through: "$style", or a <style module="name"> block's name.
	modules []string
	// site, in a Vite project, resolves root-absolute paths.
	site func(target string) string
	// comp is a component's node key (path::Name), which its template's
	// references come from; "" for pages and stylesheets.
	comp string
	// scripts are the local scripts a page loads; entrySheets the
	// stylesheets they import (appsheets.go).
	scripts, entrySheets []string
	// project is the Vite project directory of a component, or of an
	// app-global stylesheet, whose app-global stylesheets it sees.
	project string
	// sassFile resolves an @use, @forward or @import (scss.go).
	sassFile func(spec string) string
}

func newDoc(rel, lang string, tree *ts.Tree) *doc {
	d := &doc{rel: rel, lang: lang, index: map[string]int{}, edges: map[[3]string]codegraph.Edge{}, defs: map[string]string{}}
	root := tree.Root()
	d.node(codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: max(root.EndLine(), 1)})
	if componentLang(lang) {
		// The component, as the TypeScript extractor keys it; extract.Extract
		// merges the two.
		name := sfc.ComponentName(rel)
		d.comp = rel + "::" + name
		d.node(codegraph.Node{Key: d.comp, Kind: "component", Name: name, QualifiedName: name,
			StartLine: 1, EndLine: max(root.EndLine(), 1)})
		d.contains(d.comp, 1)
	}
	return d
}

// owner is where references outside any element with an id come from:
// the component, else the file.
func (d *doc) owner() string {
	if d.comp != "" {
		return d.comp
	}
	return d.rel
}

// node adds n, or widens nothing and keeps the first if its key exists.
func (d *doc) node(n codegraph.Node) bool {
	if _, dup := d.index[n.Key]; dup {
		return false
	}
	n.Name = clip(n.Name, maxName)
	n.Signature = clip(n.Signature, maxSignature)
	n.Summary = clip(n.Summary, maxSummary)
	d.index[n.Key] = len(d.nodes)
	d.nodes = append(d.nodes, n)
	return true
}

func (d *doc) edge(src, dst, kind, provenance string, confidence, line int) {
	if src == dst {
		return
	}
	id := [3]string{src, dst, kind}
	if prev, ok := d.edges[id]; ok && (prev.Confidence > confidence || prev.Confidence == confidence && prev.Line <= line) {
		return
	}
	d.edges[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: provenance, Confidence: confidence, Line: line}
}

func (d *doc) contains(key string, line int) {
	d.edge(d.rel, key, "contains", codegraph.ProvenanceExtracted, confCertain, line)
}

func (d *doc) ref(src, kind, dest string, line int) (string, bool) {
	dest = html.UnescapeString(dest)
	target, frag, ok := extract.LocalLink(d.rel, dest)
	if ok && d.site != nil && strings.HasPrefix(strings.TrimSpace(dest), "/") {
		if t := d.site(target); t != "" {
			target = t
		}
	}
	if ok {
		d.refs = append(d.refs, extract.Ref{Src: src, Kind: kind, Line: line, Path: target, Fragment: frag})
	}
	return target, ok
}

func (d *doc) finish() codegraph.File {
	f := codegraph.File{Path: d.rel, Language: d.lang, Nodes: d.nodes}
	for _, e := range d.edges {
		f.Edges = append(f.Edges, e)
	}
	slices.SortFunc(f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(f.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		if x := strings.Compare(a.Dst, b.Dst); x != 0 {
			return x
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return f
}

// Elements whose attribute is a reference, by tag and attribute.
var refAttrs = map[string][]string{
	"a": {"href"}, "area": {"href"}, "img": {"src"}, "iframe": {"src"}, "frame": {"src"}, "embed": {"src"},
	"source": {"src"}, "track": {"src"}, "video": {"src", "poster"}, "audio": {"src"}, "object": {"data"},
	"form": {"action"}, "input": {"src"},
}

// page walks an HTML document.
func (d *doc) page(root ts.Node) {
	if d.lang == "vue" {
		// The template usually comes first, so module names are read
		// before it is walked.
		for _, c := range root.NamedChildren() {
			if tag := c.FirstChild(); c.Kind() == "style_element" && hasAttr(tag, "module") {
				name := attrValue(tag, "module")
				if name == "" {
					name = "$style"
				}
				d.modules = append(d.modules, name)
			}
		}
	}
	var walk func(n ts.Node, owner string)
	walk = func(n ts.Node, owner string) {
		switch n.Kind() {
		case "element", "script_element", "style_element":
			tag := n.FirstChild()
			if tag.Kind() == "start_tag" || tag.Kind() == "self_closing_tag" {
				owner = d.tag(tag, n, owner)
			}
			if n.Kind() == "style_element" {
				// Svelte and Astro styles are scoped unless marked global.
				var scoped bool
				switch d.lang {
				case "vue":
					scoped = hasAttr(tag, "scoped") || hasAttr(tag, "module")
				case "svelte":
					scoped = !hasAttr(tag, "global")
				case "astro":
					scoped = !hasAttr(tag, "is:global") && !hasAttr(tag, "is:inline")
				}
				sass := strings.EqualFold(attrValue(tag, "lang"), "scss")
				for _, c := range n.NamedChildren() {
					if c.Kind() == "raw_text" {
						d.styles = append(d.styles, style{src: []byte(c.Text()), line: c.StartLine(), scoped: scoped, scss: sass})
					}
				}
				return
			}
			if n.Kind() == "script_element" {
				return // inline scripts are not parsed yet
			}
			if d.nodes[0].Summary == "" && tagName(tag) == "title" {
				d.nodes[0].Summary = clip(flatten(templateX.ReplaceAllString(innerText(n, tag), " ")), maxSummary)
			}
		}
		for _, c := range n.NamedChildren() {
			walk(c, owner)
		}
	}
	walk(root, d.owner())
}

// tag records a start tag's id, class and references, and returns the key
// that references inside the element come from: its anchor, if it has an
// id.
func (d *doc) tag(tag, el ts.Node, owner string) string {
	name := tagName(tag)
	line := tag.StartLine()
	attrs := map[string]string{}
	for _, a := range tag.NamedChildren() {
		if a.Kind() != "attribute" {
			continue
		}
		var k, v string
		for _, c := range a.NamedChildren() {
			switch c.Kind() {
			case "attribute_name":
				k = strings.ToLower(c.Text())
			case "attribute_value":
				v = c.Text()
			case "quoted_attribute_value":
				for _, q := range c.NamedChildren() {
					if q.Kind() == "attribute_value" {
						v = q.Text()
					}
				}
			}
		}
		if _, seen := attrs[k]; k != "" && !seen {
			attrs[k] = v
		}
	}
	if id := strings.TrimSpace(html.UnescapeString(attrs["id"])); id != "" && !strings.ContainsAny(id, " \t\n{}%$<>") {
		key := d.rel + "::#" + id
		if d.node(codegraph.Node{Key: key, Kind: "anchor", Name: "#" + id, QualifiedName: d.rel + "#" + id,
			Signature: "<" + name + " id=\"" + id + "\">", StartLine: line, EndLine: max(el.EndLine(), line)}) {
			d.contains(key, line)
		}
		owner = key
	}
	classes := strings.Fields(templateX.ReplaceAllString(html.UnescapeString(attrs["class"]), " "))
	if d.lang == "vue" {
		for _, k := range []string{":class", "v-bind:class"} {
			if v, ok := attrs[k]; ok {
				classes = append(classes, boundClasses(html.UnescapeString(v), d.modules)...)
			}
		}
	}
	for _, cls := range classes {
		if cssIdent.MatchString(cls) {
			d.uses = append(d.uses, use{src: owner, kind: ".", name: cls, line: line})
		}
	}
	switch name {
	case "script":
		if v, ok := attrs["src"]; ok {
			if target, ok := d.ref(d.rel, "imports", v, line); ok && d.lang == "html" {
				d.scripts = append(d.scripts, target)
			}
		}
	case "link":
		rel := strings.Fields(strings.ToLower(attrs["rel"]))
		if v, ok := attrs["href"]; ok {
			if slices.Contains(rel, "stylesheet") {
				if target, ok := d.ref(d.rel, "imports", v, line); ok {
					d.sheets = append(d.sheets, target)
				}
			} else {
				d.ref(d.rel, "references", v, line)
			}
		}
	}
	for _, a := range refAttrs[name] {
		if v, ok := attrs[a]; ok {
			d.ref(owner, "references", v, line)
		}
	}
	return owner
}

// boundClassLiteral matches the class names a Vue :class binding states:
// quoted strings ('a b', in arrays and ternaries too) and the keys of an
// object ({ active: on, 'text-red': err }).
var (
	boundClassString = regexp.MustCompile(`'([^']*)'|"([^"]*)"|` + "`([^`$]*)`")
	boundClassKey    = regexp.MustCompile(`(?:^|[{,])\s*([A-Za-z_][A-Za-z0-9_-]*)\s*:`)
)

// boundClasses are the class names in a :class expression, including
// those read from the component's CSS modules ($style.btn,
// $style['btn']). Names held in variables are not followed.
func boundClasses(expr string, modules []string) []string {
	var out []string
	for _, m := range modules {
		re := regexp.MustCompile(`(?:^|[^\w$.])` + regexp.QuoteMeta(m) + `(?:\.([A-Za-z_][\w-]*)|\[\s*['"]([^'"]+)['"]\s*\])`)
		for _, x := range re.FindAllStringSubmatch(expr, -1) {
			out = append(out, x[1]+x[2])
		}
	}
	for _, m := range boundClassString.FindAllStringSubmatch(expr, -1) {
		out = append(out, strings.Fields(m[1]+m[2]+m[3])...)
	}
	if strings.HasPrefix(strings.TrimSpace(expr), "{") {
		for _, m := range boundClassKey.FindAllStringSubmatch(expr, -1) {
			out = append(out, m[1])
		}
	}
	seen := map[string]bool{}
	return slices.DeleteFunc(out, func(c string) bool {
		dup := seen[c]
		seen[c] = true
		return dup
	})
}

// attrValue is a start tag's attribute value, unquoted ("" if absent).
func attrValue(tag ts.Node, name string) string {
	for _, a := range tag.NamedChildren() {
		if a.Kind() != "attribute" {
			continue
		}
		var k, v string
		for _, c := range a.NamedChildren() {
			switch c.Kind() {
			case "attribute_name":
				k = c.Text()
			case "attribute_value":
				v = c.Text()
			case "quoted_attribute_value":
				for _, q := range c.NamedChildren() {
					if q.Kind() == "attribute_value" {
						v = q.Text()
					}
				}
			}
		}
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// hasAttr reports whether a start tag has the attribute.
func hasAttr(tag ts.Node, name string) bool {
	for _, a := range tag.NamedChildren() {
		if a.Kind() != "attribute" {
			continue
		}
		for _, c := range a.NamedChildren() {
			if c.Kind() == "attribute_name" && strings.EqualFold(c.Text(), name) {
				return true
			}
		}
	}
	return false
}

func tagName(tag ts.Node) string {
	for _, c := range tag.NamedChildren() {
		if c.Kind() == "tag_name" {
			return strings.ToLower(c.Text())
		}
	}
	return ""
}

// innerText is an element's source between its tags, unescaped.
func innerText(el, start ts.Node) string {
	end := el.EndByte()
	if kids := el.NamedChildren(); len(kids) > 0 && kids[len(kids)-1].Kind() == "end_tag" {
		end = kids[len(kids)-1].StartByte()
	}
	from, text := start.EndByte()-el.StartByte(), el.Text()
	if from < 0 || end-el.StartByte() > len(text) || from > end-el.StartByte() {
		return ""
	}
	return html.UnescapeString(text[from : end-el.StartByte()])
}

// sheet walks a stylesheet, whole or a page's <style> block, whose lines
// start after off.
func (d *doc) sheet(root ts.Node, off int) {
	var prevComment ts.Node
	var walk func(n ts.Node, src string)
	walk = func(n ts.Node, src string) {
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "comment":
				prevComment = c
				continue
			case "import_statement":
				if v := importTarget(c); v != "" {
					if target, ok := d.ref(d.rel, "imports", v, c.StartLine()+off); ok {
						d.sheets = append(d.sheets, target)
					}
				}
			case "rule_set":
				walk(c, d.rule(c, off, prevComment, src))
			case "declaration":
				d.declaration(c, off, src)
			case "keyframes_statement":
				for _, k := range c.NamedChildren() {
					if k.Kind() == "keyframes_name" {
						key := d.rel + "::@" + k.Text()
						if d.node(codegraph.Node{Key: key, Kind: "keyframes", Name: k.Text(), Signature: "@keyframes " + k.Text(),
							StartLine: c.StartLine() + off, EndLine: c.EndLine() + off}) {
							d.contains(key, c.StartLine()+off)
							d.defs["@"+k.Text()] = key
							d.markScope("@" + k.Text())
						}
					}
				}
			default:
				walk(c, src)
			}
			prevComment = ts.Node{}
		}
	}
	walk(root, d.rel)
}

// rule records a rule set's class and id selectors and returns the key its
// declarations' uses come from: its first selector, else src.
func (d *doc) rule(r ts.Node, off int, comment ts.Node, src string) string {
	sels := r.ChildByField("selectors")
	if sels.IsNull() {
		for _, c := range r.NamedChildren() {
			if c.Kind() == "selectors" {
				sels = c
			}
		}
	}
	summary := ""
	if !comment.IsNull() && comment.EndLine() >= r.StartLine()-1 {
		summary = flatten(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(comment.Text()), "/*"), "*/"))
	}
	first := ""
	var visit func(n ts.Node)
	visit = func(n ts.Node) {
		var name string
		switch n.Kind() {
		case "class_selector":
			for _, c := range n.NamedChildren() {
				if c.Kind() == "class_name" {
					name = "." + c.Text()
				}
			}
		case "id_selector":
			for _, c := range n.NamedChildren() {
				if c.Kind() == "id_name" {
					name = "#" + c.Text()
				}
			}
		}
		if n.Kind() == "pseudo_class_selector" && componentLang(d.lang) {
			for _, c := range n.NamedChildren() {
				if c.Kind() == "class_name" && c.Text() == "global" {
					was := d.globalNow
					d.globalNow = true
					for _, a := range n.NamedChildren() {
						if a.Kind() == "arguments" {
							visit(a)
						}
					}
					d.globalNow = was
					return
				}
			}
		}
		if name != "" {
			key := d.rel + "::" + name
			if d.node(codegraph.Node{Key: key, Kind: "selector", Name: name, Signature: flatten(sels.Text()),
				Summary: summary, StartLine: r.StartLine() + off, EndLine: r.EndLine() + off}) {
				d.contains(key, r.StartLine()+off)
			}
			if name[0] == '.' {
				d.defs[name] = key
				d.markScope(name)
			}
			if first == "" {
				first = key
			}
		}
		for _, c := range n.NamedChildren() {
			visit(c)
		}
	}
	visit(sels)
	if first == "" {
		return src
	}
	return first
}

// declaration records a custom property definition and the var(),
// animation and url() references in a declaration's value.
func (d *doc) declaration(n ts.Node, off int, src string) {
	prop := ""
	for _, c := range n.NamedChildren() {
		if c.Kind() == "property_name" {
			prop = c.Text()
		}
	}
	line := n.StartLine() + off
	if strings.HasPrefix(prop, "--") {
		key := d.rel + "::" + prop
		if d.node(codegraph.Node{Key: key, Kind: "variable", Name: prop, Signature: flatten(strings.TrimSuffix(n.Text(), ";")),
			StartLine: line, EndLine: n.EndLine() + off}) {
			d.contains(key, line)
			d.defs[prop] = key
		}
	}
	animation := prop == "animation" || prop == "animation-name"
	var visit func(v ts.Node, top bool)
	visit = func(v ts.Node, top bool) {
		switch v.Kind() {
		case "call_expression":
			fn, arg := "", ""
			for _, c := range v.NamedChildren() {
				switch c.Kind() {
				case "function_name":
					fn = strings.ToLower(c.Text())
				case "arguments":
					arg = argument(c)
				}
			}
			switch fn {
			case "var":
				if strings.HasPrefix(arg, "--") {
					d.uses = append(d.uses, use{src: src, kind: "--", name: arg, line: v.StartLine() + off})
				}
			}
		case "plain_value":
			if animation && top && cssIdent.MatchString(v.Text()) {
				d.uses = append(d.uses, use{src: src, kind: "@", name: v.Text(), line: v.StartLine() + off})
			}
		}
		for _, c := range v.NamedChildren() {
			visit(c, false)
		}
	}
	for _, c := range n.NamedChildren() {
		if c.Kind() != "property_name" {
			visit(c, true)
		}
	}
	text := n.Text()
	for _, m := range cssURL.FindAllStringSubmatchIndex(text, -1) {
		for g := 2; g < len(m); g += 2 {
			if m[g] >= 0 && m[g+1] > m[g] {
				d.ref(src, "references", text[m[g]:m[g+1]], line+strings.Count(text[:m[0]], "\n"))
			}
		}
	}
}

// importTarget is an @import's location: a string or url().
func importTarget(n ts.Node) string {
	for _, c := range n.NamedChildren() {
		switch c.Kind() {
		case "string_value":
			return stringValue(c)
		case "call_expression":
			for _, a := range c.NamedChildren() {
				if a.Kind() == "arguments" {
					return argument(a)
				}
			}
		}
	}
	return ""
}

// argument is a call's first argument as written: url(../a/b.png) parses
// as several values, so the text is taken up to the first comma.
func argument(args ts.Node) string {
	t := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(args.Text()), "("), ")")
	if i := strings.IndexByte(t, ','); i >= 0 {
		t = t[:i]
	}
	return strings.Trim(strings.TrimSpace(t), `"'`)
}

func stringValue(n ts.Node) string {
	if n.Kind() == "string_value" {
		return strings.Trim(n.Text(), `"'`)
	}
	return strings.TrimSpace(n.Text())
}

// markScope records whether a def comes from a <style scoped> block. A
// name any unscoped block defines is visible to other files.
func (d *doc) markScope(name string) {
	if !componentLang(d.lang) {
		return
	}
	if d.scoped == nil {
		d.scoped = map[string]bool{}
	}
	if !d.scopedNow || d.globalNow {
		d.scoped[name] = false
	} else if _, seen := d.scoped[name]; !seen {
		d.scoped[name] = true
	}
}

// siteResolver maps a root-absolute path, given as a repository path from
// the root ("src/main.ts" for "/src/main.ts"), to the Vite project's file:
// under its root, else under its public directory. It returns "" when
// neither exists, so the path keeps its repository-root meaning.
func siteResolver(fsys fs.FS, p vite.Project) func(string) string {
	return func(target string) string {
		for _, base := range []string{p.Root, p.Public} {
			if base == "" {
				continue
			}
			t := path.Join(base, target)
			if st, err := fs.Stat(fsys, t); err == nil && st.Mode().IsRegular() {
				return t
			}
		}
		return ""
	}
}

// corpus resolves CSS names across every parsed file.
type corpus struct {
	docs   []*doc
	byPath map[string]*doc
	global map[string][]string // "." / "--" / "@" + name -> defining keys
	// app maps a Vite project directory to its app-global stylesheets.
	app map[string][]string
}

func newCorpus(docs []*doc) *corpus {
	c := &corpus{docs: docs, byPath: map[string]*doc{}, global: map[string][]string{}}
	for _, d := range docs {
		c.byPath[d.rel] = d
		for name, key := range d.defs {
			if !d.scoped[name] {
				c.global[name] = append(c.global[name], key)
			}
		}
	}
	for _, keys := range c.global {
		slices.Sort(keys)
	}
	return c
}

// visible is d with the stylesheets it loads (a page's entry scripts'
// imports included), transitively.
func (c *corpus) visible(d *doc) []*doc {
	return c.closure([]*doc{d}, d.entrySheets)
}

// appVisible is a component's app-global stylesheets, transitively.
func (c *corpus) appVisible(d *doc) []*doc {
	if d.project == "" {
		return nil
	}
	return c.closure(nil, c.app[d.project])
}

// closure is docs with the stylesheets in sheets and those they load,
// transitively.
func (c *corpus) closure(docs []*doc, sheets []string) []*doc {
	seen := map[string]bool{}
	out := slices.Clone(docs)
	for _, d := range out {
		seen[d.rel] = true
	}
	add := func(s string) {
		if t := c.byPath[s]; t != nil && (t.lang == "css" || t.lang == "scss") && !seen[s] {
			seen[s] = true
			out = append(out, t)
		}
	}
	for _, s := range sheets {
		add(s)
	}
	for i := 0; i < len(out); i++ {
		for _, s := range out[i].sheets {
			add(s)
		}
	}
	return out
}

func (c *corpus) resolve() {
	for _, d := range c.docs {
		if len(d.uses) == 0 {
			continue
		}
		vis := c.visible(d)
		var app []*doc // a component's app-global stylesheets, when needed
		appRead := false
		for _, u := range d.uses {
			name := u.kind + u.name
			if u.kind == "--" || u.kind == "$" {
				name = u.name
			}
			var local []string
			for _, v := range vis {
				if k, ok := v.defs[name]; ok {
					local = append(local, k)
				}
			}
			// Then a component's app-global stylesheets: what it loads
			// itself comes first, as its own scoped .cart is what it means.
			if len(local) == 0 && d.project != "" {
				if !appRead {
					app, appRead = c.appVisible(d), true
				}
				for _, v := range app {
					if k, ok := v.defs[name]; ok {
						local = append(local, k)
					}
				}
			}
			if len(local) > 0 {
				for _, k := range local {
					d.edge(u.src, k, "references", codegraph.ProvenanceExtracted, confCertain, u.line)
				}
				continue
			}
			switch g := c.global[name]; {
			case len(g) == 1:
				d.edge(u.src, g[0], "references", codegraph.ProvenanceInferred, confUnique, u.line)
			case len(g) > 1 && len(g) <= maxAmbiguous:
				for _, k := range g {
					d.edge(u.src, k, "references", codegraph.ProvenanceAmbiguous, confAmbig, u.line)
				}
			}
		}
	}
}

func flatten(s string) string { return strings.Join(strings.Fields(s), " ") }

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
