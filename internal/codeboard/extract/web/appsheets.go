package web

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/sfc"
	"github.com/hyperspike/hagane/internal/codeboard/extract/vite"
)

// Stylesheets that scripts import. A bundler injects a stylesheet a
// module imports (import './app.css') into the page that loads the
// module, so:
//
//   - A component's own script importing a stylesheet loads it for that
//     component, as a <link> loads one for a page.
//   - In a Vite project, the stylesheets a page's entry script imports
//     (index.html's <script type="module" src="/src/main.ts">, then
//     import './styles/app.css') are global to the app: every component
//     of the project is drawn inside that page. When the project has
//     several entry pages, only the stylesheets every one of them loads
//     count, as no other is certain to be on the page.
//
// An entry's stylesheets are those of its whole static import graph: the
// entry script, the local modules and components it imports (import ...
// from, export ... from), and theirs, as Vite injects the CSS of every
// statically imported module into the page. Dynamic import() is not
// followed: those modules, and their styles, load later and only on some
// routes. Bare package specifiers are not followed either.
//
// Only static imports of .css and .scss files count; ?url, ?raw,
// ?inline and ?worker imports give a URL or text, not styles. Unscoped
// <style> blocks of imported components are global too at run time, but
// are not added: they resolve by name, as before.

// staticImport matches a static import or re-export of a module, with or
// without bindings: import './a.css', import styles from './a.module.css',
// export * from './b', export { c } from './c'.
var staticImport = regexp.MustCompile(`(?m)(?:^|[;\s])(?:import|export)\s+(?:(?:type\s+)?[\w$*{}\s,]+?\s+from\s+)?['"]([^'"\n]+)['"]`)

const (
	// maxEntrySource bounds a module read for its imports.
	maxEntrySource = 1 << 20
	// maxEntryModules bounds the modules one project's walk reads.
	maxEntryModules = 5000
)

// moduleExts are tried, in order, for an import without an extension, and
// as index files of a directory.
var moduleExts = []string{".ts", ".tsx", ".mts", ".js", ".jsx", ".mjs", ".vue", ".svelte", ".astro"}

// scriptSheets returns the stylesheets src, a JavaScript or TypeScript
// module at rel, imports, as repository paths: relative specifiers from
// rel's directory, others through the Vite project's aliases and root.
func scriptSheets(src, rel string, p *vite.Project) []string {
	sheets, _ := scriptImports(src, rel, p)
	return sheets
}

// scriptImports returns the stylesheets and the other local modules src
// statically imports, as repository paths (modules before any extension
// lookup).
func scriptImports(src, rel string, p *vite.Project) (sheets, modules []string) {
	for _, m := range staticImport.FindAllStringSubmatch(src, -1) {
		spec, query, _ := strings.Cut(m[1], "?")
		var target string
		switch {
		case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../"):
			target = path.Join(path.Dir(rel), spec)
		case p != nil:
			target = p.Resolve(spec)
		}
		if target == "" || target == ".." || strings.HasPrefix(target, "../") || path.IsAbs(target) {
			continue
		}
		switch l := language(spec); {
		case l == "css" || l == "scss":
			if query == "" && !slices.Contains(sheets, target) { // ?url, ?raw, ?inline: not injected styles
				sheets = append(sheets, target)
			}
		case l == "" || componentLang(l):
			if query == "" && !slices.Contains(modules, target) {
				modules = append(modules, target)
			}
		}
	}
	return sheets, modules
}

// moduleFile finds the file an import of target names: target itself, with
// a module extension, or a directory's index file. "" when none exists.
func moduleFile(fsys fs.FS, target string) string {
	regular := func(p string) bool {
		st, err := fs.Stat(fsys, p)
		return err == nil && st.Mode().IsRegular() && st.Size() <= maxEntrySource
	}
	if ext := path.Ext(target); ext != "" && slices.Contains(moduleExts, ext) {
		if regular(target) {
			return target
		}
		// TypeScript imports name .ts files by their .js output.
		if ext == ".js" || ext == ".mjs" || ext == ".jsx" {
			for _, e := range []string{".ts", ".mts", ".tsx"} {
				if t := strings.TrimSuffix(target, ext) + e; regular(t) {
					return t
				}
			}
		}
		return ""
	}
	for _, e := range moduleExts {
		if regular(target + e) {
			return target + e
		}
	}
	for _, e := range moduleExts {
		if t := path.Join(target, "index"+e); regular(t) {
			return t
		}
	}
	return ""
}

// graphSheets returns the stylesheets the static import graph from the
// entry modules imports, in walk order. It reads at most budget modules,
// shared with the caller's other walks, and caches each module's imports.
func graphSheets(fsys fs.FS, p *vite.Project, entries []string, cache map[string][2][]string, budget *int) []string {
	var sheets []string
	seen := map[string]bool{}
	queue := slices.Clone(entries)
	for len(queue) > 0 {
		m := queue[0]
		queue = queue[1:]
		if seen[m] {
			continue
		}
		seen[m] = true
		imp, ok := cache[m]
		if !ok {
			if *budget <= 0 {
				continue
			}
			*budget--
			src, err := fs.ReadFile(fsys, m)
			if err != nil || len(src) > maxEntrySource {
				cache[m] = imp
				continue
			}
			code := string(src)
			if l := language(m); componentLang(l) {
				code = componentScripts(src, l)
			}
			imp[0], imp[1] = scriptImports(code, m, p)
			cache[m] = imp
		}
		for _, s := range imp[0] {
			if !slices.Contains(sheets, s) {
				sheets = append(sheets, s)
			}
		}
		for _, t := range imp[1] {
			if f := moduleFile(fsys, t); f != "" && !seen[f] {
				queue = append(queue, f)
			}
		}
	}
	return sheets
}

// componentScripts is the script code of a component: its <script>
// blocks, and an Astro component's frontmatter.
func componentScripts(src []byte, lang string) string {
	var b strings.Builder
	if lang == "astro" {
		s := string(src)
		if rest, ok := strings.CutPrefix(strings.TrimLeft(s, " \t\r\n"), "---"); ok {
			if i := strings.Index(rest, "\n---"); i >= 0 {
				b.WriteString(rest[:i])
				b.WriteByte('\n')
			}
		}
	}
	for _, blk := range sfc.Parse(src) {
		if blk.Tag == "script" {
			b.Write(src[blk.Start:blk.End])
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// appSheets sets, for each page in a Vite project, the stylesheets its
// entry scripts' static import graphs import, and returns each project's app-global stylesheets
// (by project directory): those every entry page of it loads.
func appSheets(fsys fs.FS, projects []vite.Project, docs []*doc) map[string][]string {
	byProject := map[string][][]string{}
	cache := map[string][2][]string{}
	budget := maxEntryModules
	for _, d := range docs {
		if d.lang != "html" || len(d.scripts) == 0 {
			continue
		}
		p := vite.For(projects, d.rel)
		if p == nil {
			continue
		}
		var entries []string
		for _, s := range d.scripts {
			if f := moduleFile(fsys, s); f != "" {
				entries = append(entries, f)
			}
		}
		sheets := graphSheets(fsys, p, entries, cache, &budget)
		d.entrySheets = sheets
		byProject[p.Dir] = append(byProject[p.Dir], sheets)
	}
	out := map[string][]string{}
	for dir, pages := range byProject {
		common := slices.Clone(pages[0])
		for _, other := range pages[1:] {
			common = slices.DeleteFunc(common, func(s string) bool { return !slices.Contains(other, s) })
		}
		if len(common) > 0 {
			out[dir] = common
		}
	}
	return out
}
