package web

import (
	"bytes"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/sfc"
)

// Svelte (.svelte) and Astro (.astro) components are read like Vue's:
// their markup as HTML and their <style> blocks as CSS, with the scripts
// (and Astro's frontmatter) blanked. Their {...} expressions are blanked
// too, so the HTML grammar never reads JavaScript: an attribute's
// ={expr} becomes ="    ". Markup inside an Astro expression ({items.map(i
// => <li class="item">)}) keeps its tags. Class names the expressions
// state are read from the source instead: class={...} and Svelte's
// class="a {b ? 'c' : ''}" (quoted strings, and object keys), Astro's
// class:list={[...]}, and Svelte's class:name directives. Their styles
// are scoped unless marked global (<style global>, <style is:global>,
// :global(.x)).

// componentLang reports whether a language is a single-file component's.
func componentLang(l string) bool { return l == "vue" || l == "svelte" || l == "astro" }

// markupClass is a class name a component's markup states outside the
// HTML attributes the grammar reads.
type markupClass struct {
	name string
	line int
}

// markupView blanks a Svelte or Astro component for the HTML grammar (see
// above) and returns the class names its expressions and directives
// state.
func markupView(src []byte, d sfc.Dialect) ([]byte, []markupClass) {
	out := bytes.Clone(src)
	blank := func(a, b int) {
		for k := a; k < b && k < len(out); k++ {
			if out[k] != '\n' {
				out[k] = ' '
			}
		}
	}
	from := 0
	if d == sfc.Astro {
		if fm, ok := sfc.Frontmatter(src); ok {
			blank(fm.Open, fm.Close)
			from = fm.Close
		}
	}
	m := sfc.ScanMarkup(src, from, d)
	for _, b := range m.Blocks {
		switch l := b.Lang(); {
		case b.Tag == "script":
			blank(b.Open, b.Close)
		case l != "" && l != "css" && l != "postcss" && l != "scss":
			blank(b.Open, b.Close) // Less, Stylus, indented Sass
		}
	}
	// Outermost attribute expressions, whose markup (JSX in an Astro
	// attribute) is not the page's.
	var inTag [][2]int
	for _, e := range m.Exprs {
		if e.InTag && !inside(inTag, e.Open) {
			inTag = append(inTag, [2]int{e.Open, e.Close})
		}
	}
	for _, e := range m.Exprs {
		if !e.InTag && e.Depth == 0 {
			blank(e.Open, e.Close+1)
		}
	}
	for _, t := range m.Tags {
		if t.Depth > 0 && !inside(inTag, t.Open) {
			copy(out[t.Open:t.End], src[t.Open:t.End])
		}
	}
	for _, e := range m.Exprs {
		if !e.InTag || !slices.Contains(inTag, [2]int{e.Open, e.Close}) {
			continue
		}
		blank(e.Open, e.Close+1)
		if e.Attr != "" && !e.Quoted {
			out[e.Open], out[e.Close] = '"', '"'
		}
	}
	lines := sfc.Lines(src)
	var classes []markupClass
	for _, e := range m.Exprs {
		if e.Attr != "class" && e.Attr != "class:list" {
			continue
		}
		expr := string(src[e.Open+1 : e.Close])
		names := boundClasses(expr, nil)
		if e.Attr == "class:list" && !strings.HasPrefix(strings.TrimSpace(expr), "{") {
			for _, k := range boundClassKey.FindAllStringSubmatch(expr, -1) {
				names = append(names, k[1])
			}
		}
		for _, n := range names {
			classes = append(classes, markupClass{name: n, line: lines.Line(e.Open)})
		}
	}
	if d == sfc.Svelte {
		for _, a := range m.Attrs {
			if n, ok := strings.CutPrefix(a.Name, "class:"); ok && n != "" {
				if i := strings.IndexByte(n, '|'); i >= 0 {
					n = n[:i]
				}
				classes = append(classes, markupClass{name: n, line: lines.Line(a.Start)})
			}
		}
	}
	return out, classes
}

// inside reports whether offset i is within one of the ranges.
func inside(ranges [][2]int, i int) bool {
	for _, r := range ranges {
		if i > r[0] && i <= r[1] {
			return true
		}
	}
	return false
}
