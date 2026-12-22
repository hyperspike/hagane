package extract

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Links from code comments to the documents, diagrams and other files
// they name ("See docs/decisions/rls.md", "// diagram: docs/arch.drawio"),
// in every language, and from a directory's README to the packages it
// describes. See docs/decisions/extraction-coverage.md.

// commentStyle is how a language writes comments and strings.
type commentStyle struct {
	line   []string // line comment markers
	block  bool     // /* ... */
	quotes string   // string delimiters to skip
	// docStrings are Python's triple-quoted strings, read as comments.
	docStrings bool
}

var (
	slashStyle = commentStyle{line: []string{"//"}, block: true, quotes: "\"`"}
	jsStyle    = commentStyle{line: []string{"//"}, block: true, quotes: "\"'`"}
	hashStyle  = commentStyle{line: []string{"#"}, quotes: "\"'"}
	dashStyle  = commentStyle{line: []string{"--"}, quotes: "'"}
	semiStyle  = commentStyle{line: []string{";"}, quotes: "\"'`"}
)

// styleOf is the comment style of a file, by name.
func styleOf(rel string) (commentStyle, bool) {
	base := path.Base(rel)
	switch base {
	case "Makefile", "makefile", "GNUmakefile", "Dockerfile", "Containerfile", "justfile", "Justfile", ".justfile",
		"CMakeLists.txt", "Kconfig", "BUILD", "BUILD.bazel", "WORKSPACE", "Vagrantfile", "Gemfile", "Rakefile":
		return hashStyle, true
	}
	if strings.HasPrefix(base, "Dockerfile.") || strings.HasPrefix(base, "Kconfig.") {
		return hashStyle, true
	}
	switch strings.ToLower(path.Ext(base)) {
	case ".go", ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx", ".m", ".mm", ".java", ".kt", ".kts", ".scala",
		".cs", ".swift", ".rs", ".proto", ".cue", ".cedar", ".cedarschema", ".s", ".groovy", ".dart", ".zig", ".scss",
		".less":
		return slashStyle, true
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts", ".php":
		return jsStyle, true
	case ".css":
		return commentStyle{block: true, quotes: "\"'"}, true
	case ".py", ".pyi":
		s := hashStyle
		s.docStrings = true
		return s, true
	case ".sh", ".bash", ".zsh", ".rb", ".pl", ".pm", ".yaml", ".yml", ".toml", ".rego", ".mk", ".cmake", ".just",
		".ps1", ".psm1", ".r", ".nix", ".bzl", ".star", ".hcl", ".conf", ".ini", ".properties", ".dockerfile":
		return hashStyle, true
	case ".tf", ".tfvars":
		s := hashStyle
		s.line = []string{"#", "//"}
		s.block = true
		return s, true
	case ".sql", ".lua", ".hs", ".asn", ".asn1", ".ada", ".adb", ".ads":
		return dashStyle, true
	case ".asm", ".nasm", ".inc", ".mac":
		return semiStyle, true
	}
	return commentStyle{}, false
}

// comment is one comment's text and the lines it spans.
type commentText struct {
	text       string
	start, end int
	str        bool // a string literal, not a comment
}

// comments scans src for comments, skipping strings. It is a scanner, not
// a parser: a comment marker inside an unusual literal (a regular
// expression, a heredoc) may start a comment early, which at worst finds
// a path mention in code.
func comments(src string, st commentStyle) []commentText {
	var out []commentText
	line := 1
	// Consecutive line comments are one block, so a mention wrapped over
	// two lines stays near its sentence.
	var cur *commentText
	lastLine := -1
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}
	for i := 0; i < len(src); {
		c := src[i]
		if c == '\n' {
			line++
			i++
			continue
		}
		if st.docStrings && (strings.HasPrefix(src[i:], `"""`) || strings.HasPrefix(src[i:], `'''`)) {
			q := src[i : i+3]
			j := strings.Index(src[i+3:], q)
			if j < 0 {
				j = len(src) - i - 3
			}
			body := src[i+3 : i+3+j]
			flush()
			out = append(out, commentText{text: body, start: line, end: line + strings.Count(body, "\n")})
			line += strings.Count(src[i:min(i+6+j, len(src))], "\n")
			i = min(i+6+j, len(src))
			continue
		}
		if st.block && strings.HasPrefix(src[i:], "/*") {
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				j = len(src) - i - 2
			}
			body := src[i+2 : i+2+j]
			flush()
			out = append(out, commentText{text: body, start: line, end: line + strings.Count(body, "\n")})
			line += strings.Count(body, "\n")
			i = min(i+4+j, len(src))
			continue
		}
		marker := ""
		for _, m := range st.line {
			if strings.HasPrefix(src[i:], m) {
				marker = m
				break
			}
		}
		if marker != "" {
			j := strings.IndexByte(src[i:], '\n')
			if j < 0 {
				j = len(src) - i
			}
			text := src[i+len(marker) : i+j]
			if cur != nil && lastLine == line-1 {
				cur.text += "\n" + text
				cur.end = line
			} else {
				flush()
				cur = &commentText{text: text, start: line, end: line}
			}
			lastLine = line
			i += j
			continue
		}
		if strings.IndexByte(st.quotes, c) >= 0 {
			// Skip the string; an unclosed one ends at its line (or, for
			// backquotes, the file).
			j, start := i+1, line
			for j < len(src) && src[j] != c {
				if src[j] == '\\' && c != '`' {
					j++
					if j < len(src) && src[j] == '\n' {
						line++ // a continued line
					}
				} else if src[j] == '\n' {
					if c != '`' {
						break
					}
					line++
				}
				j++
			}
			if body := src[i+1 : min(j, len(src))]; len(body) < maxLiteral {
				flush()
				if c != '`' {
					body = strings.NewReplacer(`\"`, `"`, `\'`, `'`, `\\`, `\`).Replace(body)
				}
				out = append(out, commentText{text: body, start: start, end: line, str: true})
			}
			if j < len(src) && src[j] == '\n' {
				// An unclosed string ends at its line; the newline is
				// still counted, or every later line is off by one (a
				// Rust '"' char literal, an apostrophe).
				i = j
				continue
			}
			i = min(j+1, len(src))
			continue
		}
		i++
	}
	flush()
	return out
}

// mentionRe finds path-like words in comment text: a relative path with
// a slash, or a single document or diagram file name. URLs are not
// matched (a scheme's colon is not a path character).
var mentionRe = regexp.MustCompile(`(?:^|[\s(\[<"'` + "`" + `*])((?:\.{1,2}/)+[A-Za-z0-9_][A-Za-z0-9_.@+-]*(?:/[A-Za-z0-9_.@+-]+)*/?|[A-Za-z0-9_][A-Za-z0-9_.@+-]*(?:/[A-Za-z0-9_.@+-]+)+/?|[A-Za-z0-9_][A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]+)*\.(?:md|markdown|rst|adoc|drawio|dio|mmd|mermaid|dot|gv|cedar|cedarschema|rego|cue|proto|sql|asn1?))(#[A-Za-z0-9_.-]+)?`)

// codeFileRe finds bare code file names in comment text ("the Go
// `inspect` package's scan.go"). Paths with a directory are mentionRe's.
var codeFileRe = regexp.MustCompile(`(?:^|[\s(\[<"'` + "`" + `*])([A-Za-z0-9_][A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]+)*\.(?:go|rs|py|pyi|ts|tsx|mts|js|jsx|mjs|cjs|swift|c|h|cc|cpp|cxx|hpp|hh|m|mm|java|kt|scala|cs|zig|lua|rb|php|vue|svelte|sh|bash|tf))(?:$|[\s)\]>"'` + "`" + `*.,:;!?])`)

// mirrorMark is a comment stating that its file and another must change
// together: codeboard:mirrors <path>.
var mirrorMark = regexp.MustCompile(`codeboard:mirrors\s+(\S+)`)

// commentPass adds refs from code comments to the files and package
// directories they name, and README edges to the packages of their
// directory.
func commentPass(opts Options, files []codegraph.File) []Ref {
	fsys := FSOf(opts)
	exists := map[string]bool{}
	exist := func(p string) bool {
		if v, ok := exists[p]; ok {
			return v
		}
		st, err := fs.Stat(fsys, p)
		exists[p] = err == nil
		return err == nil && st != nil
	}
	var refs []Ref
	for i := range files {
		f := &files[i]
		st, ok := styleOf(f.Path)
		if !ok {
			continue
		}
		src, err := fs.ReadFile(fsys, f.Path)
		if err != nil || len(src) > maxCommentScan {
			continue
		}
		goFile := strings.HasSuffix(f.Path, ".go") // the Go extractor reads its literals
		for _, c := range comments(string(src), st) {
			if c.str {
				if !goFile {
					refs = append(refs, PolicyRefs(innermostAt(f, c.start), c.text, c.start)...)
				}
				continue
			}
			for _, m := range mirrorMark.FindAllStringSubmatchIndex(c.text, -1) {
				// codeboard:mirrors <path>: the two files must change
				// together (co-change.md). The mark is the file's, not a
				// declaration's.
				target, ok := resolveMention(f.Path, strings.TrimRight(c.text[m[2]:m[3]], ".,:;!?"), exist)
				if ok && target != f.Path {
					refs = append(refs, Ref{Src: f.Path, Kind: ChangesWith, Line: c.start + strings.Count(c.text[:m[0]], "\n"), Path: target})
				}
			}
			for _, m := range mentions(c.text) {
				target, ok := resolveMention(f.Path, m.path, exist)
				if !ok || (target == f.Path && m.key == "") {
					continue
				}
				line := c.start + m.line
				if m.key != "" {
					// A full key (api/openapi.yaml::/components/schemas/User)
					// names a declaration: it resolves exactly, as a
					// document's code span does, or not at all. It never
					// falls back to its file.
					refs = append(refs, Ref{Src: commentOwner(f, c, line), Kind: "references", Line: line,
						Span: target + "::" + m.key})
					continue
				}
				refs = append(refs, Ref{Src: commentOwner(f, c, line), Kind: "references", Line: line, Path: target,
					Fragment: m.frag})
			}
			refs = append(refs, codeFileRefs(f, c, exist)...)
		}
	}
	readmes(files)
	return refs
}

const (
	maxCommentScan = 2 << 20
	// maxLiteral: longer string literals are not names.
	maxLiteral = 300
)

// innermostAt is the narrowest declaration of f spanning line, else the
// file.
func innermostAt(f *codegraph.File, line int) string {
	best, span := f.Path, -1
	for _, n := range f.Nodes {
		if n.Kind == "file" || n.Key == f.Path || n.StartLine > line || max(n.EndLine, n.StartLine) < line {
			continue
		}
		if s := max(n.EndLine, n.StartLine) - n.StartLine; span < 0 || s < span {
			best, span = n.Key, s
		}
	}
	return best
}

type mention struct {
	path, frag string
	// key is what follows "::" when the path is the start of a node key
	// (`src/cart.rs::Cart.add`); the mention then names that node, not
	// the file.
	key  string
	line int // within the comment, from 0
}

// keyEnd ends the node key after a mentioned path's "::".
const keyEnd = " \t\r\n`\"')]"

func mentions(text string) []mention {
	var out []mention
	seen := map[string]bool{}
	for _, m := range mentionRe.FindAllStringSubmatchIndex(text, -1) {
		p := strings.TrimRight(text[m[2]:m[3]], ".,:;!?")
		frag, key := "", ""
		if m[4] >= 0 {
			frag = strings.TrimRight(text[m[4]+1:m[5]], ".,:;!?")
		} else if rest, ok := strings.CutPrefix(text[m[3]:], "::"); ok && m[3]-m[2] == len(p) {
			// The path's characters stop at the colon, so without this a
			// key would be read as its file alone.
			if i := strings.IndexAny(rest, keyEnd); i >= 0 {
				rest = rest[:i]
			}
			if key = strings.TrimRight(rest, ".,:;!?"); key == "" {
				continue // "path::" with nothing after it names no node
			}
		}
		id := p + "#" + frag + "::" + key
		if p == "" || seen[id] || strings.Contains(p, "//") || strings.HasPrefix(p, "/") {
			continue
		}
		seen[id] = true
		out = append(out, mention{path: p, frag: frag, key: key, line: strings.Count(text[:m[2]], "\n")})
	}
	return out
}

// codeFileRefs are the bare code file names in comment c of f: the file
// beside f or at the root when one is there, else a prose span the linker
// resolves by name, with the comment's line as the hint that tells files
// of one name apart.
func codeFileRefs(f *codegraph.File, c commentText, exist func(string) bool) []Ref {
	var out []Ref
	seen := map[string]bool{}
	lines := strings.Split(c.text, "\n")
	for _, m := range codeFileRe.FindAllStringSubmatchIndex(c.text, -1) {
		name := c.text[m[2]:m[3]]
		if seen[name] || name == path.Base(f.Path) || strings.HasPrefix(c.text[m[3]:], "::") {
			continue // a key without its directory (cart.rs::Cart) names no file
		}
		seen[name] = true
		at := strings.Count(c.text[:m[2]], "\n")
		line := c.start + at
		owner := commentOwner(f, c, line)
		if target, ok := resolveMention(f.Path, name, exist); ok {
			if target != f.Path {
				out = append(out, Ref{Src: owner, Kind: "references", Line: line, Path: target})
			}
			continue
		}
		out = append(out, Ref{Src: owner, Kind: "references", Line: line, Span: name, Prose: true, Hint: lines[at]})
	}
	return out
}

// resolveMention resolves a mentioned path: ./ and ../ against the
// file's directory; others against the repository root, then the file's
// directory; a bare file name the other way round. Only paths that
// exist are kept.
func resolveMention(from, p string, exists func(string) bool) (string, bool) {
	p = strings.TrimSuffix(p, "/")
	dir := path.Dir(from)
	var cands []string
	switch {
	case strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../"):
		cands = []string{path.Join(dir, p)}
	case !strings.Contains(p, "/"):
		// A bare file name (README.md) is most likely the one beside it.
		cands = []string{path.Join(dir, p), p}
	default:
		cands = []string{path.Clean(p), path.Join(dir, p)}
	}
	for _, c := range cands {
		if c == "." || strings.HasPrefix(c, "../") || path.IsAbs(c) {
			continue
		}
		if exists(c) {
			return c, true
		}
	}
	return "", false
}

// commentOwner is the node a comment belongs to: the declaration it
// documents (starting on the line after it), else the innermost one
// spanning the mention, else the file.
func commentOwner(f *codegraph.File, c commentText, line int) string {
	best, span := "", 0
	for _, n := range f.Nodes {
		if n.Kind == "file" || n.Key == f.Path {
			continue
		}
		if n.StartLine == c.end+1 {
			s := max(n.EndLine, n.StartLine) - n.StartLine
			if best == "" || s > span { // the outermost declaration starting there
				best, span = n.Key, s
			}
		}
	}
	if best != "" {
		return best
	}
	for _, n := range f.Nodes {
		if n.Kind == "file" || n.Key == f.Path || n.StartLine > line || max(n.EndLine, n.StartLine) < line {
			continue
		}
		if s := max(n.EndLine, n.StartLine) - n.StartLine; best == "" || s < span {
			best, span = n.Key, s
		}
	}
	if best == "" {
		return f.Path
	}
	return best
}

// readmes links a directory's README to the packages declared in that
// directory (a Go, Java, CUE or Rego package): inferred, by convention.
func readmes(files []codegraph.File) {
	pkgs := map[string][]string{}  // dir -> package keys
	names := map[string][]string{} // dir -> qualified names, one key each
	for _, f := range files {
		for _, n := range f.Nodes {
			if n.Kind != "package" {
				continue
			}
			d, q := path.Dir(f.Path), n.QualifiedName
			if q == "" {
				q = n.Key
			}
			// A package declared in every file (Rego) is one package.
			if !slices.Contains(names[d], q) {
				names[d] = append(names[d], q)
				pkgs[d] = append(pkgs[d], n.Key)
			}
		}
	}
	for i := range files {
		f := &files[i]
		base := strings.ToLower(path.Base(f.Path))
		if base != "readme.md" && base != "readme.markdown" && base != "readme.rst" && base != "readme" {
			continue
		}
		ks := pkgs[path.Dir(f.Path)]
		if len(ks) == 0 || len(ks) > maxReadmePackages {
			continue
		}
		for _, k := range ks {
			f.Edges = append(f.Edges, codegraph.Edge{Src: f.Path, Dst: k, Kind: "references",
				Provenance: codegraph.ProvenanceInferred, Confidence: linkUnique, Line: 1})
		}
	}
}

// maxReadmePackages: a directory declaring more packages than this (a
// Rego bundle, one package per file) is not described by its README as a
// package.
const maxReadmePackages = 3
