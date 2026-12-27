package reference

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/manifest"
)

// Verification records how a fetched module was checked.
const (
	// VerifiedSumDB: the zip's hash matched the checksum database.
	VerifiedSumDB = "sumdb"
	// VerifiedProxyOnly: GOSUMDB is off, so the zip is only what the
	// proxy (a trusted mirror) served.
	VerifiedProxyOnly = "proxy"
)

// ErrHashMismatch is a module zip whose hash is not the one recorded for
// it.
var ErrHashMismatch = errors.New("reference: module hash mismatch")

// GoFetcher fetches, verifies and extracts Go modules.
type GoFetcher struct {
	Proxy *GoProxy
	// SumDB verifies zips; nil means GOSUMDB=off (VerifiedProxyOnly).
	SumDB *GoSumDB
}

// NewGoFetcher builds a fetcher from cfg, or an error when Go fetching
// is off.
func NewGoFetcher(cfg Config, state TreeState) (*GoFetcher, error) {
	if !cfg.Enabled(EcosystemGo) {
		return nil, errors.New("reference: fetching Go modules is off")
	}
	f := &GoFetcher{Proxy: NewGoProxy(cfg.Registries[EcosystemGo], cfg.HTTP)}
	if cfg.GoSumDB != "off" {
		db, err := NewGoSumDB(cfg.GoSumDB, state, cfg.HTTP)
		if err != nil {
			return nil, err
		}
		f.SumDB = db
	}
	return f, nil
}

// GoModule is one extracted Go module version.
type GoModule struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	// Hash is the module zip's h1: hash.
	Hash string `json:"hash"`
	// Verified is VerifiedSumDB or VerifiedProxyOnly; CheckedBy names the
	// checksum database.
	Verified  string `json:"verified"`
	CheckedBy string `json:"checked_by,omitempty"`
	// Packages are the import paths extracted, and Missing those asked
	// for that the module has no Go files for.
	Packages []string         `json:"packages"`
	Missing  []string         `json:"missing,omitempty"`
	Files    []codegraph.File `json:"files"`
	Warnings []string         `json:"warnings,omitempty"`
	// Source holds each extracted file's content by path, for storing.
	Source map[string][]byte `json:"-"`
	// Licence is the SPDX expression the version declares, or its
	// licence file's, as licence.go reads it; "" when not known.
	Licence string `json:"licence,omitempty"`
}

// Fetch downloads path@version, verifies it, and extracts the packages
// named (import paths within the module), or every package when none
// are. want, when set, is a hash the caller expects too (a tenant's
// go.sum line); a zip matching the database but not want fails.
//
// Only library files are extracted: no _test.go files, testdata or
// vendor directories. Nothing in the module is run.
func (f *GoFetcher) Fetch(ctx context.Context, modPath, version string, packages []string, want string) (*GoModule, error) {
	data, err := f.Proxy.Zip(ctx, modPath, version)
	if err != nil {
		return nil, err
	}
	z, err := openModuleZip(data, modPath, version)
	if err != nil {
		return nil, err
	}
	got, err := z.hash()
	if err != nil {
		return nil, err
	}
	m := &GoModule{Path: modPath, Version: version, Hash: got, Verified: VerifiedProxyOnly}
	if f.SumDB != nil {
		recorded, err := f.SumDB.Hash(ctx, modPath, version)
		if err != nil {
			return nil, err
		}
		if recorded != got {
			return nil, fmt.Errorf("%w: %s@%s is %s, the checksum database records %s", ErrHashMismatch, modPath, version, got, recorded)
		}
		m.Verified, m.CheckedBy = VerifiedSumDB, f.SumDB.Name()
	}
	if want != "" && want != got {
		return nil, fmt.Errorf("%w: %s@%s is %s, expected %s", ErrHashMismatch, modPath, version, got, want)
	}
	fsys, err := z.fsys()
	if err != nil {
		return nil, err
	}
	if err := ExtractModule(ctx, fsys, m, packages); err != nil {
		return nil, err
	}
	return m, nil
}

// ExtractModule extracts the packages named (import paths within m.Path;
// every package when none are) from a module's files, rooted at fsys, into
// m: Packages, Missing, Files, Warnings and Source. Only library files are
// read: no _test.go files, testdata or vendor directories. The packages of
// the module that the named ones import, directly or not, are extracted
// with them, so calls between the module's own packages stay in its graph
// (rest.TransportFor calling transport.New in client-go) and a walk
// through the dependency can follow them. go.mod is read too, so the
// module's uses of other modules are external references, at the versions
// it requires, as a tenant's are.
func ExtractModule(ctx context.Context, fsys fs.FS, m *GoModule, packages []string) error {
	m.Licence = goLicence(fsys)
	dirs, err := packageDirs(fsys, m.Path, packages)
	if err != nil {
		return err
	}
	for _, p := range packages {
		if _, ok := dirs[p]; !ok {
			m.Missing = append(m.Missing, p)
		}
	}
	if len(packages) > 0 && len(dirs) > 0 {
		if err := importClosure(fsys, m.Path, dirs); err != nil {
			return err
		}
	}
	include := map[string]bool{}
	for p, d := range dirs {
		m.Packages = append(m.Packages, p)
		include[d] = true
	}
	slices.Sort(m.Packages)
	if len(m.Packages) == 0 {
		return nil
	}
	res, err := extract.Extract(ctx, extract.Options{FS: fsys, Include: func(rel string) bool {
		if rel == "go.mod" {
			return true
		}
		return strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go") && include[path.Dir(rel)]
	}}, golang.Extractor{}, manifest.Extractor{})
	if err != nil {
		return err
	}
	m.Files, m.Warnings = res.Files, res.Warnings
	m.Source = map[string][]byte{}
	for _, f := range m.Files {
		if b, err := fs.ReadFile(fsys, f.Path); err == nil {
			m.Source[f.Path] = b
		}
	}
	return nil
}

// maxClosurePackages caps the packages ExtractModule adds for the named
// packages' imports within their module.
const maxClosurePackages = 400

// importClosure adds to dirs (import path -> directory) the module's
// packages that dirs' packages import, directly or not, up to
// maxClosurePackages in all. Imports are read from each library file's
// import block, whatever its build constraints.
func importClosure(fsys fs.FS, modPath string, dirs map[string]string) error {
	all, err := packageDirs(fsys, modPath, nil)
	if err != nil {
		return err
	}
	queue := slices.Sorted(maps.Values(dirs))
	fset := token.NewFileSet()
	for len(queue) > 0 && len(dirs) < maxClosurePackages {
		d := queue[0]
		queue = queue[1:]
		entries, err := fs.ReadDir(fsys, d)
		if err != nil {
			return err
		}
		for _, e := range entries {
			n := e.Name()
			if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
				continue
			}
			src, err := fs.ReadFile(fsys, path.Join(d, n))
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, n, src, parser.ImportsOnly)
			if err != nil {
				continue // the extractor reports it
			}
			for _, imp := range f.Imports {
				ip, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					continue
				}
				dir, ok := all[ip]
				if _, have := dirs[ip]; !ok || have || len(dirs) >= maxClosurePackages {
					continue
				}
				dirs[ip] = dir
				queue = append(queue, dir)
			}
		}
	}
	return nil
}

// packageDirs maps the import paths wanted (all, when none are) to their
// directories in the module, keeping those with library Go files.
// Directories named testdata, vendor, or starting with "." or "_" hold no
// packages, as for the go command.
func packageDirs(fsys fs.FS, modPath string, want []string) (map[string]string, error) {
	has := map[string]bool{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if b := d.Name(); p != "." && (b == "testdata" || b == "vendor" || strings.HasPrefix(b, ".") || strings.HasPrefix(b, "_")) {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			has[path.Dir(p)] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	importPath := func(dir string) string {
		if dir == "." {
			return modPath
		}
		return modPath + "/" + dir
	}
	if len(want) == 0 {
		for d := range has {
			out[importPath(d)] = d
		}
		return out, nil
	}
	for _, p := range want {
		var d string
		switch {
		case p == modPath:
			d = "."
		case strings.HasPrefix(p, modPath+"/"):
			d = strings.TrimPrefix(p, modPath+"/")
		default:
			continue
		}
		if has[d] {
			out[p] = d
		}
	}
	return out, nil
}
