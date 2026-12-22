// Package manifest extracts package manifests and lockfiles: go.mod,
// go.work and go.sum; Cargo.toml and Cargo.lock; Gradle builds, version
// catalogs (gradle.go) and lockfiles (gradlelock.go); pnpm and Yarn
// lockfiles (npmlocks.go); NuGet's
// packages.lock.json. Each manifest gets a node for the module or
// package it declares, which imports the dependencies it declares
// (extract.Ref.Dep); lockfiles add the pinned versions, checksums and
// the edges between dependencies. Maven and MSBuild manifests are XML,
// read by internal/extract/xmldoc. See
// docs/decisions/package-manifests.md.
package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Extractor is the manifest extractor.
type Extractor struct{}

// Name implements extract.Extractor.
func (Extractor) Name() string { return "manifest" }

// Extract implements extract.Extractor.
func (x Extractor) Extract(ctx context.Context, opts extract.Options) ([]codegraph.File, []string, error) {
	files, _, w, err := x.ExtractRefs(ctx, opts)
	return files, w, err
}

// maxFile bounds the manifests and lockfiles read.
const maxFile = 16 << 20

var names = map[string]bool{"go.mod": true, "go.work": true, "go.sum": true, "Cargo.toml": true, "Cargo.lock": true,
	"packages.lock.json": true, "package-lock.json": true, "pnpm-lock.yaml": true, "yarn.lock": true, "pyproject.toml": true, "uv.lock": true, "poetry.lock": true}

type state struct {
	fsys     fs.FS
	files    []codegraph.File
	refs     []extract.Ref
	warnings []string
}

// ExtractRefs implements extract.Linker.
func (Extractor) ExtractRefs(ctx context.Context, opts extract.Options) ([]codegraph.File, []extract.Ref, []string, error) {
	fsys := extract.FSOf(opts)
	byName := map[string][]string{}
	var gradleScripts, gradleCatalogs, gradleLocks []string
	if err := extract.WalkFiles(fsys, opts, func(name string) bool {
		return names[name] || isRequirements(name) || isGradle(name) || strings.HasSuffix(name, ".versions.toml") ||
			strings.HasSuffix(name, ".lockfile")
	}, func(rel string) error {
		st, err := fs.Stat(fsys, rel)
		if err != nil || st.Size() > maxFile {
			return nil
		}
		switch base := path.Base(rel); {
		case isGradle(base):
			gradleScripts = append(gradleScripts, rel)
		case strings.HasSuffix(base, ".lockfile"):
			if isGradleLock(rel) {
				gradleLocks = append(gradleLocks, rel)
			}
		case strings.HasSuffix(base, ".versions.toml"):
			if gradleCatalogFile.MatchString(rel) {
				gradleCatalogs = append(gradleCatalogs, rel)
			}
		default:
			byName[base] = append(byName[base], rel)
		}
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	s := &state{fsys: fsys}
	s.goModules(byName["go.mod"], byName["go.sum"], byName["go.work"])
	s.cargo(byName["Cargo.toml"], byName["Cargo.lock"])
	for _, p := range byName["packages.lock.json"] {
		s.nugetLock(p)
	}
	for _, p := range byName["package-lock.json"] {
		s.npmLock(p)
	}
	for _, p := range byName["pnpm-lock.yaml"] {
		s.pnpmLock(p)
	}
	for _, p := range byName["yarn.lock"] {
		s.yarnLock(p)
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		if isRequirements(name) {
			for _, p := range byName[name] {
				s.requirements(p)
			}
		}
	}
	for _, p := range byName["pyproject.toml"] {
		s.pyproject(p)
	}
	for _, p := range append(slices.Clone(byName["uv.lock"]), byName["poetry.lock"]...) {
		s.pythonLock(p)
	}
	s.gradle(gradleScripts, gradleCatalogs)
	for _, p := range gradleLocks {
		s.gradleLock(p)
	}
	slices.SortFunc(s.files, func(a, b codegraph.File) int { return strings.Compare(a.Path, b.Path) })
	for i := range s.files {
		sortFile(&s.files[i])
	}
	return s.files, s.refs, s.warnings, nil
}

func sortFile(f *codegraph.File) {
	slices.SortFunc(f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(f.Edges, func(a, b codegraph.Edge) int {
		if x := strings.Compare(a.Src, b.Src); x != 0 {
			return x
		}
		if x := strings.Compare(a.Dst, b.Dst); x != 0 {
			return x
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	f.Edges = slices.CompactFunc(f.Edges, func(a, b codegraph.Edge) bool {
		return a.Src == b.Src && a.Dst == b.Dst && a.Kind == b.Kind
	})
}

func lineCount(b []byte) int {
	n := bytes.Count(b, []byte("\n"))
	if len(b) > 0 && b[len(b)-1] != '\n' {
		n++
	}
	return max(n, 1)
}

// manifestAttrs marks the node a manifest declares, which graph_hubs
// lists only with files.
func manifestAttrs() map[string]any { return map[string]any{"manifest": true} }

func fileNode(rel string, b []byte) codegraph.Node {
	return codegraph.Node{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: lineCount(b)}
}

func edge(src, dst, kind string, line int) codegraph.Edge {
	return codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: max(line, 0)}
}

func (s *state) declare(src string, line int, d extract.Dependency) {
	if !extract.DependencyName(d.Name) {
		return
	}
	s.refs = append(s.refs, extract.Ref{Src: src, Kind: "imports", Line: line, Dep: &d})
}

// locked records a pinned version, and with from an edge from the
// dependency that depends on it.
func (s *state) locked(d extract.Dependency) {
	if !extract.DependencyName(d.Name) {
		return
	}
	r := extract.Ref{Dep: &d}
	if d.From != "" {
		r.Kind = "imports"
	}
	s.refs = append(s.refs, r)
}

// localPath reports a replace or use target that is a directory, joined
// to dir; ok is false for module paths and paths leaving the repository.
func localPath(dir, p string) (string, bool) {
	if !strings.HasPrefix(p, "./") && !strings.HasPrefix(p, "../") && p != "." && p != ".." {
		return "", false
	}
	t := path.Join(dir, p)
	if t == ".." || strings.HasPrefix(t, "../") {
		return "", false
	}
	return t, true
}

type goMod struct {
	rel, dir string
	src      []byte
	f        *modfile.File
}

// goModules reads go.mod files with go.sum checksums, and go.work.
func (s *state) goModules(mods, sums, works []string) {
	var all []goMod
	byDir := map[string]*goMod{}
	byPath := map[string]*goMod{}
	for _, rel := range mods {
		b, err := fs.ReadFile(s.fsys, rel)
		if err != nil {
			continue
		}
		f, err := modfile.ParseLax(rel, b, nil)
		if err != nil || f.Module == nil || f.Module.Mod.Path == "" {
			s.warnings = append(s.warnings, rel+": unparsable go.mod")
			continue
		}
		all = append(all, goMod{rel: rel, dir: path.Dir(rel), src: b, f: f})
	}
	for i := range all {
		m := &all[i]
		byDir[m.dir] = m
		if _, dup := byPath[m.f.Module.Mod.Path]; !dup {
			byPath[m.f.Module.Mod.Path] = m
		}
	}
	key := func(m *goMod) string { return m.rel + "::" + m.f.Module.Mod.Path }
	checksums := map[string]map[string]string{} // dir -> "path version" -> h1
	for _, rel := range sums {
		if b, err := fs.ReadFile(s.fsys, rel); err == nil {
			checksums[path.Dir(rel)] = parseGoSum(b)
		}
	}
	for i := range all {
		m := &all[i]
		mk := key(m)
		mp := m.f.Module.Mod.Path
		out := codegraph.File{Path: m.rel, Language: "gomod", Nodes: []codegraph.Node{fileNode(m.rel, m.src),
			{Key: mk, Kind: "module", Name: mp, QualifiedName: mp, StartLine: lineOf(m.f.Module.Syntax), EndLine: lineOf(m.f.Module.Syntax),
				Attrs: manifestAttrs()}}}
		out.Edges = append(out.Edges, edge(m.rel, mk, "contains", lineOf(m.f.Module.Syntax)))
		replaced := map[string]*modfile.Replace{}
		for _, r := range m.f.Replace {
			if r.Old.Version == "" || replaced[r.Old.Path] == nil {
				replaced[r.Old.Path] = r
			}
		}
		for _, r := range m.f.Require {
			p, v, line := r.Mod.Path, r.Mod.Version, lineOf(r.Syntax)
			if rp := replaced[p]; rp != nil && (rp.Old.Version == "" || rp.Old.Version == v) {
				if dir, ok := localPath(m.dir, rp.New.Path); ok {
					if t := byDir[dir]; t != nil {
						out.Edges = append(out.Edges, edge(mk, key(t), "imports", line))
					}
					continue
				}
				if rp.New.Path == p {
					v = rp.New.Version
				} else {
					v = "" // a fork: its version is another module's
				}
			}
			if t := byPath[p]; t != nil && t != m {
				out.Edges = append(out.Edges, edge(mk, key(t), "imports", line))
				continue
			}
			d := extract.Dependency{Ecosystem: extract.EcoGo, Name: p, Manifest: m.rel, Version: r.Mod.Version, Locked: v}
			if v != "" {
				d.Checksum = checksums[m.dir][p+" "+v]
			}
			if r.Indirect {
				d.Scope = extract.ScopeIndirect
			}
			s.declare(mk, line, d)
		}
		s.files = append(s.files, out)
	}
	for _, rel := range works {
		b, err := fs.ReadFile(s.fsys, rel)
		if err != nil {
			continue
		}
		w, err := modfile.ParseWork(rel, b, nil)
		if err != nil {
			s.warnings = append(s.warnings, rel+": unparsable go.work")
			continue
		}
		out := codegraph.File{Path: rel, Language: "gowork", Nodes: []codegraph.Node{fileNode(rel, b)}}
		for _, u := range w.Use {
			if dir, ok := localPath(path.Dir(rel), u.Path); ok || u.Path == "." {
				if u.Path == "." {
					dir = path.Dir(rel)
				}
				if t := byDir[dir]; t != nil {
					out.Edges = append(out.Edges, edge(rel, key(t), "imports", lineOf(u.Syntax)))
				}
			}
		}
		s.files = append(s.files, out)
	}
}

func lineOf(l *modfile.Line) int {
	if l == nil {
		return 0
	}
	return l.Start.Line
}

// parseGoSum maps "path version" to the module zip's h1: hash, leaving
// out the /go.mod lines.
func parseGoSum(b []byte) map[string]string {
	out := map[string]string{}
	for _, ln := range strings.Split(string(b), "\n") {
		f := strings.Fields(ln)
		if len(f) != 3 || strings.HasSuffix(f[1], "/go.mod") {
			continue
		}
		out[f[0]+" "+f[1]] = f[2]
	}
	return out
}

// cargo reads Cargo.toml manifests and Cargo.lock files.
func (s *state) cargo(manifests, locks []string) {
	cc := readCargo(s.fsys, manifests)
	pkgKey := func(dir string) string {
		c := cc.byDir[dir]
		if c == nil {
			return ""
		}
		if c.Name != "" && extract.DependencyName(c.Name) {
			return cc.paths[dir] + "::" + c.Name
		}
		return cc.paths[dir]
	}
	for _, dir := range cc.dirs {
		c, rel := cc.byDir[dir], cc.paths[dir]
		b, _ := fs.ReadFile(s.fsys, rel)
		out := codegraph.File{Path: rel, Language: "toml", Nodes: []codegraph.Node{fileNode(rel, b)}}
		src := pkgKey(dir)
		if src != rel {
			out.Nodes = append(out.Nodes, codegraph.Node{Key: src, Kind: "package", Name: c.Name, QualifiedName: c.Name,
				StartLine: c.PackageLine, EndLine: c.PackageLine, Attrs: manifestAttrs()})
			out.Edges = append(out.Edges, edge(rel, src, "contains", c.PackageLine))
		}
		for _, d := range c.Deps {
			d = cc.resolved(dir, d)
			if d.Path != "" {
				if k := pkgKey(d.Path); k != "" {
					out.Edges = append(out.Edges, edge(src, k, "imports", d.Line))
				}
				continue
			}
			s.declare(src, d.Line, extract.Dependency{Ecosystem: extract.EcoCargo, Name: d.Package, Manifest: rel,
				Version: d.Version, Scope: d.Scope})
		}
		if c.IsWorkspace {
			for _, m := range cc.members(dir) {
				out.Edges = append(out.Edges, edge(rel, pkgKey(m), "imports", c.MembersLine))
			}
			for _, d := range c.WorkspaceDeps {
				if d.Path != "" {
					continue
				}
				s.declare(rel, d.Line, extract.Dependency{Ecosystem: extract.EcoCargo, Name: d.Package, Manifest: rel,
					Version: d.Version, Scope: extract.ScopeWorkspace})
			}
		}
		s.files = append(s.files, out)
	}
	for _, rel := range locks {
		b, err := fs.ReadFile(s.fsys, rel)
		if err != nil {
			continue
		}
		pkgs := parseCargoLock(b)
		external := map[string]bool{} // name and "name version" of registry and git packages
		local := map[string]bool{}    // the same, of workspace and path packages
		for _, p := range pkgs {
			set := local
			if p.source != "" {
				set = external
			}
			set[p.name], set[p.name+" "+p.version] = true, true
		}
		for _, p := range pkgs {
			if p.source == "" || p.name == "" {
				continue
			}
			reg := "private"
			if cratesIO(p.source) {
				reg = "public"
			}
			s.locked(extract.Dependency{Ecosystem: extract.EcoCargo, Name: p.name, Manifest: rel, Locked: p.version,
				Checksum: p.checksum, Registry: reg})
			for _, d := range p.deps {
				f := strings.Fields(d)
				if len(f) == 0 {
					continue
				}
				id := f[0]
				if len(f) > 1 {
					id = f[0] + " " + f[1]
				}
				if external[id] && (len(f) != 1 || !local[id]) {
					s.locked(extract.Dependency{Ecosystem: extract.EcoCargo, Name: f[0], Manifest: rel, From: p.name})
				}
			}
		}
	}
}

// nugetLock reads a NuGet packages.lock.json: resolved versions,
// content hashes and each package's dependencies, over every target
// framework.
func (s *state) nugetLock(rel string) {
	b, err := fs.ReadFile(s.fsys, rel)
	if err != nil {
		return
	}
	var lock struct {
		Dependencies map[string]map[string]struct {
			Type         string            `json:"type"`
			Resolved     string            `json:"resolved"`
			ContentHash  string            `json:"contentHash"`
			Dependencies map[string]string `json:"dependencies"`
		} `json:"dependencies"`
	}
	if json.Unmarshal(b, &lock) != nil {
		s.warnings = append(s.warnings, rel+": unparsable packages.lock.json")
		return
	}
	projects := map[string]bool{}
	for _, pkgs := range lock.Dependencies {
		for name, p := range pkgs {
			if strings.EqualFold(p.Type, "Project") {
				projects[strings.ToLower(name)] = true
			}
		}
	}
	for _, tfm := range slices.Sorted(maps.Keys(lock.Dependencies)) {
		pkgs := lock.Dependencies[tfm]
		for _, name := range slices.Sorted(maps.Keys(pkgs)) {
			p := pkgs[name]
			if projects[strings.ToLower(name)] {
				continue
			}
			s.locked(extract.Dependency{Ecosystem: extract.EcoNuGet, Name: name, Manifest: rel, Locked: p.Resolved, Checksum: p.ContentHash})
			for _, dn := range slices.Sorted(maps.Keys(p.Dependencies)) {
				if !projects[strings.ToLower(dn)] {
					s.locked(extract.Dependency{Ecosystem: extract.EcoNuGet, Name: dn, Manifest: rel, From: name})
				}
			}
		}
	}
}

// npmLock reads an npm package-lock.json: each installed package's
// version, integrity hash and dependencies. lockfileVersion 2 and 3 list
// them under "packages" by install path; version 1 nests them under
// "dependencies". The manifest beside it declares them (jsondoc).
func (s *state) npmLock(rel string) {
	b, err := fs.ReadFile(s.fsys, rel)
	if err != nil {
		return
	}
	type entry struct {
		Name         string            `json:"name"`
		Version      string            `json:"version"`
		Resolved     string            `json:"resolved"`
		Integrity    string            `json:"integrity"`
		Link         bool              `json:"link"`
		Dependencies map[string]string `json:"dependencies"`
	}
	var lock struct {
		Packages map[string]entry `json:"packages"`
		Deps     json.RawMessage  `json:"dependencies"`
	}
	if json.Unmarshal(b, &lock) != nil {
		s.warnings = append(s.warnings, rel+": unparsable package-lock.json")
		return
	}
	manifest := path.Join(path.Dir(rel), "package.json")
	add := func(name string, e entry) {
		if e.Link || e.Version == "" || strings.HasPrefix(e.Resolved, "file:") {
			return
		}
		reg := "private"
		if strings.HasPrefix(e.Resolved, "https://registry.npmjs.org/") {
			reg = "public"
		}
		s.locked(extract.Dependency{Ecosystem: extract.EcoNPM, Name: name, Manifest: manifest, Locked: e.Version,
			Checksum: e.Integrity, Registry: reg})
		for _, dn := range slices.Sorted(maps.Keys(e.Dependencies)) {
			s.locked(extract.Dependency{Ecosystem: extract.EcoNPM, Name: dn, Manifest: manifest, From: name})
		}
	}
	if len(lock.Packages) > 0 {
		for _, p := range slices.Sorted(maps.Keys(lock.Packages)) {
			i := strings.LastIndex(p, "node_modules/")
			if i < 0 {
				continue // the root package or a workspace
			}
			e := lock.Packages[p]
			name := p[i+len("node_modules/"):]
			if e.Name != "" {
				name = e.Name // an alias: npm:real@version
			}
			add(name, e)
		}
		return
	}
	// lockfileVersion 1.
	type v1 struct {
		Version      string            `json:"version"`
		Resolved     string            `json:"resolved"`
		Integrity    string            `json:"integrity"`
		Requires     map[string]string `json:"requires"`
		Dependencies map[string]v1     `json:"dependencies"`
	}
	var walk func(map[string]v1)
	walk = func(deps map[string]v1) {
		for _, name := range slices.Sorted(maps.Keys(deps)) {
			d := deps[name]
			add(name, entry{Version: d.Version, Resolved: d.Resolved, Integrity: d.Integrity, Dependencies: d.Requires})
			walk(d.Dependencies)
		}
	}
	var top map[string]v1
	if json.Unmarshal(lock.Deps, &top) == nil {
		walk(top)
	}
}
