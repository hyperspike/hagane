package typescript

import (
	"bytes"
	"path"
	"regexp"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract/resolve"
	"vouchersecurity.com/codeboard/internal/extract/sfc"
	ts "vouchersecurity.com/codeboard/internal/extract/treesitter"
)

// Vue single-file components (.vue). A component is split into its
// top-level blocks (package sfc). The <script> and
// <script setup> blocks are parsed by this extractor's TypeScript rules in
// place: everything else in the file is blanked to spaces before parsing,
// so lines and byte offsets match the .vue file. The <template> block is
// scanned for the components it uses. The web extractor reads the template's
// HTML and the <style> blocks of the same file; extract.Extract merges the
// two, since both give the file the language "vue".

func isVue(name string) bool { return path.Ext(name) == ".vue" }

// sfc is a component's blocks, as this extractor reads them.
type sfcFile struct {
	scripts  []sfc.Block
	template *sfc.Block
	// ts: some script block has lang="ts" (the TypeScript grammar);
	// otherwise the TSX grammar, which also parses JavaScript and JSX.
	ts bool
	// dialect is set for Svelte and Astro components, whose markup is
	// the file itself (markup.go); template is then nil.
	dialect sfc.Dialect
	markup  *sfc.Markup
}

// parseSFC finds a component's script blocks and its HTML template: the
// first without a lang, or with lang="html" (a Pug template is skipped).
func parseSFC(src []byte) sfcFile {
	var c sfcFile
	for _, b := range sfc.Parse(src) {
		switch b.Tag {
		case "script":
			c.scripts = append(c.scripts, b)
			c.ts = c.ts || b.Lang() == "ts"
		case "template":
			if c.template == nil && (b.Lang() == "" || b.Lang() == "html") {
				c.template = &b
			}
		}
	}
	return c
}

// scriptOnly blanks everything but the script blocks' contents, keeping
// newlines, so the result parses as one program at the file's positions.
func (c sfcFile) scriptOnly(src []byte) []byte {
	if c.dialect != 0 {
		return c.markupView(src)
	}
	keep := make([][2]int, len(c.scripts))
	for i, s := range c.scripts {
		keep[i] = [2]int{s.Start, s.End}
	}
	out := sfc.Blank(src, keep)
	if c.template != nil {
		templateExpressions(src, c.template.Start, c.template.End, out)
	}
	return out
}

// directive matches a template attribute whose value is a script
// expression: v-bind (:x), v-on (@x), v-if, v-else-if, v-show, v-model,
// v-for, v-html, v-text and v-memo, with arguments and modifiers. Slot
// props (#x, v-slot) are patterns, not expressions, and are left out.
var directive = regexp.MustCompile(`[\s"']((?:@|:|v-on:|v-bind:)[\w.:\[\]-]*|v-(?:bind|on|if|else-if|show|model|for|html|text|memo)(?:[.:][\w.:-]*)?)\s*=\s*(?:"([^"]*)"|'([^']*)')`)

// interpolation matches {{ expression }} in template text.
var interpolation = regexp.MustCompile(`(?s)\{\{(.*?)\}\}`)

// forAlias is the alias part of a v-for value: "(item, i) in ".
var forAlias = regexp.MustCompile(`^\s*(?:\([^)]*\)|[^\s]+)\s+(?:in|of)\s`)

// templateExpressions copies a template's expressions into out (the
// blanked file) at their own offsets, as statements the script grammar
// parses: an attribute's ="add(1)" becomes ;(add(1)); and {{ total }}
// becomes ;( total );. Only quote and brace characters, and the = or
// space before a value, are overwritten, so lines and offsets stay the
// file's. A v-for keeps only its source ("items" of "item in items").
func templateExpressions(src []byte, start, end int, out []byte) {
	body := sfc.BlankComments(src[start:end])
	put := func(open, close int, expr [2]int) {
		// open and close are the delimiters' first and last byte; the
		// byte before open and the one after close become separators. A
		// value that ends its line (one attribute per line, as Prettier
		// writes them) keeps the newline: every expression starts with
		// ";(", so the next cannot continue it.
		if open < 1 || close+1 >= len(out) || out[open-1] == '\n' {
			return
		}
		out[open-1], out[open], out[close] = ';', '(', ')'
		if out[close+1] != '\n' {
			out[close+1] = ';'
		}
		copy(out[expr[0]:expr[1]], src[expr[0]:expr[1]])
	}
	for _, m := range directive.FindAllSubmatchIndex(body, -1) {
		g := 4
		if m[g] < 0 {
			g = 6
		}
		vs, ve := start+m[g], start+m[g+1] // the value, inside its quotes
		name := string(body[m[2]:m[3]])
		if strings.HasPrefix(name, "v-for") {
			if a := forAlias.FindIndex(src[vs:ve]); a != nil {
				vs += a[1]
			} else {
				continue
			}
		}
		put(start+m[g]-1, start+m[g+1], [2]int{vs, ve})
	}
	for _, m := range interpolation.FindAllSubmatchIndex(body, -1) {
		// "{{" and "}}": the second brace of each is the delimiter.
		put(start+m[0]+1, start+m[1]-2, [2]int{start + m[2], start + m[3]})
	}
}

// setup reports whether the component has a <script setup> block.
func (c sfcFile) setup() bool {
	if c.dialect != 0 {
		return true // Svelte and Astro scripts are module scope
	}
	for _, s := range c.scripts {
		if s.Has("setup") {
			return true
		}
	}
	return false
}

// templateLines is a function reporting whether a line is the
// template's: in Vue, within the <template> block; in Svelte and Astro,
// outside every script.
func (c sfcFile) templateLines(src []byte) func(line int) bool {
	if c.dialect != 0 {
		lines := sfc.Lines(src)
		var spans [][2]int
		for _, s := range c.scripts {
			spans = append(spans, [2]int{lines.Line(s.Start), lines.Line(max(s.End-1, s.Start))})
		}
		return func(line int) bool {
			for _, s := range spans {
				if line >= s[0] && line <= s[1] {
					return false
				}
			}
			return true
		}
	}
	if c.template == nil {
		return func(int) bool { return false }
	}
	from := 1 + bytes.Count(src[:c.template.Start], []byte("\n"))
	to := from + bytes.Count(src[c.template.Start:c.template.End], []byte("\n"))
	return func(line int) bool { return line >= from && line <= to }
}

// componentName is the name a component file registers under by
// convention: its base name, with kebab-case turned into PascalCase.
// SvelteKit's +page.svelte is Page, and Astro's [slug].astro is Slug: a
// name is cut at "@" (+page@.svelte) and keeps only letters, digits, '-'
// and '_'.
func componentName(rel string) string {
	base := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	if isVue(rel) {
		return pascal(base)
	}
	if i := strings.IndexByte(base, '@'); i >= 0 {
		base = base[:i]
	}
	base = strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, base)
	if base == "" {
		return "Component"
	}
	return pascal(base)
}

func pascal(s string) string {
	if !strings.ContainsAny(s, "-_") {
		if s == "" {
			return s
		}
		return strings.ToUpper(s[:1]) + s[1:]
	}
	var b strings.Builder
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' }) {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}

// templateTag matches start tags in a template.
var templateTag = regexp.MustCompile(`<([A-Za-z][A-Za-z0-9]*(?:[-.][A-Za-z0-9]+)*)`)

// builtinComponents are Vue's and vue-router's globally registered
// components, which are never local bindings.
var builtinComponents = map[string]bool{
	"Component": true, "Transition": true, "TransitionGroup": true, "KeepAlive": true,
	"Teleport": true, "Suspense": true, "Slot": true, "Template": true,
	"RouterView": true, "RouterLink": true,
}

// templateUses adds a use for each component a template uses: a
// PascalCase tag (<CartItem>), a kebab-case one (<cart-item>, as
// CartItem), or a dotted namespace tag (<Form.Input>). Plain HTML elements
// are lowercase without a dash, so they never match.
func (c sfcFile) templateUses(src []byte, d *resolve.Def) {
	if c.dialect != 0 {
		c.markupUses(src, d)
		return
	}
	t := c.template
	if t == nil {
		return
	}
	body := sfc.BlankComments(src[t.Start:t.End])
	line := 1 + bytes.Count(src[:t.Start], []byte("\n"))
	last := 0
	for _, m := range templateTag.FindAllSubmatchIndex(body, -1) {
		name := string(body[m[2]:m[3]])
		var p []string
		switch {
		case strings.Contains(name, "."):
			p = strings.Split(name, ".")
		case strings.Contains(name, "-"):
			p = []string{pascal(name)}
		case isUpper(name[0]):
			p = []string{name}
		default:
			continue
		}
		if builtinComponents[p[0]] {
			continue
		}
		line += bytes.Count(body[last:m[0]], []byte("\n"))
		last = m[0]
		d.AddUse(resolve.Use{Path: p, Line: line})
	}
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

// vueGrammar picks the grammar for a component's scripts.
func (c sfcFile) grammar() *ts.Language {
	if c.ts {
		return ts.TypeScript
	}
	return ts.TSX
}
