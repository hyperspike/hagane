// Package golang extracts Go code graphs with the standard library's parser
// and type checker. Calls, method sets, embedding and interface satisfaction
// come from go/types rather than name matching, so references inside the
// repository resolve exactly. Imports from outside the repository are
// type-checked as empty packages: edges into them are not emitted, and the
// errors they cause are ignored.
package golang

import (
	"bufio"
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
)

// Extractor is the Go language extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "go" }

// buildContext fixes the target platform so every client selects the same
// files whatever it runs on; otherwise OS-specific files would make clients
// on different machines keep replacing each other's graph.
func buildContext(fsys fs.FS) build.Context {
	c := build.Default
	c.GOOS, c.GOARCH, c.CgoEnabled = "linux", "amd64", true
	c.BuildTags = nil
	c.GOPATH = ""
	// Read build constraints through the corpus file system, with
	// repository-relative paths.
	c.JoinPath = path.Join
	c.IsAbsPath = func(string) bool { return false }
	c.OpenFile = func(name string) (io.ReadCloser, error) { return fsys.Open(name) }
	return c
}

// unit is one type-checking unit: a package's library plus in-package test
// files, or its external test package.
type unit struct {
	id         string // key prefix: repository-relative dir ("." for the root), "_test" suffixed for external tests
	importPath string
	files      []*ast.File
	paths      []string // repository-relative, parallel to files
	pkg        *types.Package
	info       *types.Info
	// testSuites caches testifySuites(files); see suites.
	testSuites map[string]bool
}

// suites are the unit's testify suite types.
func (u *unit) suites() map[string]bool {
	if u.testSuites == nil {
		u.testSuites = testifySuites(u.files)
	}
	return u.testSuites
}

type pkgDir struct {
	dir        string // repository-relative
	importPath string
	name       string
	lib        []string
	tests      []string // in-package _test.go files
	xtests     []string // package <name>_test files
}

type state struct {
	// modules are the corpus's go.mod files, longest directory first.
	modules  []module
	fsys     fs.FS
	opts     extract.Options
	fset     *token.FileSet
	parsed   map[string]*ast.File // rel path -> AST
	pkgs     map[string]*pkgDir   // import path -> package
	libs     map[string]*types.Package
	checking map[string]bool
	warnings []string
}

// Extract implements extract.Extractor. It drops the refs to protobuf rpcs;
// extract.Extract calls ExtractRefs instead.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, warnings, err := x.ExtractRefs(ctx, opts)
	return files, warnings, err
}

// ExtractRefs implements extract.Linker: generated connect-go and grpc-go
// code links to the protobuf rpcs it serves and calls (rpc.go).
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	s := &state{fsys: fsys, opts: opts, fset: token.NewFileSet(), parsed: map[string]*ast.File{}, pkgs: map[string]*pkgDir{},
		libs: map[string]*types.Package{}, checking: map[string]bool{}}

	modules, err := findModules(fsys, opts)
	if err != nil {
		return nil, nil, nil, err
	}
	s.modules = modules
	byDir := map[string][]string{}
	if err := extract.WalkFiles(fsys, opts, func(name string) bool { return strings.HasSuffix(name, ".go") }, func(rel string) error {
		byDir[path.Dir(rel)] = append(byDir[path.Dir(rel)], rel)
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	bctx := buildContext(fsys)
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		s.loadDir(&bctx, modules, dir, byDir[dir])
	}

	importPaths := make([]string, 0, len(s.pkgs))
	for p := range s.pkgs {
		importPaths = append(importPaths, p)
	}
	slices.Sort(importPaths)

	e := newEmitter(s)
	e.findMounts()
	for _, ip := range importPaths {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		p := s.pkgs[ip]
		// The library alone, as importers see it (cached for them), and
		// with its in-package tests, which is what gets emitted.
		if _, err := s.lib(ip); err != nil {
			s.warnf("%s: %v", p.dir, err)
		}
		if files := append(slices.Clone(p.lib), p.tests...); len(files) > 0 {
			e.emitUnit(s.check(dirID(p.dir), ip, files))
		}
		if len(p.xtests) > 0 {
			e.emitUnit(s.check(dirID(p.dir)+"_test", ip+"_test", p.xtests))
		}
	}
	e.emitImplements(importPaths)
	e.emitRPCs(importPaths)
	e.emitAPI(importPaths)
	gorm, models := e.gormRefs()
	files := e.files()
	extract.MarkModels(files, models)
	return files, slices.Concat(e.rpcs, e.embeds, e.api, e.policy, e.metrics, e.sql, gorm), s.warnings, nil
}

func dirID(dir string) string {
	if dir == "" {
		return "."
	}
	return dir
}

func (s *state) warnf(format string, args ...any) {
	s.warnings = append(s.warnings, fmt.Sprintf(format, args...))
}

type module struct{ dir, path string }

// findModules reads every go.mod in the corpus. The longest matching module
// directory owns a package directory.
func findModules(fsys fs.FS, opts extract.Options) ([]module, error) {
	var mods []module
	err := extract.WalkFiles(fsys, opts, func(name string) bool { return name == "go.mod" }, func(rel string) error {
		f, err := fsys.Open(rel)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if rest, ok := strings.CutPrefix(line, "module"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
				mp := strings.TrimSpace(rest)
				if i := strings.Index(mp, "//"); i >= 0 {
					mp = strings.TrimSpace(mp[:i])
				}
				if uq, err := strconv.Unquote(mp); err == nil {
					mp = uq
				}
				dir := path.Dir(rel)
				if dir == "." {
					dir = ""
				}
				mods = append(mods, module{dir: dir, path: mp})
				break
			}
		}
		return sc.Err()
	})
	slices.SortFunc(mods, func(a, b module) int { return len(b.dir) - len(a.dir) })
	return mods, err
}

// importPathOf maps a repository directory to its import path. Directories
// outside every module use their relative path.
func importPathOf(mods []module, dir string) string {
	if dir == "." {
		dir = ""
	}
	for _, m := range mods {
		switch {
		case m.dir == dir:
			return m.path
		case m.dir == "":
			return m.path + "/" + dir
		case strings.HasPrefix(dir, m.dir+"/"):
			return m.path + "/" + strings.TrimPrefix(dir, m.dir+"/")
		}
	}
	if dir == "" {
		return "_root"
	}
	return dir
}

// loadDir selects and parses one directory's files with the fixed build
// context and sorts them into library, test and external test files.
func (s *state) loadDir(bctx *build.Context, mods []module, dir string, files []string) {
	p := &pkgDir{dir: dir, importPath: importPathOf(mods, dir)}
	if dir == "." {
		p.dir = ""
	}
	for _, rel := range files {
		ok, err := bctx.MatchFile(dir, path.Base(rel))
		if err != nil {
			s.warnf("%s: %v", rel, err)
			continue
		}
		if !ok {
			continue
		}
		src, err := fs.ReadFile(s.fsys, rel)
		if err != nil {
			s.warnf("%s: %v", rel, err)
			continue
		}
		f, err := parser.ParseFile(s.fset, rel, src, parser.ParseComments|parser.SkipObjectResolution)
		if f == nil {
			s.warnf("%s: %v", rel, err)
			continue
		}
		if err != nil {
			// Keep the partial AST: a syntax error in one function should
			// not hide the rest of the file.
			s.warnf("%s: syntax errors; extracted what parsed", rel)
		}
		name := f.Name.Name
		isTest := strings.HasSuffix(rel, "_test.go")
		switch {
		case isTest && strings.HasSuffix(name, "_test") && (p.name == "" || name == p.name+"_test"):
			p.xtests = append(p.xtests, rel)
		case p.name == "" || name == p.name:
			p.name = name
			if isTest {
				p.tests = append(p.tests, rel)
			} else {
				p.lib = append(p.lib, rel)
			}
		default:
			s.warnf("%s: package %s conflicts with package %s in the same directory; skipped", rel, name, p.name)
			continue
		}
		s.parsed[rel] = f
	}
	// An external test file seen before the package name was known.
	if p.name != "" {
		kept := p.xtests[:0]
		for _, x := range p.xtests {
			if s.parsed[x].Name.Name == p.name+"_test" {
				kept = append(kept, x)
			} else {
				s.warnf("%s: test package does not match package %s; skipped", x, p.name)
			}
		}
		p.xtests = kept
	}
	if len(p.lib)+len(p.tests)+len(p.xtests) > 0 {
		s.pkgs[p.importPath] = p
	}
}

// lib type-checks a package's library files (no tests), as importers see
// it. Results are cached.
func (s *state) lib(importPath string) (*types.Package, error) {
	if tp, ok := s.libs[importPath]; ok {
		return tp, nil
	}
	p, ok := s.pkgs[importPath]
	if !ok {
		return nil, fmt.Errorf("not in the corpus")
	}
	if s.checking[importPath] {
		return nil, fmt.Errorf("import cycle through %s", importPath)
	}
	s.checking[importPath] = true
	defer delete(s.checking, importPath)
	u := s.check(dirID(p.dir), importPath, p.lib)
	s.libs[importPath] = u.pkg
	return u.pkg, nil
}

// check type-checks files as one package. Errors (mostly from imports
// outside the corpus) are tolerated: go/types keeps going and records what
// it could resolve.
func (s *state) check(id, importPath string, paths []string) *unit {
	u := &unit{id: id, importPath: importPath, info: &types.Info{
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
		Types:      map[ast.Expr]types.TypeAndValue{},
	}}
	for _, p := range paths {
		u.files = append(u.files, s.parsed[p])
		u.paths = append(u.paths, p)
	}
	conf := types.Config{
		Importer:                 importerFunc(s.importPkg),
		Error:                    func(error) {},
		FakeImportC:              true,
		DisableUnusedImportCheck: true,
		GoVersion:                "",
	}
	u.pkg, _ = conf.Check(importPath, s.fset, u.files, u.info)
	return u
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// importPkg serves corpus packages type-checked from source, and an empty,
// complete package for anything else.
func (s *state) importPkg(importPath string) (*types.Package, error) {
	if _, ok := s.pkgs[importPath]; ok {
		if tp, err := s.lib(importPath); err == nil && tp != nil {
			return tp, nil
		}
	}
	tp := types.NewPackage(importPath, guessName(importPath))
	tp.MarkComplete()
	return tp, nil
}

// guessName is the conventional package name for an import path: its last
// element, skipping a major-version suffix and gopkg.in's .vN.
func guessName(importPath string) string {
	parts := strings.Split(importPath, "/")
	name := parts[len(parts)-1]
	if len(parts) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
		name = parts[len(parts)-2]
	}
	if i := strings.Index(name, ".v"); i > 0 {
		name = name[:i]
	}
	name = strings.TrimPrefix(name, "go-")
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '.' {
			return '_'
		}
		return r
	}, name)
}
