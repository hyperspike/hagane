package manifest

import (
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// CargoDep is one dependency a Cargo.toml declares.
type CargoDep struct {
	// Key is the name it is declared under, which code uses (with - as
	// _); Package is the crate's registry name (Key unless renamed).
	Key, Package string
	Version      string
	// Path is a path dependency's directory, relative to the manifest.
	Path      string
	Git       bool
	Workspace bool // `workspace = true`
	// Scope is "", extract.ScopeDev, extract.ScopeBuild or, for
	// [workspace.dependencies], extract.ScopeWorkspace.
	Scope string
	Line  int
}

// Cargo is what a Cargo.toml declares.
type Cargo struct {
	Name                string
	PackageLine         int
	Deps                []CargoDep
	IsWorkspace         bool
	Members, Exclude    []string
	MembersLine         int
	WorkspaceDeps       []CargoDep
	workspaceDepByKey   map[string]int
	declaredByTableName map[string]int
}

var depTables = map[string]string{"dependencies": "", "dev-dependencies": extract.ScopeDev,
	"dev_dependencies": extract.ScopeDev, "build-dependencies": extract.ScopeBuild, "build_dependencies": extract.ScopeBuild}

// ParseCargo reads a Cargo.toml.
func ParseCargo(b []byte) *Cargo {
	c := &Cargo{workspaceDepByKey: map[string]int{}, declaredByTableName: map[string]int{}}
	for _, e := range parseTOML(b) {
		p := e.path
		switch {
		case len(p) == 1 && p[0] == "package" && e.table:
			if c.PackageLine == 0 {
				c.PackageLine = e.line
			}
			continue
		case len(p) == 2 && p[0] == "package" && p[1] == "name" && !e.table && !e.isArr:
			c.Name = e.str
			if c.PackageLine == 0 {
				c.PackageLine = e.line
			}
			continue
		case len(p) >= 1 && p[0] == "workspace":
			c.IsWorkspace = true
			if len(p) == 2 && p[1] == "members" && e.isArr {
				c.Members, c.MembersLine = e.arr, e.line
			}
			if len(p) == 2 && p[1] == "exclude" && e.isArr {
				c.Exclude = e.arr
			}
		}
		scope, table, rest, ok := depPath(p)
		if !ok || len(rest) == 0 {
			continue
		}
		ws := scope == extract.ScopeWorkspace
		id := table + "\x00" + rest[0]
		var d *CargoDep
		if ws {
			i, seen := c.workspaceDepByKey[rest[0]]
			if !seen {
				i = len(c.WorkspaceDeps)
				c.workspaceDepByKey[rest[0]] = i
				c.WorkspaceDeps = append(c.WorkspaceDeps, CargoDep{Key: rest[0], Package: rest[0], Scope: scope, Line: e.line})
			}
			d = &c.WorkspaceDeps[i]
		} else {
			i, seen := c.declaredByTableName[id]
			if !seen {
				i = len(c.Deps)
				c.declaredByTableName[id] = i
				c.Deps = append(c.Deps, CargoDep{Key: rest[0], Package: rest[0], Scope: scope, Line: e.line})
			}
			d = &c.Deps[i]
		}
		switch {
		case len(rest) == 1 && !e.table && !e.isArr:
			d.Version = e.str
		case len(rest) == 2 && !e.isArr:
			switch rest[1] {
			case "version":
				d.Version = e.str
			case "package":
				d.Package = e.str
			case "path":
				d.Path = e.str
			case "git":
				d.Git = true
			case "workspace":
				d.Workspace = e.str == "true"
			}
		}
	}
	return c
}

// depPath splits a key path into a dependency table and the rest:
// [dependencies], [dev-dependencies], [build-dependencies], the same
// under [target.<cfg>], and [workspace.dependencies].
func depPath(p []string) (scope, table string, rest []string, ok bool) {
	switch {
	case len(p) >= 1:
		if s, isDep := depTables[p[0]]; isDep {
			return s, p[0], p[1:], true
		}
		if len(p) >= 3 && p[0] == "target" {
			if s, isDep := depTables[p[2]]; isDep {
				return s, strings.Join(p[:3], "\x00"), p[3:], true
			}
		}
		if len(p) >= 2 && p[0] == "workspace" && p[1] == "dependencies" {
			return extract.ScopeWorkspace, "workspace", p[2:], true
		}
	}
	return "", "", nil, false
}

// workspaceDep is the [workspace.dependencies] entry named key.
func (c *Cargo) workspaceDep(key string) (CargoDep, bool) {
	if i, ok := c.workspaceDepByKey[key]; ok {
		return c.WorkspaceDeps[i], true
	}
	return CargoDep{}, false
}

// cargoCorpus is every Cargo.toml in the corpus, by directory.
type cargoCorpus struct {
	byDir map[string]*Cargo
	paths map[string]string // dir -> manifest path
	dirs  []string
}

func readCargo(fsys fs.FS, manifests []string) *cargoCorpus {
	cc := &cargoCorpus{byDir: map[string]*Cargo{}, paths: map[string]string{}}
	for _, m := range manifests {
		b, err := fs.ReadFile(fsys, m)
		if err != nil {
			continue
		}
		d := path.Dir(m)
		cc.byDir[d] = ParseCargo(b)
		cc.paths[d] = m
		cc.dirs = append(cc.dirs, d)
	}
	slices.Sort(cc.dirs)
	return cc
}

// root is the workspace root manifest's directory for the manifest in
// dir: the nearest directory at or above it whose manifest has
// [workspace].
func (cc *cargoCorpus) root(dir string) (string, bool) {
	for d := dir; ; d = path.Dir(d) {
		if c := cc.byDir[d]; c != nil && c.IsWorkspace {
			return d, true
		}
		if d == "." || d == "/" {
			return "", false
		}
	}
}

// resolved is a dependency with `workspace = true` filled in from the
// workspace root, and its path made relative to the repository.
func (cc *cargoCorpus) resolved(dir string, d CargoDep) CargoDep {
	if d.Path != "" {
		d.Path = path.Join(dir, d.Path)
	}
	if !d.Workspace {
		return d
	}
	rd, ok := cc.root(dir)
	if !ok {
		return d
	}
	w, ok := cc.byDir[rd].workspaceDep(d.Key)
	if !ok {
		return d
	}
	d.Package, d.Version, d.Git = w.Package, w.Version, w.Git
	if w.Path != "" {
		d.Path = path.Join(rd, w.Path)
	}
	return d
}

// members are a workspace's member directories in the corpus.
func (cc *cargoCorpus) members(dir string) []string {
	c := cc.byDir[dir]
	var out []string
	for _, d := range cc.dirs {
		if d == dir {
			continue
		}
		rel := d
		if dir != "." {
			r, ok := strings.CutPrefix(d, dir+"/")
			if !ok {
				continue
			}
			rel = r
		}
		match := func(pats []string) bool {
			return slices.ContainsFunc(pats, func(p string) bool {
				p = strings.TrimSuffix(strings.TrimPrefix(path.Clean(p), "./"), "/")
				ok, _ := path.Match(p, rel)
				return ok
			})
		}
		if match(c.Members) && !match(c.Exclude) {
			out = append(out, d)
		}
	}
	return out
}

// CargoCrates maps each Cargo manifest's directory to the crates its
// code may name, by the identifier code uses (the declared key with -
// as _), to their registry names. Path dependencies are left out: they
// are corpus crates.
func CargoCrates(fsys fs.FS, manifests []string) map[string]map[string]string {
	cc := readCargo(fsys, manifests)
	out := map[string]map[string]string{}
	for dir, c := range cc.byDir {
		m := map[string]string{}
		for _, d := range c.Deps {
			d = cc.resolved(dir, d)
			if d.Path != "" || !extract.DependencyName(d.Package) {
				continue
			}
			m[strings.ReplaceAll(d.Key, "-", "_")] = d.Package
		}
		if len(m) > 0 {
			out[dir] = m
		}
	}
	return out
}

// lockPackage is one [[package]] of a Cargo.lock.
type lockPackage struct {
	name, version, source, checksum string
	deps                            []string
}

func parseCargoLock(b []byte) []lockPackage {
	var out []lockPackage
	idx := map[string]int{}
	sums := map[string]string{} // v1 [metadata]: "name version (source)" -> checksum
	for _, e := range parseTOML(b) {
		p := e.path
		if len(p) == 2 && p[0] == "metadata" {
			if k, ok := strings.CutPrefix(p[1], "checksum "); ok {
				sums[k] = e.str
			}
			continue
		}
		if len(p) < 2 || p[0] != "package" || !strings.HasPrefix(p[1], "#") {
			continue
		}
		i, ok := idx[p[1]]
		if !ok {
			i = len(out)
			idx[p[1]] = i
			out = append(out, lockPackage{})
		}
		if len(p) != 3 {
			continue
		}
		switch pk := &out[i]; p[2] {
		case "name":
			pk.name = e.str
		case "version":
			pk.version = e.str
		case "source":
			pk.source = e.str
		case "checksum":
			pk.checksum = e.str
		case "dependencies":
			pk.deps = e.arr
		}
	}
	for i := range out {
		if pk := &out[i]; pk.checksum == "" && pk.source != "" {
			pk.checksum = sums[pk.name+" "+pk.version+" ("+pk.source+")"]
		}
	}
	return out
}

// cratesIO reports whether a Cargo.lock source is the crates.io index.
func cratesIO(source string) bool {
	return source == "registry+https://github.com/rust-lang/crates.io-index" || source == "sparse+https://index.crates.io/"
}
