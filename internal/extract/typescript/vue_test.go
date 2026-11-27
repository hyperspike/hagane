package typescript

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/web"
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
	})
	for _, f := range g.Files {
		if f.Path == "web/src/App.vue" && f.Language != "vue" {
			t.Errorf("App.vue language %q", f.Language)
		}
	}
	if n := g.Nodes["web/src/App.vue::App"]; n.StartLine != 1 || n.EndLine != 29 {
		t.Errorf("App component lines %d-%d", n.StartLine, n.EndLine)
	}
	// Script positions are the .vue file's, not the script block's.
	if n := g.Nodes["web/src/App.vue::total"]; n.StartLine != 9 {
		t.Errorf("total at line %d, want 9", n.StartLine)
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
		"web/src/App.vue::total -calls-> web/src/lib/money.ts::format":                    ex,
		"web/src/components/CartItem.vue::CartItem -calls-> web/src/lib/money.ts::format": ex,
		// From TypeScript: a component import, a lazy route and a ?url
		// asset.
		"web/src/main.ts -imports-> web/src/App.vue":              ex,
		"web/src/main.ts::app -references-> web/src/App.vue::App": ex,
		"web/src/main.ts -imports-> web/src/views/Lazy.vue":       ex,
		"web/src/main.ts -references-> web/src/assets/logo.svg":   ex,
	})
	if e := g.Edges["web/src/App.vue::App -references-> web/src/components/CartItem.vue::CartItem"]; e.Line != 15 {
		t.Errorf("CartItem use at line %d, want 15", e.Line)
	}
	// RouterView is global; a tag in an HTML comment is not a use.
	for k := range g.Edges {
		if k == "web/src/App.vue::App -references-> Fake" {
			t.Error(k)
		}
	}
	if len(g.Nodes) != 18 {
		t.Errorf("%d nodes, want 18", len(g.Nodes))
	}
}

func TestParseSFC(t *testing.T) {
	src := []byte(`<!-- <script>no</script> -->
<template/>
<TEMPLATE lang="pug">p hi</TEMPLATE>
<template>
  <a title="</template">x</a>
  <template v-if="a"><b /></template>
  <template v-slot:x />
</template>
<script lang="ts">const a = "</scripts>"; </script >
<script setup lang="ts">
const b = 1
</SCRIPT>
<i18n>{"en": {}}</i18n>
<style>a{}</style>`)
	c := parseSFC(src)
	if len(c.scripts) != 2 || !c.ts || !c.scripts[1].setup || c.scripts[0].setup {
		t.Fatalf("scripts %+v ts %v", c.scripts, c.ts)
	}
	if got := string(src[c.scripts[0].start:c.scripts[0].end]); got != `const a = "</scripts>"; ` {
		t.Errorf("script %q", got)
	}
	if got := string(src[c.scripts[1].start:c.scripts[1].end]); got != "\nconst b = 1\n" {
		t.Errorf("script setup %q", got)
	}
	// A pug template is skipped; the first HTML template wins. The
	// "</template>" inside an attribute value ends it early, as it would
	// end Vue's own block scan: only nesting is counted.
	if c.template == nil {
		t.Fatal("no template")
	}
	out := c.scriptOnly(src)
	if len(out) != len(src) {
		t.Fatalf("scriptOnly changed length")
	}
	for i := range src {
		if src[i] == '\n' && out[i] != '\n' {
			t.Fatalf("scriptOnly moved a newline at %d", i)
		}
	}

	// An unclosed template runs to the end; an unclosed script too.
	c = parseSFC([]byte("<template><div>\n<script>let x"))
	if c.template == nil || len(c.scripts) != 0 {
		t.Errorf("unclosed template: %+v", c)
	}
	c = parseSFC([]byte("<script>let x"))
	if len(c.scripts) != 1 || c.ts {
		t.Errorf("unclosed script: %+v", c)
	}
	for _, s := range []string{"", "<", "<<>", "</template>", "<script", `<script lang="ts`} {
		parseSFC([]byte(s)) // must not panic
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
