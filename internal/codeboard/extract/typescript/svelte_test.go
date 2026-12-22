package typescript

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/web"
)

func TestSvelteKit(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/kit", Extractor{}, web.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		cart = "src/lib/Cart.svelte::"
		page = "src/routes/+page.svelte::"
		blog = "src/routes/(app)/blog/[slug]/"
	)
	g.WantNodes(t, map[string]string{
		cart + "Cart":                       "component",
		cart + "toggle":                     "function",
		page + "Page":                       "component",
		page + "prerender":                  "constant", // <script context="module">
		"src/routes/+layout.svelte::Layout": "component",
		// Routes: endpoints, pages, actions and layouts.
		"src/routes/api/items/+server.ts::route:GET /api/items":              "route",
		"src/routes/api/items/+server.ts::route:POST /api/items":             "route",
		"src/routes/api/items/[id]/+server.ts::route:DELETE /api/items/{id}": "route",
		page + "route:GET /":                                                "route",
		blog + "+page.svelte::route:GET /blog/{slug}":                       "route",
		blog + "+page.server.ts::route:POST /blog/{slug}":                   "route",
		"src/routes/[[lang]]/about/+page.svelte::route:GET /about":          "route",
		"src/routes/[[lang]]/about/+page.svelte::route:GET /{lang}/about":   "route",
		"src/routes/docs/[...path]/+page.svelte::route:GET /docs/{path...}": "route",
		"src/routes/+layout.svelte::layout":                                 "route",
		"src/lib/Cart.svelte::.cart":                                        "selector",
		"src/components/Badge.svelte::.badge":                               "selector",
	})
	for _, f := range g.Files {
		if strings.HasSuffix(f.Path, ".svelte") && f.Language != "svelte" {
			t.Errorf("%s language %q", f.Path, f.Language)
		}
	}
	// Positions are the file's.
	if n := g.Nodes[cart+"toggle"]; n.StartLine != 10 || n.EndLine != 12 {
		t.Errorf("toggle lines %d-%d, want 10-12", n.StartLine, n.EndLine)
	}
	if n := g.Nodes[cart+".cart"]; n.StartLine != 30 || n.Summary != "The cart grid." {
		t.Errorf(".cart: line %d summary %q", n.StartLine, n.Summary)
	}
	g.WantEdges(t, map[string]string{
		// Imports through kit.alias ($components, $utils/*) and $lib.
		"src/lib/Cart.svelte -imports-> src/components/Badge.svelte": ex,
		"src/lib/Cart.svelte -imports-> src/lib/utils/format.ts":     ex,
		"src/routes/+page.svelte -imports-> src/lib/Cart.svelte":     ex,
		"src/routes/+page.svelte -imports-> src/lib/api.ts":          ex,
		"src/routes/+layout.svelte -imports-> src/app.css":           ex,
		// Markup: a component tag, <svelte:component this={X}>, an
		// expression in an attribute, an event handler, {#if} and a
		// use: directive.
		cart + "Cart -references-> src/components/Badge.svelte::Badge": ex,
		page + "Page -references-> src/lib/Cart.svelte::Cart":          ex,
		cart + "Cart -calls-> src/lib/utils/format.ts::money":          ex,
		cart + "Cart -references-> " + cart + "toggle":                 ex,
		cart + "Cart -references-> " + cart + "open":                   ex,
		cart + "Cart -references-> src/lib/actions.ts::tooltip":        ex,
		page + "Page -references-> " + page + "refresh":                ex,
		page + "Page -calls-> " + page + "remove":                      ex,
		// Styles: the component's own (scoped) selectors, class="a {b ?
		// 'c' : ''}" and a :global() one.
		"src/lib/Cart.svelte::Cart -references-> src/lib/Cart.svelte::.cart":   ex,
		"src/lib/Cart.svelte::Cart -references-> src/lib/Cart.svelte::.active": ex,
		"src/lib/Cart.svelte::Cart -references-> src/lib/Cart.svelte::.btn":    ex,
		// The static directory is served at the root.
		"src/routes/+page.svelte::Page -references-> static/favicon.png": ex,
		// Routes reference their handlers, components, loads, actions
		// and layouts; a layout its component and load.
		"src/routes/api/items/+server.ts::route:GET /api/items -references-> src/routes/api/items/+server.ts::GET": ex,
		page + "route:GET / -references-> " + page + "Page":                                                        ex,
		page + "route:GET / -references-> src/routes/+page.ts::load":                                               ex,
		page + "route:GET / -references-> src/routes/+layout.svelte::layout":                                       ex,
		blog + "+page.svelte::route:GET /blog/{slug} -references-> " + blog + "+page.server.ts::load":              ex,
		blog + "+page.server.ts::route:POST /blog/{slug} -references-> " + blog + "+page.server.ts::actions":       ex,
		"src/routes/+layout.svelte::layout -references-> src/routes/+layout.svelte::Layout":                        ex,
		"src/routes/+layout.svelte::layout -references-> src/routes/+layout.server.ts::load":                       ex,
		// Requests from load functions and components reach the
		// endpoints.
		"src/routes/+page.ts::load -calls-> src/routes/api/items/+server.ts::route:GET /api/items":  inf,
		page + "remove -calls-> src/routes/api/items/[id]/+server.ts::route:DELETE /api/items/{id}": inf,
		// A form posting to a named action of its page.
		blog + "+page.svelte::Page -calls-> " + blog + "+page.server.ts::route:POST /blog/{slug}": inf,
		// A vitest test of a component.
		"src/lib/Cart.test.ts -tests-> src/lib/Cart.svelte":                     inf,
		"src/lib/Cart.test.ts -imports-> src/lib/Cart.svelte":                   ex,
		"src/lib/Cart.test.ts::renders -references-> src/lib/Cart.svelte::Cart": ex,
	})
	g.NoEdges(t,
		// An {#each} alias is not matched by name.
		cart+"Cart -references-> "+cart+"item",
		// The global stylesheet's .btn loses to the component's own.
		"src/lib/Cart.svelte::Cart -references-> src/app.css::.btn",
	)
	if e := g.Edges[cart+"Cart -references-> src/components/Badge.svelte::Badge"]; e.Line != 20 {
		t.Errorf("Badge use at line %d, want 20", e.Line)
	}
}

func TestAstro(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/astro", Extractor{}, web.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const index = "src/pages/index.astro::"
	g.WantNodes(t, map[string]string{
		index + "Index":                    "component",
		index + "posts":                    "constant",
		"src/layouts/Base.astro::Base":     "component",
		"src/components/Card.astro::Card":  "component",
		"src/components/Card.astro::.card": "selector",
		index + ".lead":                    "selector",
		// Pages and endpoints.
		index + "route:GET /": "route",
		"src/pages/blog/[slug].astro::route:GET /blog/{slug}":       "route",
		"src/pages/docs/[...path].astro::route:GET /docs/{path...}": "route",
		"src/pages/api/likes.json.ts::route:GET /api/likes.json":    "route",
		"src/pages/api/likes.json.ts::route:POST /api/likes.json":   "route",
		"src/pages/api/[id].ts::route:/api/{id}":                    "route",
	})
	if n := g.Nodes[index+"posts"]; n.StartLine != 8 {
		t.Errorf("posts at line %d, want 8", n.StartLine)
	}
	g.WantEdges(t, map[string]string{
		// Frontmatter imports of every component kind, through a
		// tsconfig path too.
		"src/pages/index.astro -imports-> src/components/Card.astro":     ex,
		"src/pages/index.astro -imports-> src/components/Counter.svelte": ex,
		"src/pages/index.astro -imports-> src/components/Like.vue":       ex,
		"src/pages/index.astro -imports-> src/layouts/Base.astro":        ex,
		"src/layouts/Base.astro -imports-> src/styles/global.css":        ex,
		// Template tags, inside expressions too.
		index + "Index -references-> src/layouts/Base.astro::Base":              ex,
		index + "Index -references-> src/components/Card.astro::Card":           ex,
		index + "Index -references-> src/components/Counter.svelte::Counter":    ex,
		index + "Index -references-> src/components/Like.vue::Like":             ex,
		index + "Index -references-> " + index + "posts":                        ex,
		index + "posts -calls-> src/lib/posts.ts::getPosts":                     ex,
		"src/components/Card.astro::Card -calls-> src/lib/posts.ts::formatDate": ex,
		// A client <script>: its import, call and request.
		"src/pages/index.astro -imports-> src/lib/track.ts":                              ex,
		index + "Index -calls-> src/lib/track.ts::track":                                 ex,
		index + "Index -calls-> src/pages/api/likes.json.ts::route:POST /api/likes.json": inf,
		// Classes: class:list strings and keys, markup inside an
		// expression, and a global stylesheet by name.
		"src/components/Card.astro::Card -references-> src/components/Card.astro::.card":     ex,
		"src/components/Card.astro::Card -references-> src/components/Card.astro::.featured": ex,
		"src/pages/index.astro::Index -references-> " + index + ".lead":                      ex,
		"src/pages/index.astro::Index -references-> src/styles/global.css::.container":       inf,
		// Routes reference their components and handlers.
		index + "route:GET / -references-> " + index + "Index":                                                    ex,
		"src/pages/api/likes.json.ts::route:POST /api/likes.json -references-> src/pages/api/likes.json.ts::POST": ex,
		"src/pages/api/[id].ts::route:/api/{id} -references-> src/pages/api/[id].ts::ALL":                         ex,
	})
	for k := range g.Nodes {
		if strings.HasPrefix(k, "src/pages/_draft.astro::route:") {
			t.Errorf("underscore page routes: %s", k)
		}
	}
	// A quoted attribute is text in Astro: x-data="{ open: false }" is no
	// expression.
	g.NoEdges(t, index+"Index -references-> "+index+"open")
}

// A catch-all page at the root fits any path, so no request links to it;
// one under a literal segment still does.
func TestRootCatchAll(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/catchall", Extractor{})
	const root = "site/src/pages/[...path].astro::route:GET /{path...}"
	g.WantNodes(t, map[string]string{root: "route"})
	g.WantEdges(t, map[string]string{
		"site/src/lib/load.ts::load -calls-> site/src/pages/docs/[...page].astro::route:GET /docs/{page...}": inf,
	})
	g.NoEdges(t, "other/client.ts::call -calls-> "+root, "site/src/lib/load.ts::load -calls-> "+root)
}

func TestKitPaths(t *testing.T) {
	for sub, want := range map[string][]string{
		"":                       {"/"},
		"api/items/[id]":         {"/api/items/{id}"},
		"(app)/blog/[slug=word]": {"/blog/{slug}"},
		"[[lang]]/about":         {"/about", "/{lang}/about"},
		"docs/[...path]":         {"/docs/{path...}"},
		"[...rest]/edit":         {"/{rest}/edit"},
		"files/[a]-[b]":          {"/files/{a}"},
	} {
		if got := kitPaths(sub); !slices.Equal(got, want) {
			t.Errorf("kitPaths(%q) = %q, want %q", sub, got, want)
		}
	}
}

func TestSvelteView(t *testing.T) {
	src := []byte(`<script>
	let a = 1
</script>
{#if a > 0}<p title="x {b}" on:click|once={go} use:act>{@html c}</p>{:else if d}{/if}
{#each xs as x, i (x.id)}{x}{/each}{#await p then v}{v}{/await}{@const e = f(a)}
<!-- {hidden} -->`)
	c := parseMarkup("c.svelte", src)
	out := c.scriptOnly(src)
	if len(out) != len(src) {
		t.Fatalf("length %d, want %d", len(out), len(src))
	}
	got := strings.Join(strings.Fields(string(out)), " ")
	want := "; let a = 1 ; ; a > 0; ;b; ;go; ;act;; c; ; d; ; xs ;;x; ; p ;;v; ; f(a);"
	if got != want {
		t.Errorf("view:\n got %q\nwant %q", got, want)
	}
}
