// Package cmake extracts CMake build files (CMakeLists.txt, *.cmake) into
// the code graph: a `target` node per add_executable, add_library and
// add_custom_target (`src/CMakeLists.txt::cart`), `function` and `macro`
// nodes, and `option` nodes for option() and CACHE variables. Targets
// reference their sources, which links the build to C and C++ files;
// target_link_libraries imports the linked targets, add_subdirectory and
// include import the files they read, and calls, option uses and $ENV{}
// are linked. Files are evaluated in CMake's order, so variables set to
// literal values expand. See docs/decisions/extraction-coverage.md.
package cmake

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the CMake extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "cmake" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// IsCMake reports CMakeLists.txt and *.cmake files.
func IsCMake(name string) bool {
	return name == "CMakeLists.txt" || strings.HasSuffix(name, ".cmake")
}

const (
	maxFile  = 2 << 20
	maxDepth = 32
	unique   = 100
	few      = 25
	maxFew   = 3
)

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths []string
	if err := extract.WalkFiles(fsys, opts, IsCMake, func(rel string) error {
		paths = append(paths, rel)
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	c := &corpus{fsys: fsys, files: map[string]*file{}, done: map[string]bool{}}
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		src, err := fs.ReadFile(fsys, p)
		if err != nil {
			c.warnings = append(c.warnings, p+": "+err.Error())
			continue
		}
		if len(src) > maxFile {
			c.warnings = append(c.warnings, p+": skipped: too large")
			continue
		}
		c.files[p] = newFile(p, string(src))
		c.order = append(c.order, p)
	}
	slices.Sort(c.order)
	// Top-level CMakeLists.txt files first (parents sort before their
	// subdirectories), then any file nothing reached.
	for _, p := range c.order {
		if path.Base(p) == "CMakeLists.txt" && !c.done[p] {
			c.run(p, newScope(path.Dir(p)), 0)
		}
	}
	for _, p := range c.order {
		if !c.done[p] {
			c.run(p, newScope(path.Dir(p)), 0)
		}
	}
	c.link()
	var out []codegraph.File
	var refs []extract.Ref
	for _, p := range c.order {
		f := c.files[p]
		out = append(out, f.finish())
		refs = append(refs, f.refs...)
	}
	return out, refs, c.warnings, nil
}

type corpus struct {
	fsys     fs.FS
	files    map[string]*file
	order    []string
	done     map[string]bool
	warnings []string
	targets  map[string][]string // lower-case name -> node keys
	funcs    map[string][]string
	options  map[string][]string
	aliases  map[string]string // ALIAS target -> real target name
}

// scope is a directory's variables and where its files are.
type scope struct {
	vars       map[string]string
	dir, root  string
	modulePath []string
}

func newScope(dir string) *scope {
	return &scope{vars: map[string]string{}, dir: dir, root: dir}
}

func (s *scope) child(dir string) *scope {
	v := make(map[string]string, len(s.vars))
	for k, x := range s.vars {
		v[k] = x
	}
	return &scope{vars: v, dir: dir, root: s.root, modulePath: slices.Clone(s.modulePath)}
}

// pending are uses resolved once every file is read.
type pending struct {
	src, name string
	line      int
}

type file struct {
	rel   string
	cmds  []command
	nodes []codegraph.Node
	keys  map[string]bool
	edges map[[3]string]codegraph.Edge
	refs  []extract.Ref
	calls []pending // command invocations, resolved against functions
	links []pending // target_link_libraries, against targets
	opts  []pending // option names used, against options
}

func newFile(rel, src string) *file {
	lines := strings.Count(src, "\n")
	if len(src) > 0 && src[len(src)-1] != '\n' {
		lines++
	}
	return &file{rel: rel, cmds: scan(src), keys: map[string]bool{rel: true}, edges: map[[3]string]codegraph.Edge{},
		nodes: []codegraph.Node{{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: max(lines, 1)}}}
}

func (f *file) node(n codegraph.Node) string {
	if !f.keys[n.Key] {
		f.keys[n.Key] = true
		f.nodes = append(f.nodes, n)
		f.edge(f.rel, n.Key, "contains", n.StartLine, codegraph.ProvenanceExtracted, unique)
	}
	return n.Key
}

func (f *file) edge(src, dst, kind string, line int, prov string, conf int) {
	if src == dst {
		return
	}
	id := [3]string{src, dst, kind}
	if prev, ok := f.edges[id]; ok && prev.Confidence >= conf {
		return
	}
	f.edges[id] = codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: prov, Confidence: conf, Line: line}
}

func (f *file) ref(src, kind, p string, line int) {
	f.refs = append(f.refs, extract.Ref{Src: src, Kind: kind, Line: line, Path: p})
}

func (f *file) finish() codegraph.File {
	out := codegraph.File{Path: f.rel, Language: "cmake", Nodes: f.nodes}
	for _, e := range f.edges {
		out.Edges = append(out.Edges, e)
	}
	slices.SortFunc(out.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(out.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		if x := strings.Compare(a.Dst, b.Dst); x != 0 {
			return x
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return out
}

var (
	varRe    = regexp.MustCompile(`\$\{([A-Za-z0-9_.+\-]+)\}`)
	envRe    = regexp.MustCompile(`\$ENV\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	genexRe  = regexp.MustCompile(`\$<`)
	keywords = map[string]bool{}
)

func init() {
	for _, k := range strings.Fields(`PUBLIC PRIVATE INTERFACE STATIC SHARED MODULE OBJECT UNKNOWN IMPORTED GLOBAL
		ALIAS EXCLUDE_FROM_ALL WIN32 MACOSX_BUNDLE FILE_SET TYPE BASE_DIRS FILES HEADERS CXX_MODULES ALL
		COMMAND DEPENDS BYPRODUCTS WORKING_DIRECTORY COMMENT SOURCES VERBATIM USES_TERMINAL JOB_POOL
		COMMAND_EXPAND_LISTS LINK_PUBLIC LINK_PRIVATE LINK_INTERFACE_LIBRARIES debug optimized general BEFORE`) {
		keywords[k] = true
	}
}

// expand substitutes ${VAR} from the scope and the built-in directory
// variables; ok is false if a reference or generator expression remains.
func (s *scope) expand(v string) (string, bool) {
	for range 4 {
		if !strings.Contains(v, "${") {
			break
		}
		v = varRe.ReplaceAllStringFunc(v, func(m string) string {
			name := varRe.FindStringSubmatch(m)[1]
			switch name {
			case "CMAKE_CURRENT_SOURCE_DIR", "CMAKE_CURRENT_LIST_DIR":
				return "@/" + s.dir
			case "CMAKE_SOURCE_DIR", "PROJECT_SOURCE_DIR":
				return "@/" + s.root
			}
			if x, ok := s.vars[name]; ok {
				return x
			}
			if strings.HasSuffix(name, "_SOURCE_DIR") {
				return "@/" + s.root
			}
			return m
		})
	}
	ok := !strings.Contains(v, "${") && !genexRe.MatchString(v) && !strings.Contains(v, "$ENV{")
	return v, ok
}

// values expands arguments into words: unquoted arguments split on ';'.
func (s *scope) values(args []arg) []string {
	var out []string
	for _, a := range args {
		v, ok := s.expand(a.s)
		if !ok {
			out = append(out, "\x00")
			continue
		}
		if a.quoted {
			out = append(out, v)
			continue
		}
		for _, p := range strings.Split(v, ";") {
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// path resolves a file argument: absolute through ${CMAKE_*_DIR} ("@/"),
// else relative to the scope's directory.
func (s *scope) path(w string) (string, bool) {
	if w == "" || w == "\x00" || strings.ContainsAny(w, "*?[") || strings.Contains(w, "://") {
		return "", false
	}
	var p string
	switch {
	case strings.HasPrefix(w, "@/"):
		p = path.Clean(strings.TrimPrefix(w, "@/"))
	case path.IsAbs(w):
		return "", false
	default:
		p = path.Join(s.dir, w)
	}
	if p == ".." || strings.HasPrefix(p, "../") {
		return "", false
	}
	return p, true
}

// run evaluates a file's commands in scope.
func (c *corpus) run(rel string, s *scope, depth int) {
	f := c.files[rel]
	if f == nil || c.done[rel] || depth > maxDepth {
		return
	}
	c.done[rel] = true
	var fn string // the enclosing function or macro
	nested := 0   // function nesting while inside one
	for _, cmd := range f.cmds {
		src := rel
		if fn != "" {
			src = fn
		}
		c.env(f, src, cmd, s)
		switch cmd.name {
		case "function", "macro":
			if fn != "" {
				nested++
				continue
			}
			vals := s.values(cmd.args)
			if len(vals) == 0 || vals[0] == "\x00" {
				continue
			}
			sig := cmd.name + "(" + strings.Join(rawArgs(cmd.args), " ") + ")"
			fn = f.node(codegraph.Node{Key: rel + "::" + vals[0], Kind: cmd.name, Name: vals[0],
				StartLine: cmd.line, EndLine: cmd.end, Signature: sig, Summary: cmd.above})
			continue
		case "endfunction", "endmacro":
			if nested > 0 {
				nested--
				continue
			}
			if fn != "" {
				for i := range f.nodes {
					if f.nodes[i].Key == fn {
						f.nodes[i].EndLine = cmd.end
					}
				}
			}
			fn = ""
			continue
		}
		if fn != "" {
			// Inside a function: only what it calls, its sources'
			// references and its environment are known; its arguments are not.
			f.calls = append(f.calls, pending{src: fn, name: cmd.name, line: cmd.line})
			continue
		}
		c.command(f, s, cmd, depth)
	}
}

func rawArgs(args []arg) []string {
	var out []string
	for _, a := range args {
		out = append(out, a.s)
	}
	return out
}

// env links $ENV{NAME} reads and set(ENV{NAME} ...) writes.
func (c *corpus) env(f *file, src string, cmd command, s *scope) {
	for _, a := range cmd.args {
		for _, m := range envRe.FindAllStringSubmatch(a.s, -1) {
			if extract.EnvName(m[1]) {
				f.edge(src, extract.EnvKey(m[1]), "references", cmd.line, codegraph.ProvenanceExtracted, unique)
			}
		}
	}
	if cmd.name == "set" && len(cmd.args) > 0 && strings.HasPrefix(cmd.args[0].s, "ENV{") {
		name := strings.TrimSuffix(strings.TrimPrefix(cmd.args[0].s, "ENV{"), "}")
		if extract.EnvName(name) {
			f.edge(src, extract.EnvKey(name), "configures", cmd.line, codegraph.ProvenanceExtracted, unique)
		}
	}
}

// command evaluates one top-level command.
func (c *corpus) command(f *file, s *scope, cmd command, depth int) {
	rel := f.rel
	vals := s.values(cmd.args)
	first := func() string {
		if len(vals) == 0 || vals[0] == "\x00" {
			return ""
		}
		return vals[0]
	}
	switch cmd.name {
	case "set":
		name := first()
		if name == "" || strings.HasPrefix(name, "ENV{") {
			return
		}
		rest := vals[1:]
		cache := slices.Index(rest, "CACHE")
		if cache >= 0 {
			help := ""
			if cache+2 < len(rest) {
				help = rest[cache+2]
				if cache+3 < len(rest) {
					help = rest[len(rest)-1]
				}
			}
			f.node(codegraph.Node{Key: rel + "::" + name, Kind: "option", Name: name, StartLine: cmd.line,
				EndLine: cmd.end, Signature: "set(" + strings.Join(rawArgs(cmd.args), " ") + ")", Summary: help})
			rest = rest[:cache]
		}
		if i := slices.Index(rest, "PARENT_SCOPE"); i >= 0 {
			rest = rest[:i]
		}
		if slices.Contains(rest, "\x00") {
			delete(s.vars, name)
			return
		}
		if _, set := s.vars[name]; cache < 0 || !set {
			s.vars[name] = strings.Join(rest, ";")
		}
		if name == "CMAKE_MODULE_PATH" {
			s.modulePath = nil
			for _, p := range rest {
				if d, ok := s.path(p); ok {
					s.modulePath = append(s.modulePath, d)
				}
			}
		}
	case "list":
		if len(vals) >= 3 && vals[0] == "APPEND" && vals[1] != "\x00" {
			if slices.Contains(vals[2:], "\x00") {
				delete(s.vars, vals[1])
				return
			}
			cur := s.vars[vals[1]]
			if cur != "" {
				cur += ";"
			}
			s.vars[vals[1]] = cur + strings.Join(vals[2:], ";")
			if vals[1] == "CMAKE_MODULE_PATH" {
				for _, p := range vals[2:] {
					if d, ok := s.path(p); ok {
						s.modulePath = append(s.modulePath, d)
					}
				}
			}
		}
	case "project":
		if name := first(); name != "" {
			s.vars["PROJECT_NAME"] = name
			s.vars["CMAKE_PROJECT_NAME"] = name
			s.root = s.dir
		}
	case "option":
		if name := first(); name != "" {
			help := ""
			if len(vals) > 1 {
				help = vals[1]
			}
			f.node(codegraph.Node{Key: rel + "::" + name, Kind: "option", Name: name, StartLine: cmd.line,
				EndLine: cmd.end, Signature: "option(" + strings.Join(rawArgs(cmd.args), " ") + ")", Summary: help})
		}
	case "add_subdirectory":
		if d, ok := s.path(first()); ok {
			child := path.Join(d, "CMakeLists.txt")
			f.ref(rel, "imports", child, cmd.line)
			c.run(child, s.child(d), depth+1)
		}
	case "include":
		name := first()
		if name == "" {
			return
		}
		var target string
		if strings.HasSuffix(name, ".cmake") || strings.Contains(name, "/") {
			if p, ok := s.path(name); ok {
				target = p
			}
		} else {
			for _, d := range s.modulePath {
				if p := path.Join(d, name+".cmake"); c.files[p] != nil {
					target = p
					break
				}
			}
		}
		if target != "" {
			f.ref(rel, "imports", target, cmd.line)
			c.run(target, s, depth+1) // include() runs in the includer's scope
		}
	case "add_executable", "add_library", "add_custom_target":
		c.target(f, s, cmd, vals)
	case "target_sources":
		if len(vals) > 1 && vals[0] != "\x00" {
			src := c.targetKey(f, vals[0])
			c.sources(f, s, src, vals[1:], cmd.line)
		}
	case "target_link_libraries":
		if len(vals) > 1 && vals[0] != "\x00" {
			src := c.targetKey(f, vals[0])
			for _, v := range vals[1:] {
				if v != "\x00" && !keywords[v] && !strings.HasPrefix(v, "-") && !strings.Contains(v, "/") {
					f.links = append(f.links, pending{src: src, name: v, line: cmd.line})
				}
			}
		}
	case "target_compile_definitions", "target_compile_options":
		if len(vals) > 1 && vals[0] != "\x00" {
			src := c.targetKey(f, vals[0])
			c.optionUses(f, src, cmd)
		}
	case "if", "elseif", "while":
		c.optionUses(f, rel, cmd)
	case "configure_file":
		if p, ok := s.path(first()); ok {
			f.ref(rel, "references", p, cmd.line)
		}
	default:
		f.calls = append(f.calls, pending{src: rel, name: cmd.name, line: cmd.line})
	}
}

// targetKey is the key a target has in this file (or would): uses of a
// target defined elsewhere attach to the file.
func (c *corpus) targetKey(f *file, name string) string {
	if k := f.rel + "::" + name; f.keys[k] {
		return k
	}
	return f.rel
}

// target records add_executable, add_library or add_custom_target and the
// sources listed with it.
func (c *corpus) target(f *file, s *scope, cmd command, vals []string) {
	if len(vals) == 0 || vals[0] == "\x00" {
		return
	}
	name := vals[0]
	rest := vals[1:]
	if slices.Contains(rest, "IMPORTED") {
		return
	}
	if i := slices.Index(rest, "ALIAS"); i >= 0 {
		if i+1 < len(rest) && rest[i+1] != "\x00" {
			if c.aliases == nil {
				c.aliases = map[string]string{}
			}
			c.aliases[name] = rest[i+1]
		}
		return
	}
	typ := ""
	if len(rest) > 0 && keywords[rest[0]] && rest[0] != "EXCLUDE_FROM_ALL" {
		typ = " " + rest[0]
	}
	key := f.node(codegraph.Node{Key: f.rel + "::" + name, Kind: "target", Name: name, StartLine: cmd.line,
		EndLine: cmd.end, Signature: cmd.name + "(" + name + typ + ")", Summary: cmd.above})
	if cmd.name == "add_custom_target" {
		// Its COMMAND lines run scripts.
		line := strings.Join(rest, " ")
		for _, t := range extract.CommandTargets(strings.ReplaceAll(line, "COMMAND", ";")) {
			if p, ok := s.path(t.Path); ok {
				f.ref(key, "references", p, cmd.line)
			}
		}
		return
	}
	c.sources(f, s, key, rest, cmd.line)
}

// sources references a target's source files.
func (c *corpus) sources(f *file, s *scope, src string, vals []string, line int) {
	for _, v := range vals {
		if keywords[v] || v == "\x00" || strings.HasPrefix(v, "$<") {
			continue
		}
		if p, ok := s.path(v); ok {
			f.ref(src, "references", p, line)
		}
	}
}

// optionUses records words that may name options: in if() conditions and
// compile definitions.
func (c *corpus) optionUses(f *file, src string, cmd command) {
	seen := map[string]bool{}
	for _, a := range cmd.args {
		for _, w := range strings.FieldsFunc(a.s, func(r rune) bool { return r > 0x7f || !isIdent(byte(r)) }) { // #nosec G115 -- only an ASCII rune reaches byte(r)
			if !seen[w] && len(w) > 1 {
				seen[w] = true
				f.opts = append(f.opts, pending{src: src, name: w, line: cmd.line})
			}
		}
	}
}

// link resolves target links, calls and option uses against every file's
// declarations: exact when one declaration has the name, ambiguous for
// two or three.
func (c *corpus) link() {
	c.targets, c.funcs, c.options = map[string][]string{}, map[string][]string{}, map[string][]string{}
	for _, p := range c.order {
		for _, n := range c.files[p].nodes {
			switch n.Kind {
			case "target":
				c.targets[n.Name] = append(c.targets[n.Name], n.Key)
			case "function", "macro":
				c.funcs[strings.ToLower(n.Name)] = append(c.funcs[strings.ToLower(n.Name)], n.Key)
			case "option":
				if !slices.Contains(c.options[n.Name], n.Key) {
					c.options[n.Name] = append(c.options[n.Name], n.Key)
				}
			}
		}
	}
	add := func(f *file, u pending, kind string, keys []string) {
		switch {
		case len(keys) == 1:
			f.edge(u.src, keys[0], kind, u.line, codegraph.ProvenanceExtracted, unique)
		case len(keys) > 1 && len(keys) <= maxFew:
			for _, k := range keys {
				f.edge(u.src, k, kind, u.line, codegraph.ProvenanceAmbiguous, few)
			}
		}
	}
	for _, p := range c.order {
		f := c.files[p]
		for _, u := range f.links {
			name := u.name
			if real, ok := c.aliases[name]; ok {
				name = real
			}
			add(f, u, "imports", c.targets[name])
		}
		for _, u := range f.calls {
			add(f, u, "calls", c.funcs[u.name])
		}
		for _, u := range f.opts {
			add(f, u, "references", c.options[u.name])
		}
	}
}
