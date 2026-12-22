package golang

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	gomodule "golang.org/x/mod/module"
)

// Deps says where TypeChecked may read the types of modules outside the
// repository. The zero value reads none: their packages stay empty.
type Deps struct {
	// ModCache is a Go module cache (GOMODCACHE). A required module is read
	// from it only when the cache's hash of the module's zip matches the
	// repository's go.sum, so every machine that has the module sees the
	// same source; one that does not has its packages empty.
	ModCache string
}

// depLoader type-checks the packages of required modules from source,
// without function bodies: importers need only their declarations.
type depLoader struct {
	s        *state
	modCache string
	// mods are the corpus's go.mod requirements, by module directory.
	mods map[string]*requirements
	// pkgs caches packages by resolved directory (module@version/subdir),
	// so a package imported by several corpus packages is one package.
	pkgs     map[string]*types.Package
	checking map[string]bool
	// missing records modules that could not be read, warned once.
	missing map[string]bool
	// Loaded counts the packages type-checked.
	loaded int
}

// requirements are one go.mod's required versions, its replacements, its
// go.sum's hashes and, when vendored, its vendor directory.
type requirements struct {
	dir     string // corpus directory of the go.mod
	require map[string]string
	replace map[string]gomodule.Version // old path (or path@version) -> new
	sums    map[string]string           // path@version -> h1 hash
	vendor  bool
}

func newDepLoader(s *state, d Deps) *depLoader {
	if d.ModCache == "" {
		return nil
	}
	return &depLoader{s: s, modCache: d.ModCache, mods: map[string]*requirements{}, pkgs: map[string]*types.Package{},
		checking: map[string]bool{}, missing: map[string]bool{}}
}

// requirementsOf reads the go.mod of a corpus module directory, once.
func (d *depLoader) requirementsOf(dir string) *requirements {
	if r, ok := d.mods[dir]; ok {
		return r
	}
	r := &requirements{dir: dir, require: map[string]string{}, replace: map[string]gomodule.Version{}, sums: map[string]string{}}
	d.mods[dir] = r
	gomod := path.Join(dir, "go.mod")
	data, err := fs.ReadFile(d.s.fsys, gomod)
	if err != nil {
		return r
	}
	f, err := modfile.ParseLax(gomod, data, nil)
	if err != nil {
		d.s.warnf("%s: %v", gomod, err)
		return r
	}
	for _, req := range f.Require {
		r.require[req.Mod.Path] = req.Mod.Version
	}
	for _, rep := range f.Replace {
		key := rep.Old.Path
		if rep.Old.Version != "" {
			key += "@" + rep.Old.Version
		}
		r.replace[key] = rep.New
	}
	if sum, err := fs.ReadFile(d.s.fsys, path.Join(dir, "go.sum")); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(sum))
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) == 3 && !strings.HasSuffix(fields[1], "/go.mod") {
				r.sums[fields[0]+"@"+fields[1]] = fields[2]
			}
		}
	}
	if _, err := fs.Stat(d.s.fsys, path.Join(dir, "vendor", "modules.txt")); err == nil {
		r.vendor = true
	}
	return r
}

// moduleDirOf is the corpus directory of the go.mod that owns dir.
func (s *state) moduleDirOf(dir string) (string, bool) {
	for _, m := range s.modules {
		if m.dir == "" || dir == m.dir || strings.HasPrefix(dir, m.dir+"/") {
			return m.dir, true
		}
	}
	return "", false
}

// load returns the package importPath as the corpus module in modDir
// resolves it, or nil when no required module provides it or the module
// cannot be read.
func (d *depLoader) load(modDir, importPath string) *types.Package {
	r := d.requirementsOf(modDir)
	var modPath string
	for p := range r.require {
		if (importPath == p || strings.HasPrefix(importPath, p+"/")) && len(p) > len(modPath) {
			modPath = p
		}
	}
	if modPath == "" {
		return nil
	}
	sub := strings.TrimPrefix(strings.TrimPrefix(importPath, modPath), "/")
	var fsys fs.FS
	var dir, key string
	if r.vendor {
		fsys, dir, key = d.s.fsys, path.Join(modDir, "vendor", importPath), "vendor:"+path.Join(modDir, "vendor", importPath)
	} else {
		mv := gomodule.Version{Path: modPath, Version: r.require[modPath]}
		if rep, ok := r.replace[mv.Path+"@"+mv.Version]; ok {
			mv = rep
		} else if rep, ok := r.replace[mv.Path]; ok {
			mv = rep
		}
		if mv.Version == "" {
			// A replacement by a directory: inside the corpus its packages
			// are corpus packages already; outside it they are not read.
			return nil
		}
		root, err := d.moduleRoot(r, mv)
		if err != nil {
			if !d.missing[mv.String()] {
				d.missing[mv.String()] = true
				d.s.warnf("module %s: %v; its packages are empty", mv, err)
			}
			return nil
		}
		fsys, dir, key = os.DirFS(root), sub, mv.String()+"/"+sub
		if dir == "" {
			dir = "."
		}
	}
	if tp, ok := d.pkgs[key]; ok {
		return tp
	}
	if d.checking[key] {
		return nil // an import cycle; go/types reports it
	}
	d.checking[key] = true
	defer delete(d.checking, key)
	tp := d.check(modDir, importPath, fsys, dir)
	d.pkgs[key] = tp
	return tp
}

// moduleRoot is a module's directory in the cache, once the cache's hash
// of its zip is the one go.sum records.
func (d *depLoader) moduleRoot(r *requirements, mv gomodule.Version) (string, error) {
	want, ok := r.sums[mv.String()]
	if !ok {
		return "", errors.New("not in go.sum")
	}
	ep, err := gomodule.EscapePath(mv.Path)
	if err != nil {
		return "", err
	}
	ev, err := gomodule.EscapeVersion(mv.Version)
	if err != nil {
		return "", err
	}
	got, err := os.ReadFile(filepath.Join(d.modCache, "cache", "download", filepath.FromSlash(ep), "@v", ev+".ziphash")) //nolint:gosec // the module cache, by escaped module path
	if err != nil {
		return "", errors.New("not in the module cache")
	}
	if strings.TrimSpace(string(got)) != want {
		return "", errors.New("the module cache's hash is not go.sum's")
	}
	root := filepath.Join(d.modCache, filepath.FromSlash(ep)+"@"+ev)
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return "", errors.New("not extracted in the module cache")
	}
	return root, nil
}

// check parses a dependency package's library files, selected with the
// fixed build context, drops their function bodies and type-checks them.
func (d *depLoader) check(modDir, importPath string, fsys fs.FS, dir string) *types.Package {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil
	}
	bctx := buildContext(fsys)
	var files []*ast.File
	name := ""
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		if ok, err := bctx.MatchFile(dir, n); err != nil || !ok {
			continue
		}
		src, err := fs.ReadFile(fsys, path.Join(dir, n))
		if err != nil {
			continue
		}
		f, _ := parser.ParseFile(d.s.fset, "dep:"+importPath+"/"+n, src, parser.SkipObjectResolution)
		if f == nil || (name != "" && f.Name.Name != name) || strings.HasSuffix(f.Name.Name, "_test") {
			continue
		}
		name = f.Name.Name
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok {
				fd.Body = nil
			}
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return nil
	}
	conf := types.Config{
		Importer: importerFunc(func(p string) (*types.Package, error) {
			return d.s.importFrom(modDir, p)
		}),
		Error:                    func(error) {},
		FakeImportC:              true,
		DisableUnusedImportCheck: true,
		IgnoreFuncBodies:         true,
	}
	tp, _ := conf.Check(importPath, d.s.fset, files, nil)
	d.loaded++
	return tp
}

// importFrom resolves importPath for a package of the corpus module in
// modDir: the corpus, the standard library, then the module's
// requirements, else an empty package.
func (s *state) importFrom(modDir, importPath string) (*types.Package, error) {
	if _, ok := s.pkgs[importPath]; ok {
		if tp, err := s.lib(importPath); err == nil && tp != nil {
			return tp, nil
		}
	}
	if tp, err := s.std.load(importPath); err != nil {
		if !s.stdWarned {
			s.stdWarned = true
			s.warnf("standard library types: %v", err)
		}
	} else if tp != nil {
		return tp, nil
	}
	if s.deps != nil {
		if tp := s.deps.load(modDir, importPath); tp != nil {
			return tp, nil
		}
	}
	tp := types.NewPackage(importPath, guessName(importPath))
	tp.MarkComplete()
	return tp, nil
}

// summary describes what TypeChecked read from outside the corpus.
func (d *depLoader) summary() string {
	if d == nil {
		return ""
	}
	missing := make([]string, 0, len(d.missing))
	for m := range d.missing {
		missing = append(missing, m)
	}
	slices.Sort(missing)
	return fmt.Sprintf("%d dependency packages type-checked, %d modules unavailable", d.loaded, len(missing))
}
