package extract

import (
	"cmp"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Dependencies are shared nodes, like metrics: one node per ecosystem and
// package name in the synthetic file DependencyPath, created for every
// dependency a manifest declares or a lockfile pins. Manifests import
// them, lockfiles add the edges between them, and code importing a
// package outside the corpus imports the dependency that provides it.
// See docs/decisions/package-manifests.md.
const (
	DependencyPath = ".codeboard/dependencies"
	DependencyKind = "dependency"
	depPrefix      = "dep:"
	maxDepName     = 1024
	// maxDepManifests bounds the manifests listed in a node's attrs, to
	// stay under the attrs size limit.
	maxDepManifests = 64
	// maxDepAttrs keeps a node's attrs under the ingest limit (16 KiB).
	maxDepAttrs = 12 << 10
)

// Ecosystems, as they appear in dependency keys.
const (
	EcoGo    = "go"
	EcoCargo = "cargo"
	EcoMaven = "maven"
	EcoNuGet = "nuget"
	EcoNPM   = "npm"
	EcoPyPI  = "pypi"
)

// Dependency scopes recorded in attrs.scope. A normal dependency has
// none.
const (
	ScopeDev       = "dev"
	ScopeBuild     = "build"
	ScopeIndirect  = "indirect"
	ScopeManaged   = "managed"
	ScopeWorkspace = "workspace"
	// ScopeParent is a Maven <parent> outside the corpus: it manages
	// versions, like a BOM (scope "import"), and provides no code.
	ScopeParent = "parent"
)

// DependencyKey is the node key of a dependency.
func DependencyKey(ecosystem, name string) string { return depPrefix + ecosystem + ":" + name }

// DependencyName reports whether s can name a dependency.
func DependencyName(s string) bool {
	return s != "" && len(s) <= maxDepName && utf8.ValidString(s) &&
		!strings.ContainsFunc(s, func(r rune) bool { return r < 0x21 || r == 0x7f })
}

// Dependency is one fact about a dependency, carried by Ref.Dep.
type Dependency struct {
	Ecosystem, Name string
	// Manifest is the declaring manifest, or the lockfile.
	Manifest string
	// Version is the requirement the manifest declares.
	Version string
	// Scope is one of the Scope constants, a Maven scope, or "" for a
	// normal dependency.
	Scope string
	// Locked is a version a lockfile pins, with its Checksum when the
	// lockfile has one.
	Locked, Checksum string
	// Registry, with Locked, is "public" or "private" when the lockfile
	// says where the version comes from.
	Registry string
	// From, in a lockfile, is the dependency (same ecosystem) that
	// depends on this one.
	From string
}

// depInfo accumulates what refs say about one dependency.
type depInfo struct {
	eco, name   string
	declared    map[string]string
	scope       map[string]string
	direct      bool
	locked      map[string]bool
	checksums   map[string]string
	registries  map[string]bool
	manifestSet map[string]bool
}

// directScope reports whether a declaration in scope makes a direct
// dependency.
func directScope(s string) bool {
	return s != ScopeIndirect && s != ScopeManaged && s != ScopeWorkspace && s != "import" && s != ScopeParent
}

// dependencyLinks makes the dependency nodes refs declare and the edges
// to and between them. It runs before other refs resolve, so code refs
// (Ref.Dependency) find the nodes.
func (l *linker) dependencyLinks(refs []Ref) {
	infos := map[string]*depInfo{}
	canon := map[string]string{} // nuget lower-case id -> spelling
	// The spelling a lockfile resolved (the registry's) wins, then a
	// manifest's, then a lockfile's dependency list; the first by sort
	// within each.
	var spellings [3][]string
	for _, r := range refs {
		if d := r.Dep; d != nil && d.Ecosystem == EcoNuGet {
			tier := 1
			if d.Locked != "" {
				tier = 0
			}
			spellings[tier] = append(spellings[tier], d.Name)
			spellings[2] = append(spellings[2], d.From)
		}
	}
	for _, tier := range spellings {
		slices.Sort(tier)
		for _, s := range tier {
			if _, ok := canon[strings.ToLower(s)]; !ok && s != "" {
				canon[strings.ToLower(s)] = s
			}
		}
	}
	l.depCanon = canon
	name := func(eco, n string) string {
		if eco == EcoNuGet {
			if c, ok := canon[strings.ToLower(n)]; ok {
				return c
			}
		}
		return n
	}
	get := func(eco, n string) *depInfo {
		k := DependencyKey(eco, n)
		if infos[k] == nil {
			infos[k] = &depInfo{eco: eco, name: n, declared: map[string]string{}, scope: map[string]string{},
				locked: map[string]bool{}, checksums: map[string]string{}, registries: map[string]bool{}, manifestSet: map[string]bool{}}
		}
		return infos[k]
	}
	for _, r := range refs {
		d := r.Dep
		if d == nil || d.Ecosystem == "" || !DependencyName(d.Name) || d.From != "" && !DependencyName(d.From) {
			continue
		}
		n := name(d.Ecosystem, d.Name)
		in := get(d.Ecosystem, n)
		if d.From != "" {
			get(d.Ecosystem, name(d.Ecosystem, d.From))
		}
		if d.Locked != "" {
			in.locked[d.Locked] = true
			if d.Checksum != "" {
				in.checksums[d.Locked] = d.Checksum
			}
			if d.Registry != "" {
				in.registries[d.Registry] = true
			}
		}
		if r.Src != "" && r.Kind != "" && d.Manifest != "" {
			if _, ok := l.keyFile[r.Src]; !ok {
				continue
			}
			in.manifestSet[d.Manifest] = true
			if prev, ok := in.declared[d.Manifest]; !ok || prev == "" {
				in.declared[d.Manifest] = d.Version
			}
			if d.Scope != "" {
				if _, ok := in.scope[d.Manifest]; !ok {
					in.scope[d.Manifest] = d.Scope
				}
			}
			in.direct = in.direct || directScope(d.Scope)
		}
	}
	if len(infos) == 0 {
		return
	}
	df := codegraph.File{Path: DependencyPath}
	for _, k := range slices.Sorted(maps.Keys(infos)) {
		df.Nodes = append(df.Nodes, infos[k].node(k))
	}
	l.files = append(l.files, df)
	for _, n := range df.Nodes {
		l.keyFile[n.Key] = len(l.files) - 1
	}
	for _, r := range refs {
		d := r.Dep
		if d == nil || r.Kind == "" || d.Ecosystem == "" || !DependencyName(d.Name) {
			continue
		}
		dst := DependencyKey(d.Ecosystem, name(d.Ecosystem, d.Name))
		switch {
		case d.From != "":
			if !DependencyName(d.From) {
				continue
			}
			src := DependencyKey(d.Ecosystem, name(d.Ecosystem, d.From))
			l.edge(Ref{Src: src, Kind: r.Kind}, dst, codegraph.ProvenanceExtracted, linkCertain)
		case r.Src != "":
			if _, ok := l.keyFile[r.Src]; ok {
				l.edge(r, dst, codegraph.ProvenanceExtracted, linkCertain)
			}
		}
	}
}

func (in *depInfo) node(key string) codegraph.Node {
	var sig string
	if len(in.locked) > 0 {
		sig = in.name + " " + strings.Join(slices.Sorted(maps.Keys(in.locked)), ", ")
	}
	// Halve what is listed until the attrs fit the ingest limit: long
	// manifest paths or many versions could otherwise reject the ingest.
	limit := maxDepManifests
	for {
		attrs := in.attrs(limit)
		if b, err := json.Marshal(attrs); err == nil && len(b) <= maxDepAttrs || limit == 0 {
			if limit == 0 {
				attrs = map[string]any{"ecosystem": in.eco, "name": in.name, "direct": in.direct}
			}
			return codegraph.Node{Key: key, Kind: DependencyKind, Name: in.name, QualifiedName: in.name, Signature: sig, Attrs: attrs}
		}
		limit /= 2
	}
}

// attrs lists at most limit manifests and versions.
func (in *depInfo) attrs(limit int) map[string]any {
	attrs := map[string]any{"ecosystem": in.eco, "name": in.name, "direct": in.direct}
	manifests := slices.Sorted(maps.Keys(in.manifestSet))
	if len(manifests) > limit {
		attrs["declared_more"] = len(manifests) - limit
		manifests = manifests[:limit]
	}
	if len(manifests) > 0 {
		declared, scope := map[string]string{}, map[string]string{}
		for _, m := range manifests {
			declared[m] = in.declared[m]
			if s := in.scope[m]; s != "" {
				scope[m] = s
			}
		}
		attrs["declared"] = declared
		if len(scope) > 0 {
			attrs["scope"] = scope
		}
	}
	if len(in.locked) > 0 {
		locked := slices.Sorted(maps.Keys(in.locked))
		if len(locked) > limit {
			locked = locked[:limit]
		}
		attrs["locked"] = locked
		if len(in.checksums) > 0 {
			sums := map[string]string{}
			for _, v := range locked {
				if c := in.checksums[v]; c != "" {
					sums[v] = c
				}
			}
			attrs["checksums"] = sums
		}
		switch {
		case in.registries["private"]:
			attrs["registry"] = "private"
		case in.registries["public"]:
			attrs["registry"] = "public"
		}
	}
	return attrs
}

// dependency resolves a code ref to a declared dependency: the node of
// that name or, for Go, of the longest module path containing it.
func (l *linker) dependency(r Ref) {
	eco, name, ok := strings.Cut(r.Dependency, ":")
	if !ok || name == "" {
		return
	}
	if eco == EcoNuGet {
		if c, ok := l.depCanon[strings.ToLower(name)]; ok {
			name = c
		}
	}
	if eco == EcoJVM {
		l.jvmDependency(r, name)
		return
	}
	if eco == EcoDotNet {
		l.nugetDependency(r, name)
		return
	}
	for {
		k := DependencyKey(eco, name)
		if fi, ok := l.keyFile[k]; ok && l.files[fi].Path == DependencyPath {
			if r.Symbol != "" {
				l.external(r, eco, name, l.files[fi].Nodes, k)
				return
			}
			l.edge(r, k, codegraph.ProvenanceExtracted, linkCertain)
			return
		}
		i := strings.LastIndexByte(name, '/')
		if eco != EcoGo || i <= 0 {
			return
		}
		name = name[:i]
	}
}

// externalID identifies an external reference within a graph.
type externalID struct{ src, kind, eco, pkg, target, bound string }

// external records r, a use of r.Symbol in the package r.Dependency names,
// as an external reference on r.Src's file. module is the dependency
// providing the package, whose node (key, among nodes) gives the version.
// For Go the target key is the package's directory in the module, as the
// Go extractor keys it, then the symbol.
func (l *linker) external(r Ref, eco, module string, nodes []codegraph.Node, key string) {
	_, pkg, _ := strings.Cut(r.Dependency, ":")
	target := r.Symbol
	if eco == EcoGo {
		dir := strings.TrimPrefix(strings.TrimPrefix(pkg, module), "/")
		if dir == "" {
			dir = "."
		}
		target = dir + "::" + r.Symbol
	}
	fi := l.keyFile[r.Src]
	src := l.files[fi].Path
	var version string
	for _, n := range nodes {
		if n.Key == key {
			version = requiredVersion(n.Attrs, src)
			if eco != EcoGo {
				// A requirement ("1.0", "^4.17") is not a version: take the
				// version a lockfile pins that satisfies it. A Maven
				// version is one, when it is locked; unlocked (Gradle
				// without a lockfile), the version declared is the one to
				// fetch, though conflict resolution may raise it.
				req := version
				version = lockedVersion(n.Attrs, version, eco == EcoMaven || eco == EcoNuGet)
				if version == "" && (eco == EcoMaven || eco == EcoNuGet) && MavenExactVersion(req) {
					// NuGet restores the lowest version a plain one admits.
					version = req
				}
			}
			break
		}
	}
	if r.Bound != "" {
		if _, ok := l.keyFile[r.Bound]; !ok {
			return // the bound function has no node (invalid code)
		}
	}
	x := codegraph.ExternalRef{Src: r.Src, Kind: r.Kind, Ecosystem: eco, Package: module, Version: version, Target: target,
		Bound: r.Bound, Line: r.Line}
	id := externalID{r.Src, r.Kind, eco, module, target, r.Bound}
	if l.ext == nil {
		l.ext = map[externalID]int{}
	}
	if j, ok := l.ext[id]; ok {
		if prev := &l.files[fi].ExternalRefs[j]; r.Line > 0 && (prev.Line == 0 || r.Line < prev.Line) {
			prev.Line = r.Line
		}
		return
	}
	l.ext[id] = len(l.files[fi].ExternalRefs)
	l.files[fi].ExternalRefs = append(l.files[fi].ExternalRefs, x)
	if !slices.Contains(l.extTouched, fi) {
		l.extTouched = append(l.extTouched, fi)
	}
}

// requiredVersion is the version the manifest nearest src (the longest
// directory containing it) declares in a dependency node's attrs, or the
// only version declared when no manifest contains src.
func requiredVersion(attrs map[string]any, src string) string {
	declared, _ := attrs["declared"].(map[string]string)
	if m, ok := attrs["declared"].(map[string]any); ok { // decoded from JSON
		declared = map[string]string{}
		for k, v := range m {
			declared[k], _ = v.(string)
		}
	}
	best, bestLen := "", -1
	versions := map[string]bool{}
	for m, v := range declared {
		if v == "" {
			continue
		}
		versions[v] = true
		dir := path.Dir(m)
		if dir == "." {
			dir = ""
		}
		if (dir == "" || src == dir || strings.HasPrefix(src, dir+"/")) && len(dir) > bestLen {
			best, bestLen = v, len(dir)
		}
	}
	if bestLen < 0 && len(versions) == 1 {
		for v := range versions {
			return v
		}
	}
	return best
}

func compareExternalRefs(a, b codegraph.ExternalRef) int {
	return cmp.Or(strings.Compare(a.Src, b.Src), strings.Compare(a.Ecosystem, b.Ecosystem),
		strings.Compare(a.Package, b.Package), strings.Compare(a.Target, b.Target), strings.Compare(a.Kind, b.Kind),
		strings.Compare(a.Bound, b.Bound))
}

// lockedVersion is the locked version (attrs.locked) that the requirement
// req admits, by its leading numbers as Cargo's and npm's caret ranges
// read them (1.2 admits 1.x.y; 0.3 admits 0.3.y); the only locked version
// when there is one; else "". With exact, a locked version equal to req is
// it.
func lockedVersion(attrs map[string]any, req string, exact bool) string {
	var locked []string
	switch l := attrs["locked"].(type) {
	case []string:
		locked = l
	case []any:
		for _, v := range l {
			if s, ok := v.(string); ok {
				locked = append(locked, s)
			}
		}
	}
	if len(locked) == 1 {
		return locked[0]
	}
	if exact && slices.Contains(locked, req) {
		return req
	}
	want := leadingParts(req)
	if len(want) == 0 {
		return ""
	}
	n := 1
	if want[0] == "0" && len(want) > 1 {
		n = 2
	}
	var match []string
	for _, v := range locked {
		got := leadingParts(v)
		if len(got) >= n && slices.Equal(got[:n], want[:n]) {
			match = append(match, v)
		}
	}
	if len(match) == 1 {
		return match[0]
	}
	return ""
}

// leadingParts are the numeric components a version or requirement starts
// with, past an operator: "^1.2.3" is [1 2 3], ">=0.4" is [0 4].
func leadingParts(s string) []string {
	s = strings.TrimLeft(strings.TrimSpace(s), "^~=<>v ")
	var out []string
	for _, p := range strings.Split(s, ".") {
		end := 0
		for end < len(p) && p[end] >= '0' && p[end] <= '9' {
			end++
		}
		if end == 0 {
			break
		}
		out = append(out, p[:end])
		if end < len(p) {
			break
		}
	}
	return out
}
