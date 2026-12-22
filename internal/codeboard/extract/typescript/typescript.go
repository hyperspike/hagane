// Package typescript extracts TypeScript and JavaScript code graphs with
// tree-sitter: .ts, .mts and .cts with the TypeScript grammar; .tsx, .js,
// .jsx, .mjs and .cjs with the TSX grammar, which also parses JavaScript.
// Vue single-file components (.vue) are parsed through their script blocks
// (vue.go).
//
// Modules are files. Keys are file-based: `src/cart.ts::Cart.add`. Imports
// resolve relative specifiers (with TypeScript's extension and index
// rules), tsconfig/jsconfig `paths` and `baseUrl`, and packages of the same
// workspace (by package.json name); other packages are outside the corpus.
// Imports of corpus files that are not scripts (stylesheets, images) are
// refs that extract.Link resolves to those files.
package typescript

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/complexity"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
	"github.com/hyperspike/hagane/internal/codeboard/extract/vite"
)

// Extractor is the TypeScript and JavaScript extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "typescript" }

var sourceExts = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

func isSource(name string) bool {
	if strings.HasSuffix(name, ".min.js") {
		return false
	}
	return slices.Contains(sourceExts, path.Ext(name))
}

func grammar(rel string) *ts.Language {
	switch path.Ext(rel) {
	case ".ts", ".mts", ".cts":
		return ts.TypeScript
	}
	return ts.TSX
}

func language(rel string) string {
	switch path.Ext(rel) {
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".vue":
		return "vue"
	case ".svelte":
		return "svelte"
	case ".astro":
		return "astro"
	}
	return "javascript"
}

// Extract implements extract.Extractor. It drops the refs to files that
// are not scripts; extract.Extract calls ExtractRefs instead.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, warnings, err := x.ExtractRefs(ctx, opts)
	return files, warnings, err
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	var paths, configs []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		return isSource(name) || isComponent(name) || name == "tsconfig.json" || name == "jsconfig.json" || name == "package.json"
	}, func(rel string) error {
		if isSource(rel) || isComponent(rel) {
			paths = append(paths, rel)
		} else {
			configs = append(configs, rel)
		}
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, nil, nil
	}
	// Components are read once up front, to pick each one's grammar
	// before it is parsed and to scan its template afterwards.
	comps := map[string]*component{}
	for _, rel := range paths {
		if !isComponent(rel) {
			continue
		}
		if src, err := fs.ReadFile(fsys, rel); err == nil && len(src) <= ts.MaxSource {
			if isVue(rel) {
				comps[rel] = &component{src: src, sfc: parseSFC(src)}
			} else {
				comps[rel] = &component{src: src, sfc: parseMarkup(rel, src)}
			}
		}
	}
	lang := func(rel string) *ts.Language {
		if c := comps[rel]; c != nil {
			return c.sfc.grammar()
		}
		return grammar(rel)
	}
	prep := func(rel string, src []byte) []byte {
		if c := comps[rel]; c != nil && bytes.Equal(src, c.src) {
			return c.sfc.scriptOnly(src)
		}
		return src
	}
	r := newResolver(fsys, paths, configs)
	r.vite = vite.Projects(fsys, opts)
	var (
		mu       sync.Mutex
		refs     []extract.Ref
		pending  []rpcUse
		services = map[string]map[string]*genService{}
		declared []routeInfo
		navs     []nav
		cands    []helperCand
		reqCalls []reqCall
		models   = map[string]map[string]any{}
		reexp    = map[string][][2]string{}
		eps      []*fileEntries
	)
	mods, ok, warnings, err := ts.ParseFilesPrep(ctx, fsys, paths, lang, prep,
		func(rel string, tree *ts.Tree) *resolve.Module {
			f := &file{r: r, rel: rel, tree: tree, comp: comps[rel]}
			m := f.module()
			complexity.Measure(tree, complexity.TypeScript, m.Defs)
			mu.Lock()
			refs = append(refs, f.refs...)
			pending = append(pending, f.pending...)
			declared = append(declared, f.declared...)
			navs = append(navs, f.navs...)
			cands = append(cands, f.helperCands...)
			reqCalls = append(reqCalls, f.reqCalls...)
			for k, a := range f.models {
				models[k] = a
			}
			if f.entries != nil {
				eps = append(eps, f.entries)
			}
			if len(f.reexports) > 0 {
				reexp[rel] = f.reexports
			}
			if f.services != nil {
				services[rel] = f.services
			}
			mu.Unlock()
			return m
		})
	if err != nil {
		return nil, nil, nil, err
	}
	var parsed []*resolve.Module
	for i, m := range mods {
		if ok[i] {
			parsed = append(parsed, m)
		}
	}
	entryNms, renamed, cmdEdges := linkEntries(eps)
	refs = renameRefs(refs, renamed)
	files, w := resolve.Resolve(parsed)
	extract.MarkModels(files, models)
	nameEntries(files, entryNms)
	files = commandEdges(files, cmdEdges)
	markReexports(files, reexp)
	refs = append(refs, resolveRPCs(pending, services)...)
	sortRoutes(declared)
	refs = append(refs, resolveNavs(navs, declared)...)
	slices.SortFunc(cands, func(a, b helperCand) int { return strings.Compare(a.fn[0]+"\x00"+a.fn[1], b.fn[0]+"\x00"+b.fn[1]) })
	refs = append(refs, resolveHelpers(cands, reqCalls)...)
	// Parsing is concurrent; the refs' order must not be.
	slices.SortFunc(refs, func(a, b extract.Ref) int {
		return strings.Compare(refOrder(a), refOrder(b))
	})
	return files, refs, append(append(warnings, r.warnings...), w...), nil
}

func refOrder(r extract.Ref) string {
	return strings.Join([]string{r.Src, r.Kind, r.Path, r.Fragment, r.Qualified, r.NodeKind, r.Name, r.Route, strconv.Itoa(r.Line),
		r.Dependency, r.Symbol}, "\x00")
}

// component is a .vue file as read before parsing.
type component struct {
	src []byte
	sfc sfcFile
}

// resolver maps import specifiers to corpus files.
type resolver struct {
	// plusFiles are the base names of SvelteKit route files (+page.svelte,
	// +server.ts) by directory.
	plusFiles map[string][]string
	projects  sync.Map // directory -> *vite.Project (fileroutes.go)
	fsys      fs.FS
	vite      []vite.Project // deepest first
	files     map[string]bool
	configs   []tsconfig         // by directory, deepest first
	packages  map[string]pkgInfo // package name -> info
	warnings  []string
}

type tsconfig struct {
	dir     string
	baseURL string // corpus-relative, "" if unset
	paths   []pathRule
}

type pathRule struct {
	prefix, suffix string // around the single '*', or the whole pattern
	wildcard       bool
	targets        []string // corpus-relative, with '*' kept
}

type pkgInfo struct {
	dir, entry string
}

func newResolver(fsys fs.FS, paths, configs []string) *resolver {
	r := &resolver{fsys: fsys, files: map[string]bool{}, packages: map[string]pkgInfo{}, plusFiles: map[string][]string{}}
	for _, p := range paths {
		r.files[p] = true
		if b := path.Base(p); strings.HasPrefix(b, "+") {
			r.plusFiles[path.Dir(p)] = append(r.plusFiles[path.Dir(p)], b)
		}
	}
	for _, c := range configs {
		b, err := fs.ReadFile(fsys, c)
		if err != nil {
			continue
		}
		dir := path.Dir(c)
		if path.Base(c) == "package.json" {
			var pj struct {
				Name   string `json:"name"`
				Main   string `json:"main"`
				Module string `json:"module"`
				Types  string `json:"types"`
				Source string `json:"source"`
			}
			if json.Unmarshal(b, &pj) != nil || pj.Name == "" {
				continue
			}
			entry := ""
			for _, e := range []string{pj.Source, pj.Types, pj.Module, pj.Main} {
				if e != "" {
					if f := r.file(path.Join(dir, e)); f != "" {
						entry = f
						break
					}
				}
			}
			if _, dup := r.packages[pj.Name]; !dup {
				r.packages[pj.Name] = pkgInfo{dir: dir, entry: entry}
			}
			continue
		}
		var tc struct {
			CompilerOptions struct {
				BaseURL string              `json:"baseUrl"`
				Paths   map[string][]string `json:"paths"`
			} `json:"compilerOptions"`
		}
		if err := json.Unmarshal(jsonc(b), &tc); err != nil {
			r.warnings = append(r.warnings, c+": "+err.Error())
			continue
		}
		cfg := tsconfig{dir: dir}
		base := dir
		if tc.CompilerOptions.BaseURL != "" {
			base = path.Join(dir, tc.CompilerOptions.BaseURL)
			cfg.baseURL = base
		}
		pats := make([]string, 0, len(tc.CompilerOptions.Paths))
		for p := range tc.CompilerOptions.Paths {
			pats = append(pats, p)
		}
		slices.Sort(pats)
		for _, p := range pats {
			rule := pathRule{prefix: p}
			if pre, suf, ok := strings.Cut(p, "*"); ok {
				rule = pathRule{prefix: pre, suffix: suf, wildcard: true}
			}
			for _, t := range tc.CompilerOptions.Paths[p] {
				rule.targets = append(rule.targets, path.Join(base, t))
			}
			cfg.paths = append(cfg.paths, rule)
		}
		// Longest prefix first, as TypeScript matches.
		slices.SortStableFunc(cfg.paths, func(a, b pathRule) int { return len(b.prefix) - len(a.prefix) })
		r.configs = append(r.configs, cfg)
	}
	slices.SortFunc(r.configs, func(a, b tsconfig) int {
		if d := strings.Count(b.dir, "/") - strings.Count(a.dir, "/"); d != 0 {
			return d
		}
		return strings.Compare(a.dir, b.dir)
	})
	return r
}

var jsoncComment = regexp.MustCompile(`(?s)"(?:[^"\\]|\\.)*"|//[^\n]*|/\*.*?\*/`)
var trailingComma = regexp.MustCompile(`,(\s*[}\]])`)

// jsonc strips the comments and trailing commas tsconfig files allow.
func jsonc(b []byte) []byte {
	b = jsoncComment.ReplaceAllFunc(b, func(m []byte) []byte {
		if m[0] == '"' {
			return m
		}
		return nil
	})
	return trailingComma.ReplaceAll(b, []byte("$1"))
}

// resolve maps a specifier imported from file `from` to a corpus file, or
// "" for a module outside the corpus.
func (r *resolver) resolve(from, spec string) string {
	spec = stripQuery(spec)
	if spec == "" {
		return ""
	}
	if strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") || spec == "." || spec == ".." {
		return r.file(path.Join(path.Dir(from), spec))
	}
	// Vite's aliases and root-absolute paths come before tsconfig, as in
	// Vite itself.
	if p := r.project(from); p != nil {
		if t := p.Resolve(spec); t != "" {
			if f := r.file(t); f != "" {
				return f
			}
		}
	}
	if strings.HasPrefix(spec, "/") {
		return ""
	}
	for _, c := range r.configs {
		if c.dir != "." && !strings.HasPrefix(from, c.dir+"/") {
			continue
		}
		for _, rule := range c.paths {
			var star string
			switch {
			case rule.wildcard && strings.HasPrefix(spec, rule.prefix) && strings.HasSuffix(spec, rule.suffix) &&
				len(spec) >= len(rule.prefix)+len(rule.suffix):
				star = spec[len(rule.prefix) : len(spec)-len(rule.suffix)]
			case !rule.wildcard && spec == rule.prefix:
			default:
				continue
			}
			for _, t := range rule.targets {
				if f := r.file(strings.Replace(t, "*", star, 1)); f != "" {
					return f
				}
			}
		}
		if c.baseURL != "" {
			if f := r.file(path.Join(c.baseURL, spec)); f != "" {
				return f
			}
		}
		break // the nearest config applies
	}
	// A package of the same workspace: "name" or "name/sub/path".
	name, sub := spec, ""
	parts := strings.SplitN(spec, "/", 3)
	if strings.HasPrefix(spec, "@") && len(parts) >= 2 {
		name = parts[0] + "/" + parts[1]
		if len(parts) == 3 {
			sub = parts[2]
		}
	} else if len(parts) >= 2 {
		name, sub = parts[0], strings.Join(parts[1:], "/")
	}
	pkg, ok := r.packages[name]
	if !ok {
		return ""
	}
	if sub != "" {
		if f := r.file(path.Join(pkg.dir, sub)); f != "" {
			return f
		}
		return r.file(path.Join(pkg.dir, "src", sub))
	}
	if pkg.entry != "" {
		return pkg.entry
	}
	if f := r.file(path.Join(pkg.dir, "src/index")); f != "" {
		return f
	}
	return r.file(pkg.dir)
}

// stripQuery drops a bundler query (Vite's ?url, ?raw, ?inline, ?worker)
// from a specifier.
func stripQuery(spec string) string {
	if i := strings.IndexByte(spec, '?'); i >= 0 {
		return spec[:i]
	}
	return spec
}

// asset maps a specifier that names a corpus file other than a script (a
// stylesheet, an image, a JSON file) to that file, through the same
// relative and tsconfig rules as scripts, or "" when it names none.
func (r *resolver) asset(from, spec string) string {
	spec = stripQuery(spec)
	if spec == "" {
		return ""
	}
	if strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") {
		return r.exists(path.Join(path.Dir(from), spec))
	}
	if p := r.project(from); p != nil {
		if t := p.Resolve(spec); t != "" {
			if f := r.exists(t); f != "" {
				return f
			}
			// A root-absolute path may name a file in the public
			// directory, which Vite serves at the root.
			if strings.HasPrefix(spec, "/") && p.Public != "" {
				return r.exists(path.Join(p.Public, spec))
			}
		}
	}
	if strings.HasPrefix(spec, "/") {
		return ""
	}
	for _, c := range r.configs {
		if c.dir != "." && !strings.HasPrefix(from, c.dir+"/") {
			continue
		}
		for _, rule := range c.paths {
			var star string
			switch {
			case rule.wildcard && strings.HasPrefix(spec, rule.prefix) && strings.HasSuffix(spec, rule.suffix) &&
				len(spec) >= len(rule.prefix)+len(rule.suffix):
				star = spec[len(rule.prefix) : len(spec)-len(rule.suffix)]
			case !rule.wildcard && spec == rule.prefix:
			default:
				continue
			}
			for _, t := range rule.targets {
				if f := r.exists(strings.Replace(t, "*", star, 1)); f != "" {
					return f
				}
			}
		}
		if c.baseURL != "" {
			return r.exists(path.Join(c.baseURL, spec))
		}
		break
	}
	return ""
}

// exists returns p when it is a regular corpus-relative file that this
// extractor does not parse, else "".
func (r *resolver) exists(p string) string {
	p = path.Clean(p)
	if p == "." || strings.HasPrefix(p, "../") || r.files[p] {
		return ""
	}
	st, err := fs.Stat(r.fsys, p)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	return p
}

// styleExts are stylesheets: importing one applies it, so the edge is
// imports; other files (images, fonts, data) are references.
var styleExts = []string{".css", ".scss", ".sass", ".less", ".styl", ".stylus", ".pcss", ".postcss"}

// assetRef records an import of a corpus file that is not a script.
func (f *file) assetRef(line int, spec string) {
	p := f.r.asset(f.rel, spec)
	if p == "" {
		return
	}
	kind := "references"
	if slices.Contains(styleExts, path.Ext(p)) {
		kind = "imports"
	}
	f.refs = append(f.refs, extract.Ref{Src: f.rel, Kind: kind, Line: line, Path: p})
}

// isCSSModule reports whether a path is a CSS module (x.module.css),
// whose import is an object of its class names.
func isCSSModule(p string) bool {
	return slices.Contains(styleExts, path.Ext(p)) && strings.HasSuffix(strings.TrimSuffix(p, path.Ext(p)), ".module")
}

// cssModuleImport records what an import of a CSS module binds: the
// default or namespace import is the module (styles.btn), and a named
// import is one class.
func (f *file) cssModuleImport(clause ts.Node, p string, line int) {
	if clause.IsNull() || !isCSSModule(p) {
		return
	}
	for _, c := range clause.NamedChildren() {
		switch c.Kind() {
		case "identifier":
			f.bindCSS(c.Text(), p)
		case "namespace_import":
			f.bindCSS(c.ChildOfKind("identifier").Text(), p)
		case "named_imports":
			for _, s := range c.NamedChildren() {
				if s.Kind() == "import_specifier" {
					if name := unquoteName(s.ChildByField("name").Text()); name != "default" {
						f.refs = append(f.refs, extract.Ref{Src: f.rel, Kind: "references", Line: line, Path: p, Fragment: "." + name})
					}
				}
			}
		}
	}
}

func (f *file) bindCSS(local, p string) {
	if local == "" {
		return
	}
	if f.cssMods == nil {
		f.cssMods = map[string]string{}
	}
	f.cssMods[local] = p
}

// cssModuleUses records class names read from CSS modules: styles.btn and
// styles["btn"] on an imported module, and in a Vue component, the
// $style of its <style module> blocks (this.$style.btn in the options
// API) and what useCssModule() returns. Each is a ref to the selector,
// from the innermost declaration around it.
func (f *file) cssModuleUses(root ts.Node) {
	if f.comp != nil {
		f.bindCSS("$style", f.rel)
	}
	if len(f.cssMods) == 0 {
		return
	}
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "variable_declarator":
			// const s = useCssModule() or useCssModule('name')
			if v := n.ChildByField("value"); f.comp != nil && v.Kind() == "call_expression" &&
				v.ChildByField("function").Text() == "useCssModule" && n.ChildByField("name").Kind() == "identifier" {
				f.bindCSS(n.ChildByField("name").Text(), f.rel)
			}
		case "member_expression", "subscript_expression":
			obj := n.ChildByField("object")
			if obj.Kind() == "member_expression" && obj.ChildByField("object").Kind() == "this" {
				obj = obj.ChildByField("property") // this.$style.btn
			}
			p, ok := f.cssMods[obj.Text()]
			if !ok || obj.Kind() != "identifier" && obj.Kind() != "property_identifier" {
				return true
			}
			var class string
			if n.Kind() == "member_expression" {
				class = n.ChildByField("property").Text()
			} else {
				class = unquote(n.ChildByField("index"))
			}
			if class != "" {
				line := n.StartLine()
				f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "references", Line: line, Path: p, Fragment: "." + class})
			}
		}
		return true
	})
}

// innermost is the key of the narrowest declaration spanning line, or the
// file's.
func (f *file) innermost(line int) string {
	key, span := f.rel, -1
	for _, d := range f.mod.Defs {
		if d.StartLine <= line && line <= d.EndLine && (span < 0 || d.EndLine-d.StartLine < span) {
			key, span = d.Key, d.EndLine-d.StartLine
		}
	}
	return key
}

// file applies TypeScript's lookup to a corpus-relative path: the file
// itself, a TypeScript source for a .js specifier, added extensions, then
// an index file.
func (r *resolver) file(p string) string {
	p = path.Clean(p)
	if r.files[p] {
		return p
	}
	ext := path.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	switch ext {
	case ".js", ".jsx":
		for _, e := range []string{".ts", ".tsx", ".d.ts"} {
			if r.files[stem+e] {
				return stem + e
			}
		}
	case ".mjs":
		if r.files[stem+".mts"] {
			return stem + ".mts"
		}
	case ".cjs":
		if r.files[stem+".cts"] {
			return stem + ".cts"
		}
	}
	for _, e := range []string{".ts", ".tsx", ".d.ts", ".js", ".jsx", ".mts", ".mjs", ".cts", ".cjs"} {
		if r.files[p+e] {
			return p + e
		}
	}
	for _, e := range []string{".ts", ".tsx", ".d.ts", ".js", ".jsx"} {
		if r.files[p+"/index"+e] {
			return p + "/index" + e
		}
	}
	return ""
}

type file struct {
	// framework caches testFramework (tests.go).
	framework *string
	r         *resolver
	rel       string
	tree      *ts.Tree
	mod       *resolve.Module
	comp      *component // for a .vue file
	// models are the ORM models the file declares, as node attributes by
	// key (orm.go).
	models map[string]map[string]any
	// compDef is a .vue file's component node; optionMembers are the
	// names its options object declares (options.go).
	compDef       *resolve.Def
	optionMembers map[string]bool
	refs          []extract.Ref // imports of files that are not scripts
	// cssMods maps a local name to the CSS module it holds: an import of
	// x.module.css, or a Vue component's own $style.
	cssMods map[string]string
	// services are the file's generated protobuf services by declaration
	// name, and pending its client calls to them (rpc.go).
	services map[string]*genService
	pending  []rpcUse
	// declared are the file's vue-router routes and navs its navigations
	// to them (routes.go).
	declared []routeInfo
	navs     []nav
	// helperCands and reqCalls are possible request helpers and calls of
	// them (routes.go).
	helperCands []helperCand
	reqCalls    []reqCall
	// ext binds local names to packages outside the corpus, localImports
	// to corpus files, and reexports are the file's export ... from
	// aliases (external.go).
	ext          map[string]extBinding
	localImports map[string]localImport
	reexports    [][2]string
	// entries are the file's schedule, consumer and command nodes and
	// what linking them across files needs (entrylink.go).
	entries *fileEntries
}

func (f *file) module() *resolve.Module {
	src := f.tree.Source()
	f.mod = &resolve.Module{Path: f.rel, Language: language(f.rel), Lines: lineCount(src), Test: isTest(f.rel), Generated: extract.IsGenerated(src)}
	root := f.tree.Root()
	var comp *resolve.Def
	if f.comp != nil {
		// The component itself: the file's default export, which
		// <script setup> code and the template belong to.
		name := componentName(f.rel)
		comp = &resolve.Def{Key: f.rel + "::" + name, Kind: "component", Name: name, Qualified: name,
			StartLine: 1, EndLine: max(f.mod.Lines, 1), SpanStart: 0, SpanEnd: len(src)}
		f.mod.Defs = append(f.mod.Defs, comp)
		f.bind(1, "default", f.rel, name)
		f.compDef, f.optionMembers = comp, map[string]bool{}
	}
	f.statements(root, nil)
	if comp != nil {
		// Template expressions name only script bindings or template
		// locals (v-for aliases, slot props, $event): a name the script
		// does not bind is never matched elsewhere by name.
		inTemplate := f.comp.sfc.templateLines(f.comp.src)
		// An options-API template sees the component instance, not the
		// script's module scope: its names are the component's members.
		options := len(f.optionMembers) > 0 && !f.comp.sfc.setup()
		for _, u := range f.mod.Uses {
			if inTemplate(u.Line) {
				u.Strict = true
				if options && len(u.Path) > 0 && f.optionMembers[u.Path[0]] {
					u.Path = append([]string{comp.Name}, u.Path...)
				}
			}
			comp.AddUse(u)
		}
		f.mod.Uses = nil
		f.comp.sfc.templateUses(f.comp.src, comp)
	}
	f.cssModuleUses(root)
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "comment":
			f.mod.Comments = append(f.mod.Comments, resolve.Comment{Line: n.StartLine(), Pos: n.StartByte(), Text: n.Text()})
		case "member_expression", "subscript_expression", "call_expression", "variable_declarator":
			envAccess(f.mod, n)
		}
		return true
	})
	f.generated()
	f.rpcUses(root)
	f.routes(root)
	f.requests(root)
	f.helpers(root)
	f.schemas()
	f.grpc(root)
	f.testConfig(root)
	f.sqlRefs(root)
	f.ormModels(root)
	f.routerNavs(root)
	f.fileRoutes()
	if f.comp != nil {
		f.formRequests()
		f.navs = append(f.navs, f.comp.sfc.templateNavs(f.comp.src, f.compDef.Key)...)
	}
	f.entryPoints(root)
	f.externalUses()
	f.mod.Compact()
	return f.mod
}

// statements handles a program, namespace body or ambient block. scope is
// the enclosing namespace, if any.
func (f *file) statements(n ts.Node, scope *resolve.Def) {
	for _, st := range n.NamedChildren() {
		f.statement(st, st, scope)
	}
}

// statement handles one top-level or namespace-level statement; outer is
// the node documentation and rationale attach to (the export statement
// around a declaration).
func (f *file) statement(st, outer ts.Node, scope *resolve.Def) {
	switch st.Kind() {
	case "import_statement":
		f.importStatement(st)
	case "export_statement":
		f.exportStatement(st, scope)
	case "ambient_declaration":
		for _, c := range st.NamedChildren() {
			if c.Kind() == "statement_block" {
				f.statements(c, scope)
			} else {
				f.statement(c, outer, scope)
			}
		}
	case "function_declaration", "generator_function_declaration", "function_signature":
		f.function(st, outer, scope)
	case "class_declaration", "abstract_class_declaration", "class":
		f.class(st, outer, scope, "")
	case "interface_declaration":
		f.iface(st, outer, scope)
	case "type_alias_declaration":
		if d := f.def(st, outer, scope, "type_alias", st.ChildByField("name").Text()); d != nil {
			d.Signature = resolve.Flatten(clipLine(st.Text()))
			f.uses(st.ChildByField("value"), d)
			f.uses(st.ChildByField("type_parameters"), d)
		}
	case "enum_declaration":
		if d := f.def(st, outer, scope, "enum", st.ChildByField("name").Text()); d != nil {
			d.Signature = "enum " + d.Name
			f.uses(st.ChildByField("body"), d)
			for _, m := range st.ChildByField("body").NamedChildren() {
				name := m
				if m.Kind() == "enum_assignment" {
					name = m.ChildByField("name")
				} else if m.Kind() != "property_identifier" && m.Kind() != "string" {
					continue
				}
				if md := f.def(m, m, d, resolve.EnumMemberKind, memberName(name)); md != nil {
					md.Signature = resolve.Flatten(strings.TrimRight(m.Text(), ","))
					f.uses(m.ChildByField("value"), md)
				}
			}
		}
	case "internal_module", "module":
		name := st.ChildByField("name")
		if name.Kind() == "string" {
			// declare module "pkg": declarations about another module.
			f.uses(st.ChildByField("body"), scope)
			return
		}
		d := f.def(st, outer, scope, "namespace", name.Text())
		if d == nil {
			return
		}
		d.Scope = true
		d.Signature = "namespace " + d.Name
		f.statements(st.ChildByField("body"), d)
	case "lexical_declaration", "variable_declaration":
		f.variables(st, outer, scope)
	case "expression_statement":
		if f.testStatement(st, scope) {
			return
		}
		f.requireOrUses(st, scope)
	case "comment":
	default:
		f.uses(st, scope)
	}
}

func (f *file) importStatement(st ts.Node) {
	line := st.StartLine()
	target := f.r.resolve(f.rel, unquote(st.ChildByField("source")))
	clause := st.ChildOfKind("import_clause")
	if req := st.ChildOfKind("import_require_clause"); !req.IsNull() {
		// import x = require("y")
		target = f.r.resolve(f.rel, unquote(req.ChildByField("source")))
		f.missing(line, unquote(req.ChildByField("source")), target)
		f.bind(line, req.ChildOfKind("identifier").Text(), target)
		if target == "" {
			f.extern(line, req.ChildOfKind("identifier").Text(), unquote(req.ChildByField("source")))
		}
		return
	}
	spec := unquote(st.ChildByField("source"))
	f.missing(line, spec, target)
	if target == "" {
		f.assetRef(line, unquote(st.ChildByField("source")))
		f.cssModuleImport(clause, f.r.asset(f.rel, unquote(st.ChildByField("source"))), line)
	}
	if clause.IsNull() {
		f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, File: target})
		if target == "" {
			f.extern(line, "", spec)
		}
		return
	}
	for _, c := range clause.NamedChildren() {
		switch c.Kind() {
		case "identifier":
			f.bind(line, c.Text(), target, "default")
			if target == "" {
				f.extern(line, c.Text(), spec, "default")
			}
		case "namespace_import":
			f.bind(line, c.ChildOfKind("identifier").Text(), target)
			if target == "" {
				f.extern(line, c.ChildOfKind("identifier").Text(), spec)
			}
		case "named_imports":
			for _, s := range c.NamedChildren() {
				if s.Kind() != "import_specifier" {
					continue
				}
				name := s.ChildByField("name").Text()
				alias := s.ChildByField("alias").Text()
				if alias == "" {
					alias = name
				}
				f.bind(line, alias, target, unquoteName(name))
				if target == "" {
					f.extern(line, alias, spec, unquoteName(name))
				}
			}
		}
	}
}

// assetExts are the extensions of imports that load files other than
// code (styles, images, data), which bundlers resolve: a missing one is
// not an unresolved code import.
var assetExts = map[string]bool{".css": true, ".scss": true, ".sass": true, ".less": true, ".styl": true, ".svg": true, ".png": true,
	".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true, ".ico": true, ".json": true, ".html": true, ".md": true,
	".mdx": true, ".txt": true, ".wasm": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".mp3": true, ".mp4": true,
	".webm": true, ".graphql": true, ".gql": true, ".yaml": true, ".yml": true, ".csv": true, ".glsl": true, ".vue": true, ".svelte": true}

// missing records a relative code import (./x, ../x) that matched no
// file (codegraph.AttrUnresolvedImports). Package imports, and imports of
// assets and of components other front ends own, are not counted.
func (f *file) missing(line int, spec, target string) {
	relative := strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") || spec == "." || spec == ".."
	if target != "" || !relative {
		return
	}
	spec, _, _ = strings.Cut(spec, "?") // ./worker.js?worker
	if assetExts[strings.ToLower(path.Ext(spec))] {
		return
	}
	f.mod.MissingImports = append(f.mod.MissingImports, line)
}

func (f *file) bind(line int, local, target string, names ...string) {
	f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, Local: local, File: target, Names: names})
	if target != "" && local != "" {
		if f.localImports == nil {
			f.localImports = map[string]localImport{}
		}
		f.localImports[local] = localImport{target, names}
	}
}

func (f *file) exportStatement(st ts.Node, scope *resolve.Def) {
	line := st.StartLine()
	if decl := st.ChildByField("declaration"); !decl.IsNull() {
		f.statement(decl, st, scope)
		return
	}
	if src := st.ChildByField("source"); !src.IsNull() {
		target := f.r.resolve(f.rel, unquote(src))
		f.missing(line, unquote(src), target)
		switch {
		case st.HasChild("namespace_export"):
			f.bind(line, st.ChildOfKind("namespace_export").NamedChildren()[0].Text(), target)
		case st.HasChild("export_clause"):
			for _, s := range st.ChildOfKind("export_clause").NamedChildren() {
				name := unquoteName(s.ChildByField("name").Text())
				alias := unquoteName(s.ChildByField("alias").Text())
				if alias == "" {
					alias = name
				}
				f.bind(line, alias, target, name)
				f.reexport(alias, target, name)
			}
		default: // export * from
			f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, File: target, Star: true})
			f.reexport("*", target, "*")
		}
		return
	}
	if clause := st.ChildOfKind("export_clause"); !clause.IsNull() {
		for _, s := range clause.NamedChildren() {
			name := unquoteName(s.ChildByField("name").Text())
			alias := unquoteName(s.ChildByField("alias").Text())
			if alias == "" {
				alias = name
			}
			if alias != name {
				f.bind(line, alias, f.rel, name)
			}
			// export { x } of an imported x: the package's path to it.
			if li, ok := f.localImports[name]; ok && len(li.names) > 0 {
				f.reexport(alias, li.target, strings.Join(li.names, "."))
			} else if alias != name {
				f.reexport(alias, f.rel, name)
			}
		}
		return
	}
	// export default <expression>
	if v := st.ChildByField("value"); !v.IsNull() {
		switch v.Kind() {
		case "identifier":
			f.bind(line, "default", f.rel, v.Text())
			f.reexport("default", f.rel, v.Text())
		case "class", "function_expression", "arrow_function", "function", "generator_function":
			name := v.ChildByField("name").Text()
			if name == "" {
				name = "default"
			}
			var d *resolve.Def
			if v.Kind() == "class" {
				d = f.class(v, st, scope, name)
			} else {
				d = f.def(v, st, scope, "function", name)
				if d != nil {
					d.Signature = header(v, v.ChildByField("body"))
					f.uses(v, d)
				}
			}
			if d != nil && name != "default" {
				f.bind(line, "default", f.rel, name)
				f.reexport("default", f.rel, name)
			}
		default:
			if f.compDef != nil && f.vueOptions(v) {
				break
			}
			f.uses(v, scope)
		}
	}
}

// def records a declaration. Repeated names (overloads, declaration
// merging) share a key, which the resolver merges.
func (f *file) def(n, outer ts.Node, parent *resolve.Def, kind, name string) *resolve.Def {
	if name == "" {
		return nil
	}
	member := name
	if parent != nil {
		member = strings.TrimPrefix(parent.Key, f.rel+"::") + "." + name
	}
	d := &resolve.Def{Key: f.rel + "::" + member, Kind: kind, Name: name, Qualified: member,
		StartLine: n.StartLine(), EndLine: n.EndLine(), Summary: jsdoc(outer), Parent: parent,
		SpanStart: outer.StartByte(), SpanEnd: outer.EndByte()}
	if c := leadingDoc(outer); !c.IsNull() {
		d.SpanStart = c.StartByte()
	}
	f.mod.Defs = append(f.mod.Defs, d)
	return d
}

func (f *file) function(n, outer ts.Node, scope *resolve.Def) {
	d := f.def(n, outer, scope, "function", n.ChildByField("name").Text())
	if d == nil {
		return
	}
	d.Signature = header(n, n.ChildByField("body"))
	for _, field := range []string{"type_parameters", "parameters", "return_type", "body"} {
		f.uses(n.ChildByField(field), d)
	}
}

func (f *file) class(n, outer ts.Node, scope *resolve.Def, name string) *resolve.Def {
	if name == "" {
		name = n.ChildByField("name").Text()
	}
	d := f.def(n, outer, scope, "class", name)
	if d == nil {
		return nil
	}
	body := n.ChildByField("body")
	d.Signature = header(n, body)
	for _, c := range n.Children() {
		if c.Kind() == "decorator" {
			f.uses(c, d)
		}
	}
	f.uses(n.ChildByField("type_parameters"), d)
	if h := n.ChildOfKind("class_heritage"); !h.IsNull() {
		for _, c := range h.NamedChildren() {
			switch c.Kind() {
			case "extends_clause":
				for _, v := range c.ChildrenByField("value") {
					if p := chain(v); p != nil {
						d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: v.StartLine(), Kind: "inherits"})
					} else {
						f.uses(v, d)
					}
				}
				f.uses(c.ChildByField("type_arguments"), d)
			case "implements_clause":
				for _, t := range c.NamedChildren() {
					if p := typePath(t); p != nil {
						d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: t.StartLine(), Kind: "implements"})
					}
					f.uses(t.ChildByField("type_arguments"), d)
				}
			}
		}
	}
	declared := map[string]bool{}
	field := func(n, outer ts.Node, name string) *resolve.Def {
		if declared[name] {
			return nil
		}
		declared[name] = true
		fd := f.def(n, outer, d, resolve.FieldKind, name)
		if fd != nil {
			fd.Signature = resolve.Flatten(clipLine(strings.TrimRight(strings.TrimSpace(n.Text()), ";,")))
		}
		return fd
	}
	// Declared fields first, so a constructor's this.x = ... does not
	// redeclare them.
	for _, m := range body.NamedChildren() {
		if m.Kind() != "public_field_definition" {
			continue
		}
		if k := m.ChildByField("value").Kind(); k == "arrow_function" || k == "function_expression" || k == "function" {
			continue
		}
		if fd := field(m, m, memberName(m.ChildByField("name"))); fd != nil {
			f.uses(m.ChildByField("type"), fd)
			f.uses(m.ChildByField("value"), fd)
		}
	}
	for _, m := range body.NamedChildren() {
		switch m.Kind() {
		case "method_definition", "method_signature", "abstract_method_signature":
			md := f.def(m, m, d, "method", memberName(m.ChildByField("name")))
			if md == nil {
				continue
			}
			if md.Name == "constructor" {
				f.ctorFields(m, field)
			}
			md.Signature = header(m, m.ChildByField("body"))
			for _, c := range m.Children() {
				if c.Kind() == "decorator" {
					f.uses(c, md)
				}
			}
			for _, field := range []string{"type_parameters", "parameters", "return_type", "body"} {
				f.uses(m.ChildByField(field), md)
			}
		case "public_field_definition":
			v := m.ChildByField("value")
			if k := v.Kind(); k == "arrow_function" || k == "function_expression" || k == "function" {
				if md := f.def(m, m, d, "method", memberName(m.ChildByField("name"))); md != nil {
					md.Signature = header(m, v.ChildByField("body"))
					f.uses(v, md)
					f.uses(m.ChildByField("type"), md)
				}
				continue
			}
			f.uses(m.ChildByField("type"), d)
			f.uses(v, d)
			for _, c := range m.Children() {
				if c.Kind() == "decorator" {
					f.uses(c, d)
				}
			}
		case "comment":
		default:
			f.uses(m, d)
		}
	}
	return d
}

func (f *file) iface(n, outer ts.Node, scope *resolve.Def) {
	d := f.def(n, outer, scope, "interface", n.ChildByField("name").Text())
	if d == nil {
		return
	}
	body := n.ChildByField("body")
	d.Signature = header(n, body)
	f.uses(n.ChildByField("type_parameters"), d)
	if ext := n.ChildOfKind("extends_type_clause"); !ext.IsNull() {
		for _, t := range ext.NamedChildren() {
			if p := typePath(t); p != nil {
				d.Bases = append(d.Bases, resolve.Ref{Path: p, Line: t.StartLine(), Kind: "inherits"})
			}
			f.uses(t.ChildByField("type_arguments"), d)
		}
	}
	for _, m := range body.NamedChildren() {
		switch m.Kind() {
		case "method_signature":
			if md := f.def(m, m, d, "method", memberName(m.ChildByField("name"))); md != nil {
				md.Signature = resolve.Flatten(strings.TrimRight(m.Text(), ";,"))
				f.uses(m, md)
			}
		case "property_signature":
			// A function-typed property is a method in all but name; plain
			// properties stay part of the interface.
			if t := m.ChildByField("type"); t.NamedChildren() != nil && t.NamedChildren()[0].Kind() == "function_type" {
				if md := f.def(m, m, d, "method", memberName(m.ChildByField("name"))); md != nil {
					md.Signature = resolve.Flatten(strings.TrimRight(m.Text(), ";,"))
					f.uses(t, md)
				}
				continue
			}
			f.uses(m.ChildByField("type"), d)
			if fd := f.def(m, m, d, resolve.FieldKind, memberName(m.ChildByField("name"))); fd != nil {
				fd.Signature = resolve.Flatten(strings.TrimRight(m.Text(), ";,"))
				f.uses(m.ChildByField("type"), fd)
			}
		case "comment":
		default:
			f.uses(m, d)
		}
	}
}

// ctorFields declares a constructor's parameter properties
// (constructor(private x: T)) and the members it assigns on this.
func (f *file) ctorFields(m ts.Node, field func(n, outer ts.Node, name string) *resolve.Def) {
	for _, p := range m.ChildByField("parameters").NamedChildren() {
		if p.Kind() != "required_parameter" && p.Kind() != "optional_parameter" {
			continue
		}
		prop := false
		for _, c := range p.Children() {
			switch c.Kind() {
			case "accessibility_modifier", "readonly", "override_modifier":
				prop = true
			}
		}
		if pat := p.ChildByField("pattern"); prop && pat.Kind() == "identifier" {
			if fd := field(p, p, pat.Text()); fd != nil {
				f.uses(p.ChildByField("type"), fd)
			}
		}
	}
	body := m.ChildByField("body")
	if body.IsNull() {
		return
	}
	body.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "function_declaration", "function_expression", "function", "class", "class_declaration":
			return false // their this is another object
		case "assignment_expression":
			if l := x.ChildByField("left"); l.Kind() == "member_expression" && l.ChildByField("object").Kind() == "this" {
				if name := l.ChildByField("property"); name.Kind() == "property_identifier" {
					st := x
					if p := x.Parent(); p.Kind() == "expression_statement" {
						st = p
					}
					field(st, st, name.Text())
				}
			}
		}
		return true
	})
}

// variables records top-level variables. A variable initialised with a
// function is a function; require() calls are imports.
func (f *file) variables(st, outer ts.Node, scope *resolve.Def) {
	isConst := st.HasChild("const")
	for _, decl := range st.NamedChildren() {
		if decl.Kind() != "variable_declarator" {
			continue
		}
		name, value := decl.ChildByField("name"), decl.ChildByField("value")
		if spec, ok := requireCall(value); ok {
			target := f.r.resolve(f.rel, spec)
			line := decl.StartLine()
			switch name.Kind() {
			case "identifier":
				f.bind(line, name.Text(), target)
				if target == "" {
					f.extern(line, name.Text(), spec)
				}
			case "object_pattern":
				for _, p := range name.NamedChildren() {
					switch p.Kind() {
					case "shorthand_property_identifier_pattern":
						f.bind(line, p.Text(), target, p.Text())
						if target == "" {
							f.extern(line, p.Text(), spec, p.Text())
						}
					case "pair_pattern":
						if v := p.ChildByField("value"); v.Kind() == "identifier" {
							f.bind(line, v.Text(), target, memberName(p.ChildByField("key")))
							if target == "" {
								f.extern(line, v.Text(), spec, memberName(p.ChildByField("key")))
							}
						}
					}
				}
			default:
				f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: line, File: target})
			}
			continue
		}
		if name.Kind() != "identifier" {
			f.uses(value, scope)
			continue
		}
		kind := "variable"
		if isConst {
			kind = "constant"
		}
		var body ts.Node
		switch value.Kind() {
		case "arrow_function", "function_expression", "function", "generator_function":
			kind, body = "function", value.ChildByField("body")
		case "class":
			f.class(value, outer, scope, name.Text())
			continue
		}
		d := f.def(decl, outer, scope, kind, name.Text())
		if d == nil {
			continue
		}
		keyword := st.FirstChild().Text() // const, let or var
		if kind == "function" {
			d.Signature = keyword + " " + header(decl, body)
		} else {
			d.Signature = resolve.Flatten(clipLine(keyword + " " + decl.Text()))
		}
		f.uses(decl.ChildByField("type"), d)
		f.uses(value, d)
	}
}

// requireOrUses handles a top-level expression: a bare require("x") is a
// side-effect import; anything else is module-level uses.
func (f *file) requireOrUses(st ts.Node, scope *resolve.Def) {
	if x := st.NamedChildren(); len(x) == 1 {
		if spec, ok := requireCall(x[0]); ok {
			target := f.r.resolve(f.rel, spec)
			f.missing(st.StartLine(), spec, target)
			f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: st.StartLine(), File: target})
			return
		}
	}
	f.uses(st, scope)
}

func requireCall(n ts.Node) (string, bool) {
	if n.Kind() != "call_expression" || n.ChildByField("function").Text() != "require" {
		return "", false
	}
	args := n.ChildByField("arguments").NamedChildren()
	if len(args) != 1 || args[0].Kind() != "string" {
		return "", false
	}
	return unquote(args[0]), true
}

// uses records calls and references in n for d (the file when d is nil).
func (f *file) uses(n ts.Node, d *resolve.Def) {
	if n.IsNull() {
		return
	}
	add := func(u resolve.Use) {
		if d == nil {
			f.mod.AddUse(u)
		} else {
			d.AddUse(u)
		}
	}
	n.Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "call_expression":
			fn := x.ChildByField("function")
			if fn.Kind() == "import" {
				// import("./x"): a dynamic import.
				if args := x.ChildByField("arguments").NamedChildren(); len(args) == 1 && args[0].Kind() == "string" {
					target := f.r.resolve(f.rel, unquote(args[0]))
					f.missing(x.StartLine(), unquote(args[0]), target)
					if target == "" {
						f.assetRef(x.StartLine(), unquote(args[0]))
					}
					f.mod.Imports = append(f.mod.Imports, &resolve.Import{Line: x.StartLine(), File: target})
				}
				return true
			}
			if p := callee(fn); p != nil {
				add(resolve.Use{Path: p, Line: fn.StartLine(), Call: true})
				if fn.Kind() == "member_expression" {
					f.uses(fn.ChildByField("object"), d)
				}
				f.uses(x.ChildByField("type_arguments"), d)
				f.uses(x.ChildByField("arguments"), d)
				return false
			}
		case "new_expression":
			c := x.ChildByField("constructor")
			if p := chain(c); p != nil {
				add(resolve.Use{Path: p, Line: c.StartLine(), Call: true})
				f.uses(x.ChildByField("type_arguments"), d)
				f.uses(x.ChildByField("arguments"), d)
				return false
			}
		case "member_expression":
			if p := chain(x); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
				return false
			}
		case "jsx_opening_element", "jsx_self_closing_element":
			// <Component />: rendering calls the component.
			name := x.ChildByField("name")
			if p := chain(name); p != nil && startsUpper(p[len(p)-1]) {
				add(resolve.Use{Path: p, Line: name.StartLine(), Call: true})
			}
			for _, a := range x.ChildrenByField("attribute") {
				f.uses(a, d)
			}
			return false
		case "identifier", "shorthand_property_identifier":
			// Declared names and binding targets are not uses.
			switch x.Field() {
			case "name", "property", "label", "key", "pattern", "left", "parameter", "alias", "index_type":
				return false
			}
			if x.Text() == "undefined" {
				return false
			}
			add(resolve.Use{Path: []string{x.Text()}, Line: x.StartLine()})
			return false
		case "type_identifier":
			if x.Field() == "name" {
				return false
			}
			add(resolve.Use{Path: []string{x.Text()}, Line: x.StartLine()})
			return false
		case "nested_type_identifier":
			if p := typePath(x); p != nil {
				add(resolve.Use{Path: p, Line: x.StartLine()})
			}
			return false
		case "required_parameter", "optional_parameter":
			f.uses(x.ChildByField("type"), d)
			f.uses(x.ChildByField("value"), d)
			for _, c := range x.Children() {
				if c.Kind() == "decorator" {
					f.uses(c, d)
				}
			}
			return false
		case "pair":
			f.uses(x.ChildByField("value"), d)
			if k := x.ChildByField("key"); k.Kind() == "computed_property_name" {
				f.uses(k, d)
			}
			return false
		case "string", "comment", "regex", "template_string":
			return x.Kind() == "template_string"
		}
		return true
	})
}

// callee is a call's target path, with this and super members, and a
// method on an unknown receiver ("" head).
func callee(fn ts.Node) []string {
	if p := chain(fn); p != nil {
		return p
	}
	if fn.Kind() == "member_expression" {
		return []string{"", memberName(fn.ChildByField("property"))}
	}
	return nil
}

// chain is the path of a.b.c, this.x or super.x; nil otherwise.
func chain(n ts.Node) []string {
	switch n.Kind() {
	case "identifier", "type_identifier":
		return []string{n.Text()}
	case "this":
		return []string{resolve.Self}
	case "super":
		return []string{resolve.Super}
	case "member_expression", "nested_identifier":
		obj := n.ChildByField("object")
		prop := n.ChildByField("property")
		if obj.IsNull() { // nested_identifier: a.b
			kids := n.NamedChildren()
			if len(kids) != 2 {
				return nil
			}
			obj, prop = kids[0], kids[1]
		}
		p := chain(obj)
		if p == nil || prop.Kind() == "private_property_identifier" && p[0] != resolve.Self {
			return nil
		}
		return append(p, memberName(prop))
	case "non_null_expression", "parenthesized_expression":
		if k := n.NamedChildren(); len(k) == 1 {
			return chain(k[0])
		}
	}
	return nil
}

// typePath is the path a type expression names: T, ns.T or T<...>.
func typePath(n ts.Node) []string {
	switch n.Kind() {
	case "type_identifier", "identifier":
		return []string{n.Text()}
	case "nested_type_identifier":
		p := chain(n.ChildByField("module"))
		if p == nil {
			return nil
		}
		return append(p, n.ChildByField("name").Text())
	case "generic_type":
		return typePath(n.ChildByField("name"))
	case "member_expression":
		return chain(n)
	}
	return nil
}

func memberName(n ts.Node) string {
	switch n.Kind() {
	case "string":
		return unquote(n)
	case "computed_property_name":
		return ""
	}
	return n.Text()
}

// header is a declaration's text up to its body.
func header(n, body ts.Node) string {
	s := n.Text()
	if !body.IsNull() && body.StartByte() > n.StartByte() {
		s = s[:body.StartByte()-n.StartByte()]
	}
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "=>")
	s = strings.TrimSuffix(strings.TrimSpace(s), "=")
	return resolve.Flatten(strings.TrimRight(s, ";"))
}

// leadingDoc is the /** comment directly above n, if any.
func leadingDoc(n ts.Node) ts.Node {
	var prev ts.Node
	for c := n.Parent().FirstChild(); !c.IsNull() && c.StartByte() < n.StartByte(); c = c.NextSibling() {
		prev = c
	}
	if prev.Kind() == "comment" && strings.HasPrefix(prev.Text(), "/**") && prev.EndLine() >= n.StartLine()-1 {
		return prev
	}
	return ts.Node{}
}

// jsdoc is the description of n's leading /** comment, without @tags.
func jsdoc(n ts.Node) string {
	c := leadingDoc(n)
	if c.IsNull() {
		return ""
	}
	var lines []string
	for _, ln := range strings.Split(resolve.CleanComment(c.Text()), "\n") {
		if strings.HasPrefix(ln, "@") {
			break
		}
		lines = append(lines, ln)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func unquote(n ts.Node) string {
	if n.Kind() != "string" {
		return ""
	}
	var b strings.Builder
	for _, c := range n.NamedChildren() {
		if c.Kind() == "string_fragment" {
			b.WriteString(c.Text())
		}
	}
	return b.String()
}

func unquoteName(s string) string { return strings.Trim(s, `"'`) }

func startsUpper(s string) bool { return s != "" && s[0] >= 'A' && s[0] <= 'Z' }

func isTest(rel string) bool {
	base := path.Base(rel)
	for _, m := range []string{".test.", ".spec.", "_test."} {
		if strings.Contains(base, m) {
			return true
		}
	}
	return slices.ContainsFunc(strings.Split(path.Dir(rel), "/"), func(s string) bool {
		return s == "__tests__" || s == "test" || s == "tests"
	})
}

func lineCount(src []byte) int {
	n := bytes.Count(src, []byte("\n"))
	if len(src) > 0 && src[len(src)-1] != '\n' {
		n++
	}
	return n
}

func clipLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Environment access: a member of process.env, import.meta.env or Bun.env
// (dotted, subscripted by a string, or destructured), and Deno.env calls
// with a string first.
var (
	envObjects = map[string]bool{"process.env": true, "import.meta.env": true, "Bun.env": true}
	envCalls   = map[string]bool{"Deno.env.get": false, "Deno.env.has": false, "Deno.env.set": true, "Deno.env.delete": true}
)

// envAccess records n if it reads or sets an environment variable. A
// member sets the variable when it is assigned or deleted.
func envAccess(m *resolve.Module, n ts.Node) {
	switch n.Kind() {
	case "member_expression", "subscript_expression":
		if !envObjects[compact(n.ChildByField("object").Text())] {
			return
		}
		var name string
		if n.Kind() == "member_expression" {
			if p := n.ChildByField("property"); p.Kind() == "property_identifier" {
				name = p.Text()
			}
		} else {
			name = unquote(n.ChildByField("index"))
		}
		if name == "" {
			return
		}
		p := n.Parent()
		sets := p.Kind() == "assignment_expression" && n.Field() == "left" ||
			p.Kind() == "augmented_assignment_expression" && n.Field() == "left" ||
			p.Kind() == "unary_expression" && strings.HasPrefix(p.Text(), "delete")
		m.AddEnv(name, n.StartLine(), sets)
	case "call_expression":
		sets, ok := envCalls[compact(n.ChildByField("function").Text())]
		if !ok {
			return
		}
		if args := n.ChildByField("arguments").NamedChildren(); len(args) > 0 {
			if name := unquote(args[0]); name != "" {
				m.AddEnv(name, n.StartLine(), sets)
			}
		}
	case "variable_declarator":
		pat := n.ChildByField("name")
		if pat.Kind() != "object_pattern" || !envObjects[compact(n.ChildByField("value").Text())] {
			return
		}
		for _, c := range pat.NamedChildren() {
			switch c.Kind() {
			case "shorthand_property_identifier_pattern":
				m.AddEnv(c.Text(), c.StartLine(), false)
			case "pair_pattern":
				if k := c.ChildByField("key"); k.Kind() == "property_identifier" {
					m.AddEnv(k.Text(), c.StartLine(), false)
				} else if name := unquote(k); name != "" {
					m.AddEnv(name, c.StartLine(), false)
				}
			case "object_assignment_pattern":
				if l := c.ChildByField("left"); l.Kind() == "shorthand_property_identifier_pattern" {
					m.AddEnv(l.Text(), c.StartLine(), false)
				}
			}
		}
	}
}

func compact(s string) string { return strings.Join(strings.Fields(s), "") }
