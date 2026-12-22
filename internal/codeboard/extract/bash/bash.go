// Package bash extracts shell scripts (`.sh`, `.bash`, and extensionless
// files with an sh or bash shebang) into the code graph with tree-sitter:
// a `function` node per function (`scripts/release.sh::build_image`),
// `source` and `.` as imports, calls to functions of the script or of the
// scripts it sources (transitively), and references to the repository
// scripts, Go packages and Dockerfiles it runs.
//
// Paths are evaluated, not just read: `$0`, `${BASH_SOURCE[0]}`, `dirname`,
// `cd X && pwd`, `${0%/*}`, `git rev-parse --show-toplevel` and variables
// assigned from them, so `source "$DIR/lib.sh"` and `"$ROOT/hack/gen.sh"`
// resolve. A literal relative path is taken from the script's directory
// when that file exists, else from the repository root. See
// docs/decisions/extraction-coverage.md.
package bash

import (
	"bytes"
	"context"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/complexity"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Extractor is the shell script extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "bash" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// shebangLen bounds how much of an extensionless file is read to find its
// interpreter.
const shebangLen = 128

var shebang = regexp.MustCompile(`^#!\s*(?:/usr/bin/env\s+(?:-S\s+)?)?(?:\S*/)?(?:ba|da)?sh(?:\s|$)`)

// IsScript reports whether a file is a shell script: by extension, or for
// an extensionless file by its shebang (only the first bytes are read).
func IsScript(fsys fs.FS, rel string) bool {
	switch path.Ext(rel) {
	case ".sh", ".bash":
		return true
	case "":
	default:
		return false
	}
	f, err := fsys.Open(rel)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, shebangLen)
	n, _ := f.Read(buf)
	line, _, _ := bytes.Cut(buf[:n], []byte("\n"))
	return shebang.Match(line)
}

// hiddenPath reports whether an element of p starts with a dot.
func hiddenPath(p string) bool {
	return slices.ContainsFunc(strings.Split(p, "/"), func(e string) bool { return strings.HasPrefix(e, ".") })
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		e := path.Ext(name)
		return e == ".sh" || e == ".bash" || e == ""
	}, func(rel string) error {
		if IsScript(fsys, rel) {
			paths = append(paths, rel)
		}
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	exists := func(p string) bool {
		st, err := fs.Stat(fsys, p)
		return err == nil && st.Mode().IsRegular()
	}
	raws, ok, warnings, err := ts.ParseFiles(ctx, fsys, paths, func(string) *ts.Language { return ts.Bash },
		func(rel string, tree *ts.Tree) *raw {
			r := parseFile(rel, tree, exists)
			complexity.Measure(tree, complexity.Bash, r.mod.Defs)
			return r
		})
	if err != nil {
		return nil, nil, nil, err
	}
	var (
		mods []*resolve.Module
		refs []extract.Ref
	)
	parsed := map[string]bool{}
	for i, r := range raws {
		if ok[i] {
			parsed[r.mod.Path] = true
		}
	}
	for i, r := range raws {
		if !ok[i] {
			continue
		}
		for _, s := range r.sources {
			// A sourced path in the repository that is no file there
			// (codegraph.AttrUnresolvedImports). ~ is the user's home, and
			// a hidden element (.env, .local/env) is usually local,
			// untracked configuration.
			if !exists(s.path) && !strings.HasPrefix(s.path, "~") && !hiddenPath(s.path) {
				r.mod.MissingImports = append(r.mod.MissingImports, s.line)
			}
			if parsed[s.path] {
				r.mod.Imports = append(r.mod.Imports, &resolve.Import{Line: s.line, File: s.path, Star: true})
			} else {
				refs = append(refs, extract.Ref{Src: r.mod.Path, Kind: "imports", Line: s.line, Path: s.path})
			}
		}
		mods = append(mods, r.mod)
		refs = append(refs, r.refs...)
	}
	out, w := resolve.Resolve(mods)
	return out, refs, append(warnings, w...), nil
}

type raw struct {
	mod     *resolve.Module
	sources []source
	refs    []extract.Ref
}

type source struct {
	line int
	path string
}

// file is the parser state for one script.
type file struct {
	rel, dir string
	r        *raw
	exists   func(string) bool
	vars     map[string]string // variables holding repository paths
	assigned map[string]bool   // every variable the script assigns
	reads    []read
	refSeen  map[[3]string]bool
}

type read struct {
	name string
	line int
}

func parseFile(rel string, tree *ts.Tree, exists func(string) bool) *raw {
	src := tree.Source()
	r := &raw{mod: &resolve.Module{Path: rel, Language: "bash", Lines: lineCount(src), Test: isTest(rel), Generated: extract.IsGenerated(src), NameFallback: true}}
	f := &file{rel: rel, dir: path.Dir(rel), r: r, exists: exists, vars: map[string]string{}, assigned: map[string]bool{},
		refSeen: map[[3]string]bool{}}
	root := tree.Root()
	r.mod.Summary = fileSummary(root)
	// Functions first, so calls before a definition resolve.
	root.Walk(func(n ts.Node) bool {
		if n.Kind() == "function_definition" {
			name := n.ChildByField("name").Text()
			if name == "" {
				return true
			}
			d := &resolve.Def{Key: rel + "::" + name, Kind: "function", Name: name, Qualified: name,
				StartLine: n.StartLine(), EndLine: n.EndLine(), SpanStart: n.StartByte(), SpanEnd: n.EndByte(),
				Signature: signature(n)}
			if doc, start := comments(n); doc != "" {
				d.Summary, d.SpanStart = doc, start
			}
			r.mod.Defs = append(r.mod.Defs, d)
		}
		return true
	})
	f.walk(root, nil)
	for _, rd := range f.reads {
		if !f.assigned[rd.name] && !special[rd.name] && isEnvLike(rd.name) {
			r.mod.AddEnv(rd.name, rd.line, false)
		}
	}
	r.mod.Compact()
	return r
}

// commands are programs and builtins scripts run constantly; a function of
// the same name elsewhere (a mock, a wrapper) is not what they call.
var commands = map[string]bool{}

func init() {
	for _, c := range strings.Fields(`awk basename bash cat cd chmod chown cp curl cut date declare dirname docker echo
		env eval exec exit export false find git go grep gzip head helm jq kill kubectl ln local ls make mkdir
		mktemp mv node npm npx openssl printf pwd python python3 read readlink realpath return rm sed set
		shift sleep sort source tail tar tee terraform test touch tr true trap uname uniq unset wait wc wget
		xargs yq`) {
		commands[c] = true
	}
}

// special are shell and bash variables that are not the environment's.
var special = map[string]bool{}

func init() {
	for _, v := range strings.Fields(`BASH BASHOPTS BASHPID BASH_ALIASES BASH_ARGC BASH_ARGV BASH_COMMAND BASH_LINENO
		BASH_REMATCH BASH_SOURCE BASH_SUBSHELL BASH_VERSINFO BASH_VERSION COLUMNS COMP_CWORD COMP_LINE COMP_WORDS
		COMPREPLY DIRSTACK EPOCHREALTIME EPOCHSECONDS EUID FUNCNAME GROUPS HISTCMD HOSTNAME HOSTTYPE IFS LINENO LINES
		MACHTYPE OLDPWD OPTARG OPTERR OPTIND OSTYPE PIPESTATUS PPID PS1 PS2 PS4 PWD RANDOM REPLY SECONDS SHELLOPTS
		SHLVL SRANDOM UID`) {
		special[v] = true
	}
}

// isEnvLike: environment variables are upper case by convention; lower-case
// names are the script's own.
func isEnvLike(name string) bool {
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for _, c := range name {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func isTest(rel string) bool {
	for _, s := range strings.Split(path.Dir(rel), "/") {
		if s == "test" || s == "tests" {
			return true
		}
	}
	b := path.Base(rel)
	return strings.HasSuffix(b, "_test.sh") || strings.HasPrefix(b, "test_") || strings.HasSuffix(b, ".bats")
}

// walk visits nodes in source order; d is the enclosing function.
func (f *file) walk(n ts.Node, d *resolve.Def) {
	switch n.Kind() {
	case "function_definition":
		if name := n.ChildByField("name").Text(); name != "" {
			for _, x := range f.r.mod.Defs {
				if x.Name == name && x.StartLine == n.StartLine() {
					d = x
				}
			}
		}
	case "variable_assignment":
		f.assign(n, d)
	case "declaration_command":
		export := strings.HasPrefix(n.Text(), "export")
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "variable_assignment":
				if name := c.ChildByField("name").Text(); export && !special[name] {
					f.r.mod.AddEnv(name, c.StartLine(), true)
				}
			case "variable_name":
				if export && !special[c.Text()] {
					f.r.mod.AddEnv(c.Text(), c.StartLine(), true)
				}
			}
		}
	case "command":
		f.command(n, d)
	case "simple_expansion", "expansion":
		if v := n.ChildOfKind("variable_name"); !v.IsNull() {
			f.reads = append(f.reads, read{v.Text(), n.StartLine()})
		}
	case "comment":
		if n.StartLine() > 1 || !strings.HasPrefix(n.Text(), "#!") {
			f.r.mod.Comments = append(f.r.mod.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: n.Text()})
		}
		return
	}
	for _, c := range n.Children() {
		f.walk(c, d)
	}
}

// assign records a variable assignment: whether the variable is the
// script's own, and its value when that is a repository path.
func (f *file) assign(n ts.Node, d *resolve.Def) {
	name := n.ChildByField("name").Text()
	f.assigned[name] = true
	if v, ok := f.eval(n.ChildByField("value")); ok && v.path {
		f.vars[name] = v.s
	} else {
		delete(f.vars, name)
	}
	// NAME=value cmd: the command's environment.
	if p := n.Parent(); p.Kind() == "command" && !special[name] {
		f.r.mod.AddEnv(name, n.StartLine(), true)
	}
}

// value is an evaluated word: its text, and whether it is a repository
// path (from $0, BASH_SOURCE or a variable holding one) rather than text
// as written.
type value struct {
	s    string
	path bool
}

// eval evaluates a word as far as the script itself determines it.
func (f *file) eval(n ts.Node) (value, bool) {
	switch n.Kind() {
	case "word", "number":
		return value{s: n.Text()}, true
	case "raw_string":
		return value{s: strings.Trim(n.Text(), "'")}, true
	case "string", "concatenation":
		var out value
		for i, c := range n.NamedChildren() {
			v, ok := f.eval(c)
			if !ok {
				return value{}, false
			}
			if i == 0 {
				out.path = v.path
			}
			out.s += v.s
		}
		if n.Kind() == "string" && len(n.NamedChildren()) == 0 {
			return value{}, true
		}
		if out.path {
			p, ok := clean(out.s)
			return value{p, true}, ok
		}
		return out, true
	case "string_content":
		return value{s: n.Text()}, true
	case "simple_expansion", "expansion":
		return f.expand(n)
	case "command_substitution":
		return f.substitute(n)
	}
	return value{}, false
}

// clean is a repository-relative path, if p stays inside the repository.
func clean(p string) (string, bool) {
	p = path.Clean(p)
	if p == ".." || strings.HasPrefix(p, "../") || path.IsAbs(p) {
		return "", false
	}
	return p, true
}

// expand evaluates $X, ${X}, ${X:-default}, ${BASH_SOURCE[0]} and
// ${0%/*}.
func (f *file) expand(n ts.Node) (value, bool) {
	var name string
	if v := n.ChildOfKind("variable_name"); !v.IsNull() {
		name = v.Text()
	} else if v := n.ChildOfKind("special_variable_name"); !v.IsNull() {
		name = v.Text()
	} else if s := n.ChildOfKind("subscript"); !s.IsNull() {
		if s.ChildByField("name").Text() == "BASH_SOURCE" && s.ChildByField("index").Text() == "0" {
			name = "BASH_SOURCE"
		}
	}
	var v value
	switch {
	case name == "0" || name == "BASH_SOURCE":
		v = value{f.rel, true}
	case f.vars[name] != "":
		v = value{f.vars[name], true}
	default:
		return value{}, false
	}
	op := n.ChildByField("operator").Text()
	switch {
	case op == "":
	case op == "%" && strings.Contains(n.Text(), "%/*}"):
		v.s = path.Dir(v.s)
	case op == ":-" || op == "-":
	default:
		return value{}, false
	}
	return v, true
}

// substitute evaluates $(dirname X), $(cd X && pwd), $(realpath X),
// $(readlink -f X) and $(git rev-parse --show-toplevel).
func (f *file) substitute(n ts.Node) (value, bool) {
	var cmds []ts.Node
	n.Walk(func(x ts.Node) bool {
		if x.Kind() == "command" {
			cmds = append(cmds, x)
			return false
		}
		return x == n || x.Kind() == "list" || x.Kind() == "pipeline"
	})
	if len(cmds) == 0 {
		return value{}, false
	}
	first := cmds[0]
	name := first.ChildByField("name").Text()
	args := first.ChildrenByField("argument")
	arg := func(i int) (value, bool) {
		if i >= len(args) {
			return value{}, false
		}
		return f.eval(args[i])
	}
	switch name {
	case "dirname":
		if v, ok := arg(0); ok && v.path {
			return value{path.Dir(v.s), true}, true
		}
	case "cd":
		if len(cmds) >= 2 && cmds[len(cmds)-1].ChildByField("name").Text() == "pwd" {
			if v, ok := arg(0); ok && v.path {
				return v, true
			}
		}
	case "realpath", "readlink":
		for i := range args {
			if v, ok := arg(i); ok && v.path {
				return v, true
			}
		}
	case "git":
		if strings.Contains(first.Text(), "--show-toplevel") {
			return value{".", true}, true
		}
	}
	return value{}, false
}

// command handles a command: source, a function call, or a program that
// may be a repository script, Go package or Dockerfile.
func (f *file) command(n ts.Node, d *resolve.Def) {
	nameNode := n.ChildByField("name")
	if nameNode.IsNull() {
		return
	}
	nv, nok := f.eval(nameNode.NamedChildren()[0])
	args := n.ChildrenByField("argument")
	line := n.StartLine()
	if nok && !nv.path && (nv.s == "source" || nv.s == ".") && len(args) > 0 {
		if p, ok := f.pathOf(args[0]); ok {
			f.r.sources = append(f.r.sources, source{line, p})
		}
		return
	}
	if nok && !nv.path && !strings.Contains(nv.s, "/") {
		// Common commands are never matched to a function by name.
		use := resolve.Use{Path: []string{nv.s}, Line: line, Call: true, Strict: commands[nv.s]}
		if d == nil {
			f.r.mod.AddUse(use)
		} else {
			d.AddUse(use)
		}
	}
	// The command line, with words the script determines evaluated and
	// repository paths remembered, for the shared command recogniser.
	rooted := map[string]bool{}
	words := []string{}
	for _, w := range append([]ts.Node{nameNode.NamedChildren()[0]}, args...) {
		v, ok := f.eval(w)
		if !ok {
			words = append(words, "$")
			continue
		}
		if v.path {
			rooted[v.s] = true
		}
		if strings.ContainsAny(v.s, " \t") {
			v.s = "$" // a word with spaces is not a path we follow
		}
		words = append(words, v.s)
	}
	if len(words) > 1 {
		src := f.rel
		if d != nil {
			src = d.Key
		}
		f.r.refs = append(f.r.refs, extract.Ref{Src: src, Kind: "references", Line: line, Command: strings.Join(words, " ")})
	}
	for _, t := range extract.CommandTargets(strings.Join(words, " ")) {
		p := t.Path
		if !rooted[p] {
			var ok bool
			if p, ok = f.relative(p); !ok {
				continue
			}
		}
		src := f.rel
		if d != nil {
			src = d.Key
		}
		if k := [3]string{src, p, t.Kind}; !f.refSeen[k] {
			f.refSeen[k] = true
			f.r.refs = append(f.r.refs, extract.Ref{Src: src, Kind: "references", Line: line, Path: p})
		}
		for _, img := range t.Images {
			f.r.refs = append(f.r.refs, extract.Ref{Src: src, Path: p, Image: img})
		}
		if t.Context != "" {
			c := t.Context
			if !rooted[c] {
				var ok bool
				if c, ok = f.relative(c); !ok {
					continue
				}
			}
			f.r.refs = append(f.r.refs, extract.Ref{Src: src, Path: p, Context: c})
		}
	}
}

// pathOf evaluates a word naming a file: a repository path, or a literal
// relative path (see relative).
func (f *file) pathOf(w ts.Node) (string, bool) {
	v, ok := f.eval(w)
	if !ok || v.s == "" {
		return "", false
	}
	if v.path {
		return v.s, true
	}
	return f.relative(v.s)
}

// relative resolves a literal relative path: from the script's directory
// when that file exists, else from the repository root (scripts usually
// run from one or the other).
func (f *file) relative(p string) (string, bool) {
	if strings.ContainsAny(p, "$*?[") || path.IsAbs(p) {
		return "", false
	}
	if q, ok := clean(path.Join(f.dir, p)); ok && f.exists(q) {
		return q, true
	}
	return clean(p)
}

// signature is a function's header: `name()` or `function name`.
func signature(n ts.Node) string {
	body := n.ChildByField("body")
	s := n.Text()
	if !body.IsNull() && body.StartByte() > n.StartByte() {
		s = s[:body.StartByte()-n.StartByte()]
	}
	return resolve.Flatten(s)
}

// comments is the comment block directly above n, and where it starts.
func comments(n ts.Node) (string, int) {
	var sibs []ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		sibs = append(sibs, c)
	}
	var docs []ts.Node
	expect := n.StartLine() - 1
	for i := len(sibs) - 1; i >= 0; i-- {
		c := sibs[i]
		if c.Kind() == "comment" && c.EndLine() >= expect && !strings.HasPrefix(c.Text(), "#!") {
			docs = append([]ts.Node{c}, docs...)
			expect = c.StartLine() - 1
			continue
		}
		break
	}
	if len(docs) == 0 {
		return "", 0
	}
	var lines []string
	for _, c := range docs {
		lines = append(lines, resolve.CleanComment(c.Text()))
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), docs[0].StartByte()
}

// fileSummary is the comment block after the shebang (or at the top).
func fileSummary(root ts.Node) string {
	var lines []string
	next := 1
	for _, c := range root.Children() {
		if c.Kind() != "comment" || c.StartLine() != next {
			break
		}
		next = c.EndLine() + 1
		if c.StartLine() == 1 && strings.HasPrefix(c.Text(), "#!") {
			continue
		}
		t := resolve.CleanComment(c.Text())
		if strings.HasPrefix(t, "shellcheck ") {
			continue
		}
		lines = append(lines, t)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}
