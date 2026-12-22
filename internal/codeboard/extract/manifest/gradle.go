package manifest

// Gradle builds, in the Kotlin DSL (settings.gradle.kts, build.gradle.kts)
// and Groovy's (settings.gradle, build.gradle), read by the same rules
// over the text with comments blanked, so neither language is parsed
// (docs/decisions/package-manifests.md, "Gradle"):
//
//   - settings: include(":app", ":core:util") (or include ':app') declares
//     projects, in directories that follow their paths unless
//     project(":x").projectDir = file("dir") moves them;
//     rootProject.name names the root. The settings file imports each
//     project.
//   - Each project is a `project` node keyed <build file>::<path>
//     (app/build.gradle.kts:::app), in its build file, or in the settings
//     file when it has none. A build file no settings file covers is a
//     single-project build, path ":".
//   - Dependencies: a configuration (implementation, api, compileOnly,
//     testImplementation, kapt, ...) of project(":core") imports that
//     project; of "group:name:version", of a version catalog accessor
//     (libs.okio, libs.bundles.x) or of kotlin("stdlib") imports the Maven
//     dependency. platform(...) is a BOM (scope import).
//   - gradle/*.versions.toml: [libraries] entries, with versions inline
//     or by version.ref, are managed dependencies of the catalog file.
//
// Scopes: test for test and androidTest configurations, provided for
// compileOnly and annotation processors, runtime for runtimeOnly, build
// for buildscript classpath.

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

var (
	gradleInclude     = regexp.MustCompile(`(?m)^\s*include\s*\(?((?:\s*["'][^"'\n]+["']\s*,?)+)\s*\)?`)
	gradleQuoted      = regexp.MustCompile(`["']([^"'\n]+)["']`)
	gradleProjectDir  = regexp.MustCompile(`project\(\s*["'](:[^"'\n]*)["']\s*\)\.projectDir\s*=\s*(?:file|File)\(\s*["']([^"'\n]+)["']\s*\)`)
	gradleRootName    = regexp.MustCompile(`rootProject\.name\s*=\s*["']([^"'\n]+)["']`)
	gradleConfigCall  = regexp.MustCompile(`(?m)\b([a-z][A-Za-z]*)\s*\(?\s*(platform\s*\(\s*|enforcedPlatform\s*\(\s*|testFixtures\s*\(\s*)?(project\s*\(\s*(?:path\s*[:=]\s*)?["'](:[^"'\n]*)["']|["']([^"'\s:$]+):([^"'\s:$]+)(?::([^"'\s@]+))?(?:@\w+)?["']|libs\.([\w.]+)|kotlin\s*\(\s*["']([\w.-]+)["'](?:\s*,\s*["']([^"'\n]+)["'])?\s*\)|projects\.([\w.]+))`)
	gradleConfigs     = map[string]string{}
	gradleCatalogFile = regexp.MustCompile(`(^|/)gradle/[^/]+\.versions\.toml$`)
)

func init() {
	for _, c := range strings.Fields(`implementation api compile compileOnly compileOnlyApi runtimeOnly runtime
		annotationProcessor kapt ksp testImplementation testCompile testCompileOnly testRuntimeOnly testAnnotationProcessor
		kaptTest kspTest androidTestImplementation androidTestCompileOnly androidTestRuntimeOnly debugImplementation
		releaseImplementation debugApi releaseApi testFixturesImplementation testFixturesApi classpath
		integrationTestImplementation lintChecks coreLibraryDesugaring detektPlugins`) {
		scope := ""
		switch {
		case strings.HasPrefix(c, "test") || strings.HasPrefix(c, "androidTest") || strings.HasPrefix(c, "kaptTest") ||
			strings.HasPrefix(c, "kspTest") || strings.HasPrefix(c, "integrationTest"):
			scope = "test"
		case c == "compileOnly" || c == "compileOnlyApi" || c == "annotationProcessor" || c == "kapt" || c == "ksp" ||
			c == "lintChecks" || c == "detektPlugins":
			scope = "provided"
		case c == "runtimeOnly" || c == "runtime":
			scope = "runtime"
		case c == "classpath":
			scope = extract.ScopeBuild
		}
		gradleConfigs[c] = scope
	}
}

// isGradle reports whether a file name is a Gradle settings or build
// script.
func isGradle(name string) bool {
	switch name {
	case "settings.gradle", "settings.gradle.kts", "build.gradle", "build.gradle.kts":
		return true
	}
	return false
}

// gradleLanguage is a script's language: the Kotlin extractor parses .kts
// files too, and the two files merge.
func gradleLanguage(rel string) string {
	if strings.HasSuffix(rel, ".kts") {
		return "kotlin"
	}
	return "groovy"
}

// blankComments replaces // and /* */ comments with spaces, keeping
// offsets and newlines, and leaving strings alone.
func blankComments(s string) string {
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '"' || b[i] == '\'':
			q := b[i]
			for i++; i < len(b) && b[i] != q && b[i] != '\n'; i++ {
				if b[i] == '\\' {
					i++
				}
			}
		case b[i] == '/' && i+1 < len(b) && b[i+1] == '/':
			for ; i < len(b) && b[i] != '\n'; i++ {
				b[i] = ' '
			}
		case b[i] == '/' && i+1 < len(b) && b[i+1] == '*':
			for ; i < len(b) && (b[i] != '*' || i+1 >= len(b) || b[i+1] != '/'); i++ {
				if b[i] != '\n' {
					b[i] = ' '
				}
			}
			if i+1 < len(b) {
				b[i], b[i+1] = ' ', ' '
				i++
			}
		}
	}
	return string(b)
}

// lineAt is the 1-based line of offset i.
func lineAt(s string, i int) int { return strings.Count(s[:i], "\n") + 1 }

type gradleProject struct {
	path, dir, name string
	key, file       string // node key and the file holding it
	line            int
}

// catalogLib is a version catalog library: Maven coordinates and version.
type catalogLib struct{ name, version string }

func (s *state) gradle(scripts, catalogs []string) {
	if len(scripts) == 0 && len(catalogs) == 0 {
		return
	}
	text := map[string]string{}
	for _, rel := range scripts {
		if b, err := fs.ReadFile(s.fsys, rel); err == nil {
			text[rel] = blankComments(string(b))
		}
	}
	builds := map[string]string{} // directory -> build script
	var settings []string
	for _, rel := range scripts {
		if _, ok := text[rel]; !ok {
			continue
		}
		dir := path.Dir(rel)
		switch path.Base(rel) {
		case "settings.gradle", "settings.gradle.kts":
			settings = append(settings, rel)
		default:
			if prev, ok := builds[dir]; !ok || strings.HasSuffix(prev, ".gradle") {
				builds[dir] = rel // build.gradle.kts over build.gradle
			}
		}
	}
	// Projects, by settings file; a build script belongs to the project
	// whose directory it is in.
	var projects []*gradleProject
	byDir := map[string]*gradleProject{}
	bySettings := map[string]map[string]*gradleProject{}
	settingsOf := map[*gradleProject]string{}
	add := func(set, p, dir, name string, line int) *gradleProject {
		if _, dup := byDir[dir]; dup {
			return nil
		}
		g := &gradleProject{path: p, dir: dir, name: name, line: line}
		if b, ok := builds[dir]; ok {
			g.file, g.line = b, 1
		} else if set != "" {
			g.file = set
		} else {
			return nil
		}
		g.key = g.file + "::" + p
		projects = append(projects, g)
		byDir[dir] = g
		if set != "" {
			if bySettings[set] == nil {
				bySettings[set] = map[string]*gradleProject{}
			}
			bySettings[set][p] = g
			settingsOf[g] = set
		}
		return g
	}
	slices.Sort(settings)
	includeLines := map[*gradleProject]int{}
	for _, set := range settings {
		t := text[set]
		root := path.Dir(set)
		name := path.Base(root)
		if root == "." {
			name = ""
		}
		if m := gradleRootName.FindStringSubmatch(t); m != nil {
			name = m[1]
		}
		if name == "" {
			name = ":"
		}
		moved := map[string]string{}
		for _, m := range gradleProjectDir.FindAllStringSubmatch(t, -1) {
			moved[m[1]] = path.Clean(path.Join(root, m[2]))
		}
		add(set, ":", root, name, 1)
		for _, m := range gradleInclude.FindAllStringSubmatchIndex(t, -1) {
			line := lineAt(t, m[0])
			for _, q := range gradleQuoted.FindAllStringSubmatch(t[m[2]:m[3]], -1) {
				p := q[1]
				if !strings.HasPrefix(p, ":") {
					p = ":" + p
				}
				dir := moved[p]
				if dir == "" {
					dir = path.Join(root, strings.ReplaceAll(strings.TrimPrefix(p, ":"), ":", "/"))
				}
				if dir == ".." || strings.HasPrefix(dir, "../") {
					continue
				}
				if g := add(set, p, dir, p, line); g != nil {
					includeLines[g] = line
				}
			}
		}
	}
	for _, dir := range sortedKeys(builds) {
		if _, ok := byDir[dir]; !ok {
			add("", ":", dir, path.Base(dir), 1)
		}
	}
	// Version catalogs, by the directory of the gradle/ that holds them.
	libsByRoot := map[string]map[string]catalogLib{}
	bundlesByRoot := map[string]map[string][]string{}
	for _, rel := range catalogs {
		b, err := fs.ReadFile(s.fsys, rel)
		if err != nil {
			continue
		}
		root := path.Dir(path.Dir(rel))
		libs, bundles, lines := parseCatalog(b)
		if path.Base(rel) == "libs.versions.toml" {
			libsByRoot[root], bundlesByRoot[root] = libs, bundles
		}
		out := codegraph.File{Path: rel, Language: "toml", Nodes: []codegraph.Node{fileNode(rel, b)}}
		for _, alias := range sortedKeys(libs) {
			l := libs[alias]
			s.declare(rel, lines[alias], extract.Dependency{Ecosystem: extract.EcoMaven, Name: l.name, Manifest: rel,
				Version: l.version, Scope: extract.ScopeManaged})
		}
		s.files = append(s.files, out)
	}
	// Files: nodes, settings imports and each build script's dependencies.
	files := map[string]*codegraph.File{}
	fileOf := func(rel string) *codegraph.File {
		if f := files[rel]; f != nil {
			return f
		}
		raw := text[rel]
		f := &codegraph.File{Path: rel, Language: gradleLanguage(rel),
			Nodes: []codegraph.Node{{Key: rel, Kind: "file", Name: path.Base(rel), StartLine: 1, EndLine: max(strings.Count(raw, "\n")+1, 1)}}}
		files[rel] = f
		return f
	}
	for _, g := range projects {
		f := fileOf(g.file)
		f.Nodes = append(f.Nodes, codegraph.Node{Key: g.key, Kind: "project", Name: g.name, QualifiedName: g.path,
			StartLine: g.line, EndLine: g.line, Attrs: manifestAttrs()})
		f.Edges = append(f.Edges, edge(g.file, g.key, "contains", g.line))
		if set := settingsOf[g]; set != "" && set != g.file {
			sf := fileOf(set)
			sf.Edges = append(sf.Edges, edge(set, g.key, "imports", max(includeLines[g], 1)))
		}
	}
	// undeclared finds the project a path names when no settings file
	// declares it: the only build script under root, outside every
	// declared project, in a directory named like the path's last segment.
	undeclared := func(root, p string) *gradleProject {
		name := p[strings.LastIndexByte(p, ':')+1:]
		var only *gradleProject
		for _, x := range projects {
			if settingsOf[x] != "" || path.Base(x.dir) != name || (root != "." && !strings.HasPrefix(x.dir, root+"/")) {
				continue
			}
			if only != nil {
				return nil
			}
			only = x
		}
		return only
	}
	for _, g := range projects {
		build, ok := builds[g.dir]
		if !ok {
			continue
		}
		t := text[build]
		set := settingsOf[g]
		if set == "" {
			// A project the settings declare in code: the nearest
			// settings file above it.
			for _, x := range settings {
				d := path.Dir(x)
				if (d == "." || strings.HasPrefix(g.dir, d+"/")) && (set == "" || len(d) > len(path.Dir(set))) {
					set = x
				}
			}
		}
		siblings := bySettings[set]
		root := g.dir
		if set != "" {
			root = path.Dir(set)
		}
		f := fileOf(build)
		for _, m := range gradleConfigCall.FindAllStringSubmatchIndex(t, -1) {
			conf := t[m[2]:m[3]]
			scope, known := gradleConfigs[conf]
			if !known {
				continue
			}
			if m[4] >= 0 {
				scope = "import" // platform(...): a BOM
			}
			line := lineAt(t, m[0])
			sub := func(i int) string {
				if m[2*i] < 0 {
					return ""
				}
				return t[m[2*i]:m[2*i+1]]
			}
			switch {
			case sub(4) != "":
				if dst := siblings[sub(4)]; dst != nil {
					if dst != g {
						f.Edges = append(f.Edges, edge(g.key, dst.key, "imports", line))
					}
				} else if dst := undeclared(root, sub(4)); dst != nil && dst != g {
					// A project the settings declare in code (a helper
					// function): by its directory's name, inferred.
					f.Edges = append(f.Edges, codegraph.Edge{Src: g.key, Dst: dst.key, Kind: "imports",
						Provenance: codegraph.ProvenanceInferred, Confidence: 60, Line: line})
				}
			case sub(5) != "":
				v := sub(7)
				if strings.Contains(v, "$") {
					v = "" // "g:a:${version}": interpolated
				}
				s.declare(g.key, line, extract.Dependency{Ecosystem: extract.EcoMaven, Name: sub(5) + ":" + sub(6),
					Manifest: build, Version: v, Scope: scope})
			case sub(8) != "":
				acc := sub(8)
				if b, ok := strings.CutPrefix(acc, "bundles."); ok {
					for _, alias := range bundlesByRoot[root][b] {
						if l, ok := libsByRoot[root][catalogAccessor(alias)]; ok {
							s.declare(g.key, line, extract.Dependency{Ecosystem: extract.EcoMaven, Name: l.name,
								Manifest: build, Version: l.version, Scope: scope})
						}
					}
					continue
				}
				if l, ok := libsByRoot[root][acc]; ok {
					s.declare(g.key, line, extract.Dependency{Ecosystem: extract.EcoMaven, Name: l.name,
						Manifest: build, Version: l.version, Scope: scope})
				}
			case sub(11) != "":
				// Type-safe project accessors: projects.coreUtil.
				for _, dst := range siblings {
					if dst != g && projectAccessor(dst.path) == sub(11) {
						f.Edges = append(f.Edges, edge(g.key, dst.key, "imports", line))
					}
				}
			case sub(9) != "":
				s.declare(g.key, line, extract.Dependency{Ecosystem: extract.EcoMaven,
					Name: "org.jetbrains.kotlin:kotlin-" + sub(9), Manifest: build, Version: sub(10), Scope: scope})
			}
		}
	}
	for _, rel := range sortedKeys(files) {
		s.files = append(s.files, *files[rel])
	}
}

// projectAccessor is the type-safe accessor Gradle generates for a
// project path: :core-util:api is coreUtil.api.
func projectAccessor(p string) string {
	segs := strings.Split(strings.TrimPrefix(p, ":"), ":")
	for i, s := range segs {
		parts := strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' || r == '.' })
		for j := 1; j < len(parts); j++ {
			parts[j] = strings.ToUpper(parts[j][:1]) + parts[j][1:]
		}
		segs[i] = strings.Join(parts, "")
	}
	return strings.Join(segs, ".")
}

// catalogAccessor is the accessor Gradle generates for a catalog alias:
// separators (-, _ and .) become dots.
func catalogAccessor(alias string) string {
	return strings.NewReplacer("-", ".", "_", ".").Replace(alias)
}

// parseCatalog reads a version catalog's [libraries] (by accessor) and
// [bundles] (by name, listing aliases), with each library's line.
func parseCatalog(b []byte) (libs map[string]catalogLib, bundles map[string][]string, lines map[string]int) {
	libs, bundles, lines = map[string]catalogLib{}, map[string][]string{}, map[string]int{}
	versions := map[string]string{}
	type partial struct {
		module, group, name, version, ref string
		line                              int
	}
	parts := map[string]*partial{}
	var order []string
	for _, e := range parseTOML(b) {
		if e.table || len(e.path) < 2 {
			continue
		}
		switch e.path[0] {
		case "versions":
			if len(e.path) == 2 {
				versions[e.path[1]] = e.str
			} else if len(e.path) == 3 && (e.path[2] == "strictly" || e.path[2] == "require" || e.path[2] == "prefer") {
				if _, ok := versions[e.path[1]]; !ok {
					versions[e.path[1]] = e.str
				}
			}
		case "libraries":
			alias := e.path[1]
			p := parts[alias]
			if p == nil {
				p = &partial{line: e.line}
				parts[alias] = p
				order = append(order, alias)
			}
			switch strings.Join(e.path[2:], ".") {
			case "":
				// alias = "group:name:version"
				f := strings.Split(e.str, ":")
				if len(f) >= 2 {
					p.module = f[0] + ":" + f[1]
				}
				if len(f) >= 3 {
					p.version = f[2]
				}
			case "module":
				p.module = e.str
			case "group":
				p.group = e.str
			case "name":
				p.name = e.str
			case "version":
				p.version = e.str
			case "version.ref":
				p.ref = e.str
			case "version.strictly", "version.require", "version.prefer":
				if p.version == "" {
					p.version = e.str
				}
			}
		case "bundles":
			if len(e.path) == 2 && e.isArr {
				bundles[catalogAccessor(e.path[1])] = e.arr
			}
		}
	}
	for _, alias := range order {
		p := parts[alias]
		name := p.module
		if name == "" && p.group != "" && p.name != "" {
			name = p.group + ":" + p.name
		}
		if name == "" {
			continue
		}
		v := p.version
		if v == "" && p.ref != "" {
			v = versions[p.ref]
		}
		acc := catalogAccessor(alias)
		libs[acc] = catalogLib{name: name, version: v}
		lines[acc] = p.line
	}
	return libs, bundles, lines
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
