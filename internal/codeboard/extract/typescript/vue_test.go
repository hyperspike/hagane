package typescript

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/web"
)

func TestVue(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/vue", Extractor{}, web.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"web/src/App.vue::App":                            "component",
		"web/src/App.vue::total":                          "constant",
		"web/src/components/CartItem.vue::CartItem":       "component",
		"web/src/components/CartSummary.vue::CartSummary": "component",
		"web/src/views/Lazy.vue::Lazy":                    "component",
		// From the web extractor, merged into the same files: <style>
		// selectors and template ids.
		"web/src/App.vue::.cart":                     "selector",
		"web/src/App.vue::#banner":                   "anchor",
		"web/src/components/CartItem.vue::.item-row": "selector",
		"web/src/views/Lazy.vue::.secret":            "selector",
	})
	if len(g.Nodes) != 64 {
		t.Errorf("%d nodes, want 64", len(g.Nodes))
	}
	for _, f := range g.Files {
		if f.Path == "web/src/App.vue" && f.Language != "vue" {
			t.Errorf("App.vue language %q", f.Language)
		}
	}
	if n := g.Nodes["web/src/App.vue::App"]; n.StartLine != 1 || n.EndLine != 31 {
		t.Errorf("App component lines %d-%d", n.StartLine, n.EndLine)
	}
	// Script and style positions are the .vue file's, not the block's.
	if n := g.Nodes["web/src/App.vue::total"]; n.StartLine != 9 {
		t.Errorf("total at line %d, want 9", n.StartLine)
	}
	if n := g.Nodes["web/src/App.vue::.cart"]; n.Summary != "The cart grid." || n.StartLine != 30 {
		t.Errorf(".cart: summary %q line %d", n.Summary, n.StartLine)
	}
	g.WantEdges(t, map[string]string{
		// Script imports: components, a tsconfig alias, a stylesheet and
		// an image, which are other extractors' files.
		"web/src/App.vue -imports-> web/src/components/CartItem.vue":    ex,
		"web/src/App.vue -imports-> web/src/components/CartSummary.vue": ex,
		"web/src/App.vue -imports-> web/src/lib/money.ts":               ex,
		"web/src/App.vue -imports-> web/src/styles/main.css":            ex,
		"web/src/App.vue -references-> web/src/assets/logo.svg":         ex,
		// Template tags, PascalCase and kebab-case, inside nested
		// <template> slots and v-if groups.
		"web/src/App.vue::App -references-> web/src/components/CartItem.vue::CartItem":       ex,
		"web/src/App.vue::App -references-> web/src/components/CartSummary.vue::CartSummary": ex,
		// <script setup> code and an options-API script.
		"web/src/App.vue::total -calls-> web/src/lib/money.ts::format":                          ex,
		"web/src/components/CartItem.vue::CartItem.price -calls-> web/src/lib/money.ts::format": ex,
		// From TypeScript: a component import, a lazy route and a ?url
		// asset.
		"web/src/main.ts -imports-> web/src/App.vue":              ex,
		"web/src/main.ts::app -references-> web/src/App.vue::App": ex,
		"web/src/main.ts -imports-> web/src/views/Lazy.vue":       ex,
		"web/src/main.ts -references-> web/src/assets/logo.svg":   ex,
		// Template classes: the component's own (scoped) selector, a
		// :class object's keys, and another component's unscoped selector
		// by unique name.
		"web/src/App.vue::App -references-> web/src/App.vue::.cart": ex,
		// The script imports main.css, so its unscoped .cart styles the
		// template too, beside the component's own scoped rule.
		"web/src/App.vue::App -references-> web/src/styles/main.css::.cart":                                        ex,
		"web/src/components/CartItem.vue::CartItem -references-> web/src/components/CartItem.vue::.item-row":       ex,
		"web/src/components/CartItem.vue::CartItem -references-> web/src/components/CartItem.vue::.active":         ex,
		"web/src/components/CartSummary.vue::CartSummary -references-> web/src/components/CartItem.vue::.item-row": inf,
		"web/src/views/Lazy.vue::Lazy -references-> web/src/views/Lazy.vue::.secret":                               ex,
		// A static src in the template.
		"web/src/App.vue::#banner -references-> web/src/assets/logo.svg": ex,
	})
	g.WantEdges(t, map[string]string{
		// Vite: index.html's root-absolute script and public-directory
		// icon, an alias made with path.resolve, and a public file in a
		// template.
		"web/index.html -imports-> web/src/main.ts":                                                      ex,
		"web/index.html -references-> web/public/favicon.svg":                                            ex,
		"web/src/widgets/Badge.vue -imports-> web/src/components/CartSummary.vue":                        ex,
		"web/src/widgets/Badge.vue::Badge -references-> web/public/favicon.svg":                          ex,
		"web/src/widgets/Badge.vue::Badge -references-> web/src/components/CartSummary.vue::CartSummary": ex,
		// CSS modules: an imported module's classes by member, by
		// subscript and as a named import; the component's own $style
		// through useCssModule(); and in the template, $style and a named
		// <style module="theme">.
		"web/src/widgets/Badge.vue::classes -references-> web/src/widgets/Badge.module.css::.badge":     ex,
		"web/src/widgets/Badge.vue::classes -references-> web/src/widgets/Badge.module.css::.badge-red": ex,
		"web/src/widgets/Badge.vue -references-> web/src/widgets/Badge.module.css::.badge":              ex,
		"web/src/widgets/Badge.vue::classes -references-> web/src/widgets/Badge.vue::.pill":             ex,
		"web/src/widgets/Badge.vue::Badge -references-> web/src/widgets/Badge.vue::.pill":               ex,
		"web/src/widgets/Badge.vue::Badge -references-> web/src/widgets/Badge.vue::.dark":               ex,
	})
	// Template expressions: event handlers (with arguments, bare, with
	// modifiers, as arrows), v-if, :bindings, {{ }} and a v-for source,
	// at their template lines, also one attribute per line.
	const counter = "web/src/components/Counter.vue::"
	g.WantEdges(t, map[string]string{
		counter + "Counter -calls-> " + counter + "add":           ex,
		counter + "Counter -references-> " + counter + "reset":    ex,
		counter + "Counter -references-> " + counter + "count":    ex,
		counter + "Counter -calls-> web/src/lib/money.ts::format": ex,
		counter + "Counter -references-> " + counter + "items":    ex,
		// One attribute per line: values that end their line.
		counter + "Counter -calls-> " + counter + "label":      ex,
		counter + "Counter -references-> " + counter + "clear": ex,
	})
	if e := g.Edges[counter+"Counter -calls-> "+counter+"add"]; e.Line != 23 {
		t.Errorf("add called at line %d, want 23", e.Line)
	}
	// The options API: props, data() keys, computed, methods and hooks are
	// members of the component; this.x in them and names in the template
	// resolve to them.
	const item = "web/src/components/CartItem.vue::CartItem"
	const legacy = "web/src/components/Legacy.vue::Legacy"
	g.WantNodes(t, map[string]string{
		legacy + ".store": "field",
		legacy + ".id":    "field",
		legacy + ".label": "field",
		legacy + ".draft": "field",
		legacy + ".full":  "method",
		legacy + ".save":  "method",
	})
	g.WantNodes(t, map[string]string{
		item + ".cents":   "field",
		item + ".on":      "field",
		item + ".count":   "field",
		item + ".price":   "method",
		item + ".toggle":  "method",
		item + ".bump":    "method",
		item + ".mounted": "method",
	})
	g.WantEdges(t, map[string]string{
		item + " -method-> " + item + ".toggle":          ex,
		item + ".price -references-> " + item + ".cents": ex,
		item + ".toggle -references-> " + item + ".on":   ex,
		item + ".toggle -calls-> " + item + ".bump":      ex,
		item + ".bump -references-> " + item + ".count":  ex,
		item + ".mounted -calls-> " + item + ".toggle":   ex,
		// defineComponent, inject, object props, an arrow data, a get/set
		// computed and an arrow method.
		legacy + ".full -references-> " + legacy + ".label": ex,
		legacy + ".full -references-> " + legacy + ".draft": ex,
		legacy + " -references-> " + legacy + ".label":      ex,
		legacy + " -calls-> " + legacy + ".save":            ex,
		legacy + " -references-> " + legacy + ".id":         ex,
		legacy + " -references-> " + legacy + ".full":       ex,
		// The template: a handler, a computed and a data key in :class.
		item + " -references-> " + item + ".toggle": ex,
		item + " -references-> " + item + ".price":  ex,
		item + " -references-> " + item + ".on":     ex,
	})
	g.NoEdges(t,
		// A name the script does not bind is not matched by name.
		counter+"Counter -calls-> web/src/lib/decoy.ts::missing",
		// Module classes are local to their component, like scoped ones.
		"web/src/App.vue::App -references-> web/src/widgets/Badge.vue::.pill",
		// A scoped selector applies only to its own component.
		"web/src/components/CartSummary.vue::CartSummary -references-> web/src/views/Lazy.vue::.secret",
	)
	// A Sass block goes through the SCSS scanner.
	if n := g.Nodes["web/src/components/CartItem.vue::.nested"]; n.Kind != "selector" || n.StartLine != 39 {
		t.Errorf("scss block selector: %+v", n)
	}
	if e := g.Edges["web/src/App.vue::App -references-> web/src/components/CartItem.vue::CartItem"]; e.Line != 16 {
		t.Errorf("CartItem use at line %d, want 16", e.Line)
	}
}

func TestComponentName(t *testing.T) {
	for in, want := range map[string]string{
		"src/CartItem.vue":  "CartItem",
		"src/cart-item.vue": "CartItem",
		"src/cart_item.vue": "CartItem",
		"src/index.vue":     "Index",
		"src/a--b.vue":      "AB",
	} {
		if got := componentName(in); got != want {
			t.Errorf("componentName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTemplateExpressions(t *testing.T) {
	src := []byte(`<template>
  <a @click="add(1)" :title='t' v-for="(x, i) of xs" #default="{ s }">{{ n }}</a>
  <!-- <b :c="hidden"/> -->
</template>`)
	c := parseSFC(src)
	out := c.scriptOnly(src)
	if len(out) != len(src) {
		t.Fatalf("length %d, want %d", len(out), len(src))
	}
	for i := range src {
		if (src[i] == '\n') != (out[i] == '\n') {
			t.Fatalf("newline moved at %d", i)
		}
	}
	// The v-for alias and the slot pattern are dropped; the comment's
	// binding is never copied.
	if got := strings.Join(strings.Fields(string(out)), " "); got != ";(add(1)); ;(t); ;( xs); ;( n );" {
		t.Errorf("rewritten template: %q", got)
	}
}
