package web

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract/sfc"
	"vouchersecurity.com/codeboard/internal/extract/vite"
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
// Only static imports of .css and .scss files count; ?url, ?raw,
// ?inline and ?worker imports give a URL or text, not styles. Imports of
// other modules are not followed: global stylesheets are imported from
// the entry module itself in the projects this was written for (Vite's
// own templates, Codeboard's web UI).

// cssImport matches a static import of a module, with or without
// bindings: import './a.css', import styles from './a.module.css'.
var cssImport = regexp.MustCompile(`(?m)(?:^|[;\s])import\s+(?:[\w$*{}\s,]+?\s+from\s+)?['"]([^'"\n]+)['"]`)

// maxEntrySource bounds an entry script read for its imports.
const maxEntrySource = 1 << 20

// scriptSheets returns the stylesheets src, a JavaScript or TypeScript
// module at rel, imports, as repository paths: relative specifiers from
// rel's directory, others through the Vite project's aliases and root.
func scriptSheets(src, rel string, p *vite.Project) []string {
	var out []string
	for _, m := range cssImport.FindAllStringSubmatch(src, -1) {
		spec, query, _ := strings.Cut(m[1], "?")
		if query != "" {
			continue // ?url, ?raw, ?inline, ?worker: not injected styles
		}
		if l := language(spec); l != "css" && l != "scss" {
			continue
		}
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
		if !slices.Contains(out, target) {
			out = append(out, target)
		}
	}
	return out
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
// entry scripts import, and returns each project's app-global stylesheets
// (by project directory): those every entry page of it loads.
func appSheets(fsys fs.FS, projects []vite.Project, docs []*doc) map[string][]string {
	byProject := map[string][][]string{}
	for _, d := range docs {
		if d.lang != "html" || len(d.scripts) == 0 {
			continue
		}
		p := vite.For(projects, d.rel)
		if p == nil {
			continue
		}
		var sheets []string
		for _, s := range d.scripts {
			st, err := fs.Stat(fsys, s)
			if err != nil || !st.Mode().IsRegular() || st.Size() > maxEntrySource {
				continue
			}
			src, err := fs.ReadFile(fsys, s)
			if err != nil {
				continue
			}
			for _, t := range scriptSheets(string(src), s, p) {
				if !slices.Contains(sheets, t) {
					sheets = append(sheets, t)
				}
			}
		}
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
