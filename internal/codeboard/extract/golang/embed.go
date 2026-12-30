package golang

import (
	"go/ast"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/vite"
)

// maxEmbedFiles bounds the files one //go:embed variable links to, so an
// embedded asset tree does not flood the graph. It is well above the
// migrations Hagane itself embeds (past 256 at 00653), which should all
// be linked.
const maxEmbedFiles = 1024

// emitEmbeds links a variable to the files its //go:embed directives
// embed: each pattern is matched against the corpus from the package
// directory, as the go command does, and a matched directory contributes
// its files (without . and _ names, unless the pattern starts with all:).
// Each is a references edge, extracted, through extract.Link.
//
// Embedded build output is usually not in the corpus (dist/ is
// gitignored). A pattern into a Vite project's build.outDir then links to
// the project instead, its index.html and config, inferred: the front end
// that build produces is what the variable serves.
func (e *emitter) emitEmbeds(rel string, d *ast.GenDecl, sp *ast.ValueSpec, key string) {
	var lines []*ast.Comment
	for _, cg := range []*ast.CommentGroup{sp.Doc, d.Doc} {
		if cg == nil {
			continue
		}
		for _, c := range cg.List {
			if strings.HasPrefix(c.Text, "//go:embed ") {
				lines = append(lines, c)
			}
		}
		if len(lines) > 0 {
			break // a spec's own directives, else its declaration's
		}
	}
	dir := path.Dir(rel)
	var files []string
	seen := map[string]bool{}
	for _, c := range lines {
		line := e.line(c.Pos())
		for _, pat := range embedPatterns(strings.TrimPrefix(c.Text, "//go:embed ")) {
			all := strings.HasPrefix(pat, "all:")
			pat = path.Join(dir, strings.TrimPrefix(pat, "all:"))
			matches, _ := fs.Glob(e.s.fsys, pat)
			found := false
			for _, m := range matches {
				for _, f := range e.embedFiles(m, all) {
					found = true
					if !seen[f] {
						seen[f] = true
						files = append(files, f)
						if len(files) <= maxEmbedFiles {
							e.embeds = append(e.embeds, extract.Ref{Src: key, Kind: "references", Line: line, Path: f})
						}
					}
				}
			}
			if !found {
				e.embedBuild(key, line, pat)
			}
		}
	}
	if len(files) > maxEmbedFiles {
		e.s.warnf("%s: %s embeds %d files; linked the first %d", rel, key, len(files), maxEmbedFiles)
	}
}

// embedFiles are the corpus files a matched path embeds, sorted.
func (e *emitter) embedFiles(p string, all bool) []string {
	st, err := fs.Stat(e.s.fsys, p)
	if err != nil {
		return nil
	}
	if !st.IsDir() {
		if e.s.opts.Include == nil || e.s.opts.Include(p) {
			return []string{p}
		}
		return nil
	}
	var out []string
	_ = fs.WalkDir(e.s.fsys, p, func(q string, de fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if q != p && !all && (strings.HasPrefix(de.Name(), ".") || strings.HasPrefix(de.Name(), "_")) {
			if de.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if de.Type().IsRegular() && (e.s.opts.Include == nil || e.s.opts.Include(q)) {
			out = append(out, q)
		}
		return nil
	})
	slices.Sort(out)
	return out
}

// embedBuild links a pattern that matched nothing in the corpus to the
// Vite project whose build output it names.
func (e *emitter) embedBuild(key string, line int, pat string) {
	if e.vite == nil {
		e.vite = vite.Projects(e.s.fsys, e.s.opts)
		if e.vite == nil {
			e.vite = []vite.Project{}
		}
	}
	base := staticPrefix(pat)
	for _, p := range e.vite {
		if p.OutDir == "" || base != p.OutDir && !strings.HasPrefix(base, p.OutDir+"/") {
			continue
		}
		for _, t := range []string{path.Join(p.Root, "index.html"), p.Config} {
			e.embeds = append(e.embeds, extract.Ref{Src: key, Kind: "references", Line: line, Path: t, Inferred: true})
		}
		return
	}
}

// staticPrefix is a pattern's leading directories before any glob
// character: "web/dist" for "web/dist/*.js".
func staticPrefix(pat string) string {
	var keep []string
	for _, seg := range strings.Split(pat, "/") {
		if strings.ContainsAny(seg, "*?[\\") {
			break
		}
		keep = append(keep, seg)
	}
	return strings.Join(keep, "/")
}

// embedPatterns splits a //go:embed line into patterns; quoted ones may
// hold spaces.
func embedPatterns(s string) []string {
	var out []string
	for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
		if s[0] == '"' || s[0] == '`' {
			if q, err := strconv.QuotedPrefix(s); err == nil {
				if v, err := strconv.Unquote(q); err == nil {
					out = append(out, v)
				}
				s = s[len(q):]
				continue
			}
		}
		i := strings.IndexAny(s, " \t")
		if i < 0 {
			i = len(s)
		}
		out = append(out, s[:i])
		s = s[i:]
	}
	return out
}
