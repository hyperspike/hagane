package vite

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	for name, tc := range map[string]struct {
		src  string
		want Project
	}{
		"create-vue": {`import { fileURLToPath, URL } from 'node:url'
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// https://vite.dev/config/
export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url))
    },
  },
})`, Project{Dir: "web", Root: "web", Public: "web/public", OutDir: "web/dist", Aliases: []Alias{{"@", "web/src"}}}},
		"docs forms": {`export default {
  root: 'app',
  publicDir: "static",
  build: { outDir: '../../internal/webui/dist', emptyOutDir: true },
  resolve: {
    alias: [
      { find: '~', replacement: path.resolve(__dirname, 'app', "lib") },
      { find: /^#(.*)$/, replacement: path.resolve(__dirname, 'x') }, // a RegExp: skipped
      { find: 'shared', replacement: path.join(process.cwd(), '../shared') },
      { find: 'abs', replacement: '/assets' },
      { find: 'rel', replacement: './rel' }, // relative strings are not resolved
    ],
  },
}`, Project{Dir: "web", Root: "web/app", Public: "web/app/static", OutDir: "internal/webui/dist", Aliases: []Alias{
			{"~", "web/app/lib"}, {"shared", "shared"}, {"abs", "web/app/assets"}}}},
		"comments and no public": {`/* alias: { 'x': '/no' } */
export default { publicDir: false, resolve: { alias: { components: resolve(__dirname, './src/components') } } }`,
			Project{Dir: "web", Root: "web", OutDir: "web/dist", Aliases: []Alias{{"components", "web/src/components"}}}},
		"outside the repository": {`export default { resolve: { alias: { '@': path.resolve(__dirname, '../../..') } } }`,
			Project{Dir: "web", Root: "web", Public: "web/public", OutDir: "web/dist"}},
	} {
		got := Parse("web", tc.src)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, tc.want)
		}
	}
}

func TestResolve(t *testing.T) {
	p := Project{Dir: "web", Root: "web", Aliases: []Alias{{"@", "web/src"}, {"lib/", "web/lib"}}}
	for spec, want := range map[string]string{
		"@":             "web/src",
		"@/App.vue":     "web/src/App.vue",
		"@vue/runtime":  "", // a package, not the alias
		"lib/x":         "web/lib/x",
		"/src/main.ts":  "web/src/main.ts",
		"//cdn/x.js":    "",
		"./local":       "",
		"/../../escape": "",
	} {
		if got := p.Resolve(spec); got != want {
			t.Errorf("Resolve(%q) = %q, want %q", spec, got, want)
		}
	}
	projects := []Project{{Dir: "web/admin"}, {Dir: "web"}, {Dir: "."}}
	if got := For(projects, "web/admin/src/a.ts"); got.Dir != "web/admin" {
		t.Errorf("For admin: %s", got.Dir)
	}
	if got := For(projects, "docs/a.md"); got.Dir != "." {
		t.Errorf("For root: %s", got.Dir)
	}
	if got := For(projects[:2], "docs/a.md"); got != nil {
		t.Errorf("For outside: %+v", got)
	}
}

func TestFrameworks(t *testing.T) {
	kit := Project{Dir: "app", Root: "app", Public: "app/public", OutDir: "app/dist", Config: "app/vite.config.ts"}
	parseKit(&kit, `const config = {
	kit: {
		adapter: adapter(),
		// alias: { $nope: 'x' },
		alias: { $components: 'src/components', '$utils/*': './src/utils/*', $root: path.resolve(__dirname, 'x') },
		files: { lib: 'src/library', routes: 'src/pages' }
	}
};`)
	want := Project{Dir: "app", Root: "app", Public: "app/static", OutDir: "app/build", Config: "app/vite.config.ts",
		Framework: SvelteKit, Routes: "app/src/pages",
		Aliases: []Alias{{"$components", "app/src/components"}, {"$utils", "app/src/utils"}, {"$root", "app/x"}, {"$lib", "app/src/library"}}}
	if !reflect.DeepEqual(kit, want) {
		t.Errorf("kit:\n got %+v\nwant %+v", kit, want)
	}
	astro := Project{Dir: "site", Config: "site/astro.config.mjs"}
	parseAstro(&astro, `export default defineConfig({ srcDir: './app', vite: { resolve: { alias: { '~': '/app' } } } })`)
	want = Project{Dir: "site", Root: "site", Public: "site/public", OutDir: "site/dist", Config: "site/astro.config.mjs",
		Framework: Astro, Routes: "site/app/pages", Aliases: []Alias{{"~", "site/app"}}}
	if !reflect.DeepEqual(astro, want) {
		t.Errorf("astro:\n got %+v\nwant %+v", astro, want)
	}
}
