package typescript

import (
	"path"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	"github.com/hyperspike/hagane/internal/codeboard/extract/sfc"
	"github.com/hyperspike/hagane/internal/codeboard/extract/vite"
)

// Svelte (.svelte) and Astro (.astro) components. Their markup is the
// file itself, around <script> and <style> elements and, in Astro, after
// a frontmatter script between --- fences (sfc.ScanMarkup). As for Vue,
// the scripts are parsed in place with everything else blanked, so lines
// and offsets are the file's, and the markup's {...} expressions are
// copied in as statements: "{#if open}" becomes ";    open;". Svelte
// block keywords are left out (#if, #each ... as x, #await ... then x,
// @html, @render, @const x =), as are the aliases they bind. Astro
// expressions are JSX, parsed as they are with the TSX grammar.

func isSvelte(name string) bool { return path.Ext(name) == ".svelte" }
func isAstro(name string) bool  { return path.Ext(name) == ".astro" }

// isComponent reports whether a file is a single-file component this
// extractor reads through its scripts.
func isComponent(name string) bool { return isVue(name) || isSvelte(name) || isAstro(name) }

// parseMarkup reads a Svelte or Astro component.
func parseMarkup(rel string, src []byte) sfcFile {
	c := sfcFile{dialect: sfc.Svelte}
	from := 0
	if isAstro(rel) {
		c.dialect = sfc.Astro
		if fm, ok := sfc.Frontmatter(src); ok {
			c.scripts = append(c.scripts, fm)
			from = fm.Close
		}
	}
	m := sfc.ScanMarkup(src, from, c.dialect)
	c.markup = &m
	for _, b := range m.Blocks {
		if b.Tag == "script" && b.IsScript() {
			c.scripts = append(c.scripts, b)
			l := b.Lang()
			c.ts = c.ts || l == "ts" || l == "typescript" || strings.Contains(b.Attrs["type"], "typescript")
		}
	}
	if c.dialect == sfc.Astro {
		c.ts = false // frontmatter is TypeScript, and expressions are JSX: TSX reads both
	}
	return c
}

// markupView blanks a Svelte or Astro component but for its scripts and
// copies its expressions and Svelte directive names in (see above).
func (c sfcFile) markupView(src []byte) []byte {
	keep := make([][2]int, 0, len(c.scripts))
	for _, s := range c.scripts {
		keep = append(keep, [2]int{s.Start, s.End})
	}
	out := sfc.Blank(src, keep)
	// A separator before and after each script, so a statement there
	// never continues into an expression.
	for _, s := range c.scripts {
		if s.Tag == "script" {
			sep(out, s.Open)
			sep(out, s.End)
		}
	}
	for _, e := range c.markup.Exprs {
		if e.Depth > 0 {
			continue // inside an Astro expression, which is copied whole
		}
		from, to := e.Open+1, e.Close
		if c.dialect == sfc.Svelte {
			var ok bool
			if from, to, ok = svelteExpr(src, from, to); !ok {
				continue
			}
		} else if t := strings.TrimLeft(string(src[from:to]), " \t\r\n"); strings.HasPrefix(t, "...") {
			from = to - len(t) + 3
		}
		copy(out[from:to], src[from:to])
		out[e.Open], out[e.Close] = ';', ';'
	}
	if c.dialect == sfc.Svelte {
		for _, a := range c.markup.Attrs {
			if from, to, ok := directiveName(a); ok {
				out[from-1] = ';'
				copy(out[from:to], src[from:to])
				sep(out, to)
			}
		}
	}
	return out
}

// sep writes a ';' at a blanked space.
func sep(out []byte, i int) {
	if i >= 0 && i < len(out) && out[i] == ' ' {
		out[i] = ';'
	}
}

// svelteDirectives name a function in the script: use:action,
// transition:fade, in:fly, out:fade, animate:flip.
var svelteDirectives = []string{"use:", "transition:", "in:", "out:", "animate:"}

// directiveName is the function a Svelte directive attribute names, as a
// range of the source.
func directiveName(a sfc.Attr) (from, to int, ok bool) {
	for _, d := range svelteDirectives {
		if strings.HasPrefix(a.Name, d) {
			name := a.Name[len(d):]
			if i := strings.IndexByte(name, '|'); i >= 0 {
				name = name[:i] // modifiers: transition:fade|local
			}
			if name == "" || !isIdentifier(name) {
				return 0, 0, false
			}
			from = a.Start + len(d)
			return from, from + len(name), true
		}
	}
	return 0, 0, false
}

func isIdentifier(s string) bool {
	for i, r := range s {
		letter := r == '_' || r == '$' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !letter && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return s != ""
}

// svelteExpr narrows a Svelte expression's content, src[from:to], to its
// JavaScript: the condition of {#if} and {:else if}, the list of {#each
// list as x}, the promise of {#await p then x}, the value of {@const x =
// v}, and the argument of {#key}, {@html}, {@render}, {@debug} and
// {@attach}. ok is false for tags with nothing to read ({/if}, {:else},
// {:then x}, {#snippet}).
func svelteExpr(src []byte, from, to int) (int, int, bool) {
	for from < to && isSpace(src[from]) {
		from++
	}
	if from == to {
		return 0, 0, false
	}
	switch src[from] {
	case '/':
		return 0, 0, false
	case '#', ':', '@':
	case '.':
		if strings.HasPrefix(string(src[from:to]), "...") {
			return from + 3, to, true
		}
		return from, to, true
	default:
		return from, to, true
	}
	text := string(src[from:to])
	word := text
	if i := strings.IndexAny(text, " \t\r\n"); i >= 0 {
		word = text[:i]
	}
	body := from + len(word)
	switch word {
	case "#if", "#key", "@html", "@render", "@debug", "@attach":
		return body, to, true
	case ":else":
		rest := strings.TrimSpace(string(src[body:to]))
		if strings.HasPrefix(rest, "if ") || strings.HasPrefix(rest, "if\t") {
			return body + strings.Index(string(src[body:to]), "if") + 2, to, true
		}
		return 0, 0, false
	case "#each":
		if i := topLevel(src[body:to], " as "); i >= 0 {
			return body, body + i, true
		}
		return body, to, true
	case "#await":
		end := to
		for _, k := range []string{" then", " catch"} {
			if i := topLevel(src[body:to], k); i >= 0 && body+i < end {
				end = body + i
			}
		}
		return body, end, true
	case "@const":
		if i := topLevel(src[body:to], "="); i >= 0 {
			return body + i + 1, to, true
		}
	}
	return 0, 0, false
}

// topLevel is the first index of sep in b outside brackets and strings,
// or -1.
func topLevel(b []byte, sep string) int {
	depth := 0
	for i := 0; i < len(b); i++ {
		switch c := b[i]; c {
		case '\'', '"', '`':
			for i++; i < len(b) && b[i] != c; i++ {
				if b[i] == '\\' {
					i++
				}
			}
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		default:
			if depth == 0 && strings.HasPrefix(string(b[i:]), sep) {
				return i
			}
		}
	}
	return -1
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// markupBuiltins are tags that are never the script's bindings.
var markupBuiltins = map[string]bool{"Fragment": true}

// markupUses adds a use for each component tag of a Svelte or Astro
// component's markup: a PascalCase tag (<CartItem>) or a dotted one
// (<Form.Input>). Svelte's special elements (svelte:component,
// svelte:self) and custom elements (with a dash) are skipped;
// <svelte:component this={X}> is an expression, which the script view
// already reads. Tags inside Astro expressions are JSX, which the parse
// reads.
func (c sfcFile) markupUses(src []byte, d *resolve.Def) {
	lines := sfc.Lines(src)
	for _, t := range c.markup.Tags {
		if t.Closing || t.Depth > 0 || t.Name == "" || strings.ContainsAny(t.Name, ":-") {
			continue
		}
		var p []string
		switch {
		case strings.Contains(t.Name, "."):
			p = strings.Split(t.Name, ".")
		case isUpper(t.Name[0]):
			p = []string{t.Name}
		default:
			continue
		}
		if markupBuiltins[p[0]] || slicesContainsEmpty(p) {
			continue
		}
		d.AddUse(resolve.Use{Path: p, Line: lines.Line(t.Open)})
	}
}

var (
	formPost   = regexp.MustCompile(`(?i)\smethod\s*=\s*["']?post\b`)
	formAction = regexp.MustCompile(`(?i)\saction\s*=\s*(?:"([^"{}]*)"|'([^'{}]*)')`)
)

// formRequests records a Svelte component's <form method="POST">s as
// requests: to the action's path, or for an action that is only a query
// (?/login, SvelteKit's named actions) or absent, to the page's own path
// when the component is a SvelteKit page or sits beside one.
func (f *file) formRequests() {
	c := f.comp.sfc
	if c.dialect != sfc.Svelte {
		return
	}
	var self string
	if fw, root := f.r.fileRouting(f.rel); fw == vite.SvelteKit || fw == "" && under(f.rel, "src/routes") != "" {
		if root == "" {
			root = under(f.rel, "src/routes")
		}
		// A page, or a component beside one (CommentInput.svelte in
		// routes/article/[slug]), which that page renders.
		dir := path.Dir(f.rel)
		if role, _ := kitRole(path.Base(f.rel)); role != "+layout" && f.r.kitHost(dir, "+page") != "" {
			self = kitPaths(strings.TrimPrefix(strings.TrimPrefix(dir, root), "/"))[0]
		}
	}
	lines := sfc.Lines(f.comp.src)
	for _, t := range c.markup.Tags {
		if t.Closing || !strings.EqualFold(t.Name, "form") {
			continue
		}
		tag := f.comp.src[t.Open:t.End]
		if !formPost.Match(tag) {
			continue
		}
		target := self
		if m := formAction.FindSubmatch(tag); m != nil {
			if a := string(m[1]) + string(m[2]); !strings.HasPrefix(a, "?") {
				target = a
			}
		}
		if p := extract.RequestPath(target); p != "" {
			f.refs = append(f.refs, extract.Ref{Src: f.compDef.Key, Kind: "calls", Line: lines.Line(t.Open), Route: "POST " + p})
		}
	}
}

func slicesContainsEmpty(p []string) bool {
	for _, s := range p {
		if s == "" {
			return true
		}
	}
	return false
}
