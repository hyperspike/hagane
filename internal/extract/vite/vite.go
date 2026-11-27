// Package vite reads the parts of Vite projects that change how paths
// resolve: a project's root, its public directory and its resolve.alias
// entries. Several extractors use it: TypeScript for imports, web for
// root-absolute paths in index.html and Vue templates.
//
// Configs are read as text, not evaluated. Literal options are understood,
// and alias targets in the forms create-vue and the Vite documentation
// generate: path.resolve or path.join from __dirname (or process.cwd()),
// fileURLToPath(new URL('./x', import.meta.url)), and root-relative strings
// ('/src'). Anything else, regular-expression finds included, is skipped.
// See docs/decisions/extraction-coverage.md (Vite front ends).
package vite

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract"
)

// configNames are the files that make a directory a Vite project.
var configNames = []string{"vite.config.ts", "vite.config.mts", "vite.config.cts", "vite.config.js", "vite.config.mjs", "vite.config.cjs"}

// IsConfig reports whether a file name is a Vite config.
func IsConfig(name string) bool { return slices.Contains(configNames, name) }

// Project is a Vite project. Paths are clean and repository-relative.
type Project struct {
	// Dir holds the config; Root is where root-absolute paths ("/src/x")
	// start (Dir unless the config sets root); Public is the public
	// directory, served at the root ("" when disabled).
	Dir, Root, Public string
	// Config is the config file; OutDir is where vite build writes
	// (build.outDir, relative to Root; Root/dist by default).
	Config, OutDir string
	Aliases        []Alias
}

// Alias is a resolve.alias entry with a string find.
type Alias struct {
	Find   string
	Target string // repository-relative
}

// Projects reads every Vite config in the corpus, deepest directory first,
// so the first project containing a file is its own.
func Projects(fsys fs.FS, opts extract.Options) []Project {
	var out []Project
	seen := map[string]bool{}
	_ = extract.WalkFiles(fsys, opts, IsConfig, func(rel string) error {
		dir := path.Dir(rel)
		if seen[dir] {
			return nil // one config per directory, the first by name
		}
		src, err := fs.ReadFile(fsys, rel)
		if err != nil {
			return nil
		}
		seen[dir] = true
		p := Parse(dir, string(src))
		p.Config = rel
		out = append(out, p)
		return nil
	})
	slices.SortStableFunc(out, func(a, b Project) int {
		if d := strings.Count(b.Dir, "/") - strings.Count(a.Dir, "/"); d != 0 {
			return d
		}
		return strings.Compare(a.Dir, b.Dir)
	})
	return out
}

// For returns the project a repository-relative file belongs to, or nil.
func For(projects []Project, rel string) *Project {
	for i := range projects {
		if d := projects[i].Dir; d == "." || strings.HasPrefix(rel, d+"/") {
			return &projects[i]
		}
	}
	return nil
}

var (
	rootOpt   = regexp.MustCompile(`(?:^|[{,\s])root\s*:\s*(?:'([^']*)'|"([^"]*)")`)
	outDirOpt = regexp.MustCompile(`(?:^|[{,\s])outDir\s*:\s*(?:'([^']*)'|"([^"]*)")`)
	publicOpt = regexp.MustCompile(`(?:^|[{,\s])publicDir\s*:\s*(?:'([^']*)'|"([^"]*)"|(false))`)
	aliasOpt  = regexp.MustCompile(`\balias\s*:\s*`)
)

// Parse reads a config's text, found in directory dir.
func Parse(dir, src string) Project {
	src = stripComments(src)
	p := Project{Dir: dir, Root: dir}
	if m := rootOpt.FindStringSubmatch(src); m != nil {
		p.Root = clean(dir, m[1]+m[2])
	}
	p.Public = clean(p.Root, "public")
	if m := publicOpt.FindStringSubmatch(src); m != nil {
		if m[3] == "false" {
			p.Public = ""
		} else {
			p.Public = clean(p.Root, m[1]+m[2])
		}
	}
	p.OutDir = clean(p.Root, "dist")
	if m := outDirOpt.FindStringSubmatch(src); m != nil {
		p.OutDir = clean(p.Root, m[1]+m[2])
	}
	if loc := aliasOpt.FindStringIndex(src); loc != nil {
		p.Aliases = aliases(dir, p.Root, src[loc[1]:])
	}
	return p
}

// aliases reads the object or array that starts src.
func aliases(dir, root, src string) []Alias {
	if src == "" {
		return nil
	}
	body, ok := balanced(src)
	if !ok {
		return nil
	}
	var out []Alias
	switch src[0] {
	case '{': // { '@': target, ... }
		for _, e := range splitTop(body) {
			k, v, ok := cutTop(e, ':')
			if !ok {
				continue
			}
			if t := target(dir, root, v); t != "" {
				if f := unquote(k); f != "" {
					out = append(out, Alias{Find: f, Target: t})
				}
			}
		}
	case '[': // [{ find: '@', replacement: target }, ...]
		for _, e := range splitTop(body) {
			e = strings.TrimSpace(e)
			if !strings.HasPrefix(e, "{") {
				continue
			}
			obj, ok := balanced(e)
			if !ok {
				continue
			}
			var find, repl string
			for _, f := range splitTop(obj) {
				if k, v, ok := cutTop(f, ':'); ok {
					switch strings.TrimSpace(k) {
					case "find":
						find = unquote(v) // a regular expression is not a string
					case "replacement":
						repl = v
					}
				}
			}
			if t := target(dir, root, repl); find != "" && t != "" {
				out = append(out, Alias{Find: find, Target: t})
			}
		}
	}
	return out
}

var (
	resolveCall = regexp.MustCompile(`^(?:path\.)?(?:resolve|join)\s*\(\s*(?:__dirname|process\.cwd\(\s*\)|import\.meta\.dirname)\s*((?:,\s*(?:'[^']*'|"[^"]*"|` + "`[^`$]*`" + `)\s*)*),?\s*\)$`)
	urlCall     = regexp.MustCompile(`^(?:url\.)?fileURLToPath\s*\(\s*new\s+URL\s*\(\s*(?:'([^']*)'|"([^"]*)")\s*,\s*import\.meta\.url\s*\)\s*\)$`)
	stringArg   = regexp.MustCompile(`'([^']*)'|"([^"]*)"|` + "`([^`]*)`")
)

// target is an alias replacement as a repository path, or "".
func target(dir, root, expr string) string {
	expr = strings.TrimSpace(expr)
	if s := unquote(expr); s != "" {
		// Relative strings are used as written by Vite, not resolved;
		// root-relative ones resolve from the project root.
		if strings.HasPrefix(s, "/") {
			return clean(root, strings.TrimPrefix(s, "/"))
		}
		return ""
	}
	if m := urlCall.FindStringSubmatch(expr); m != nil {
		return clean(dir, m[1]+m[2])
	}
	if m := resolveCall.FindStringSubmatch(expr); m != nil {
		parts := []string{}
		for _, a := range stringArg.FindAllStringSubmatch(m[1], -1) {
			parts = append(parts, a[1]+a[2]+a[3])
		}
		return clean(dir, path.Join(parts...))
	}
	return ""
}

// clean joins a relative path to a directory; "" when it leaves the
// repository.
func clean(dir, rel string) string {
	if strings.HasPrefix(rel, "/") {
		return "" // a file-system path outside the repository
	}
	p := path.Join(dir, rel)
	if p == ".." || strings.HasPrefix(p, "../") {
		return ""
	}
	return p
}

// unquote returns a string literal's value, or "" if s is not one.
func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '\'' || s[0] == '"' || s[0] == '`') && s[len(s)-1] == s[0] {
		v := s[1 : len(s)-1]
		if s[0] == '`' && strings.Contains(v, "${") {
			return ""
		}
		return v
	}
	if isIdent(s) {
		return s // an unquoted object key
	}
	return ""
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		letter := c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		digit := i > 0 && c >= '0' && c <= '9'
		if !letter && !digit {
			return false
		}
	}
	return true
}

// balanced returns the text inside the bracket that starts s.
func balanced(s string) (string, bool) {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\'', '"', '`':
			i = skipString(s, i)
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			depth--
			if depth == 0 {
				return s[1:i], true
			}
		}
	}
	return "", false
}

// skipString returns the index of the quote closing the string at i.
func skipString(s string, i int) int {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case q:
			return j
		}
	}
	return len(s)
}

// splitTop splits on commas outside brackets and strings.
func splitTop(s string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\'', '"', '`':
			i = skipString(s, i)
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	if strings.TrimSpace(s[start:]) != "" {
		out = append(out, s[start:])
	}
	return out
}

// cutTop cuts s at the first sep outside brackets and strings.
func cutTop(s string, sep byte) (before, after string, ok bool) {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\'', '"', '`':
			i = skipString(s, i)
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			depth--
		default:
			if c == sep && depth == 0 {
				return s[:i], s[i+1:], true
			}
		}
	}
	return s, "", false
}

// stripComments blanks // and /* */ comments outside strings.
func stripComments(s string) string {
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\'', '"', '`':
			i = skipString(s, i)
		case '/':
			if i+1 >= len(b) {
				continue
			}
			switch b[i+1] {
			case '/':
				for i < len(b) && b[i] != '\n' {
					b[i] = ' '
					i++
				}
			case '*':
				end := strings.Index(s[i+2:], "*/")
				stop := len(b)
				if end >= 0 {
					stop = i + 2 + end + 2
				}
				for ; i < stop; i++ {
					if b[i] != '\n' {
						b[i] = ' '
					}
				}
				i--
			}
		}
	}
	return string(b)
}

// Resolve maps an import specifier written in a file of project p through
// its aliases, or a root-absolute one ("/src/x") from its root. It returns
// the repository path the specifier names, before any extension lookup,
// or "".
func (p *Project) Resolve(spec string) string {
	for _, a := range p.Aliases {
		switch {
		case spec == a.Find:
			return a.Target
		case strings.HasPrefix(spec, strings.TrimSuffix(a.Find, "/")+"/"):
			return path.Join(a.Target, spec[len(strings.TrimSuffix(a.Find, "/"))+1:])
		}
	}
	if strings.HasPrefix(spec, "/") && !strings.HasPrefix(spec, "//") {
		return clean(p.Root, strings.TrimPrefix(spec, "/"))
	}
	return ""
}
