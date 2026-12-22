package extract

import (
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// JVM packages to Maven artifacts (docs/decisions/package-manifests.md,
// "Code to dependency"). A Java or Kotlin import names a package, not
// the artifact that provides it, so code refs carry the package as
// Dependency "jvm:<package>" and the linker picks the artifact among the
// Maven dependencies the file's builds declare:
//
//   - A build covers a file when its manifest's directory contains the
//     file, so a Maven parent's <dependencies> and a Gradle root's
//     subprojects block count. Managed entries and BOMs provide nothing;
//     lock-only artifacts (Gradle lockfiles) cover every file. What is
//     not on the file's compile classpath is left out: runtime and
//     buildscript dependencies, and test ones outside test sources
//     (src/test, src/androidTest, src/jvmTest, ...).
//   - An artifact provides the packages under its groupId, and under the
//     package roots of jvmRoots for the well-known artifacts whose
//     packages differ from their groups (Guava is com.google.common).
//   - The longest matching root wins. Among artifacts tied on it, the
//     one with more of its artifactId's words among the package's
//     remaining segments wins (log4j-core for org.apache.logging.log4j.core),
//     then, for the root package itself, the only "api" artifact
//     (slf4j-api over slf4j-simple for org.slf4j).
//
// A unique winner gets an inferred imports edge, and the file's uses of
// the imported names become external references by qualified name. Ties
// get ambiguous edges to each, and the uses are recorded against each.
// The reference worker makes it exact from the fetched artifacts'
// package lists: a use the guessed artifact lacks moves to the one used
// by the same graph that has it (internal/reference/repoint.go).
const EcoJVM = "jvm"

// jvmRoots lists package roots that are not under the artifact's groupId,
// by "group:artifact" or by group.
var jvmRoots = map[string][]string{
	"com.google.guava:guava":                  {"com.google.common", "com.google.thirdparty"},
	"com.google.code.gson:gson":               {"com.google.gson"},
	"com.google.code.findbugs:jsr305":         {"javax.annotation"},
	"com.google.inject":                       {"com.google.inject"},
	"com.squareup.okhttp3":                    {"okhttp3"},
	"com.squareup.okio":                       {"okio"},
	"com.squareup.retrofit2":                  {"retrofit2"},
	"com.squareup.moshi":                      {"com.squareup.moshi"},
	"com.fasterxml.jackson.core":              {"com.fasterxml.jackson"},
	"org.jetbrains.kotlin":                    {"kotlin", "org.jetbrains.kotlin"},
	"org.jetbrains.kotlinx":                   {"kotlinx"},
	"org.jetbrains:annotations":               {"org.jetbrains.annotations", "org.intellij.lang.annotations"},
	"org.projectlombok:lombok":                {"lombok"},
	"junit:junit":                             {"org.junit", "junit"},
	"commons-io:commons-io":                   {"org.apache.commons.io"},
	"commons-lang:commons-lang":               {"org.apache.commons.lang"},
	"commons-codec:commons-codec":             {"org.apache.commons.codec"},
	"commons-logging:commons-logging":         {"org.apache.commons.logging"},
	"commons-collections:commons-collections": {"org.apache.commons.collections"},
	"commons-cli:commons-cli":                 {"org.apache.commons.cli"},
	"commons-beanutils:commons-beanutils":     {"org.apache.commons.beanutils"},
	"commons-fileupload:commons-fileupload":   {"org.apache.commons.fileupload"},
	"log4j:log4j":                             {"org.apache.log4j"},
	"joda-time:joda-time":                     {"org.joda.time"},
	"javax.inject:javax.inject":               {"javax.inject"},
	"jakarta.inject:jakarta.inject-api":       {"jakarta.inject"},
	"org.yaml:snakeyaml":                      {"org.yaml.snakeyaml"},
	"io.projectreactor:reactor-core":          {"reactor"},
	"io.reactivex.rxjava3:rxjava":             {"io.reactivex.rxjava3"},
	"io.reactivex.rxjava2:rxjava":             {"io.reactivex"},
	"org.mockito.kotlin:mockito-kotlin":       {"org.mockito.kotlin"},
	"org.bouncycastle":                        {"org.bouncycastle"},
	"net.bytebuddy":                           {"net.bytebuddy"},
	"dev.zacsweers.moshix":                    {"dev.zacsweers.moshix"},
}

// jvmArtifact is a Maven dependency node as a candidate provider.
type jvmArtifact struct {
	key, name, group, artifact string
	// decls are the manifests declaring it, by directory and scope; none,
	// with global, for lock-only artifacts.
	decls  []jvmDecl
	global bool
	words  []string
	roots  []string
}

// jvmArtifacts lists the Maven dependency nodes, once.
func (l *linker) jvmArtifacts() []jvmArtifact {
	if l.jvm != nil {
		return *l.jvm
	}
	var out []jvmArtifact
	for _, f := range l.files {
		if f.Path != DependencyPath {
			continue
		}
		for _, n := range f.Nodes {
			eco, _ := n.Attrs["ecosystem"].(string)
			if eco != EcoMaven {
				continue
			}
			g, a, ok := strings.Cut(n.Name, ":")
			if !ok || g == "" || a == "" {
				continue
			}
			x := jvmArtifact{key: n.Key, name: n.Name, group: g, artifact: a}
			declared := stringMap(n.Attrs["declared"])
			scope := stringMap(n.Attrs["scope"])
			for m := range declared {
				s := scope[m]
				switch s {
				case ScopeManaged, "import", ScopeParent, "runtime", ScopeBuild:
					continue // not on the compile classpath
				}
				dir := path.Dir(m)
				if dir == "." {
					dir = ""
				}
				x.decls = append(x.decls, jvmDecl{dir: dir, test: s == "test"})
			}
			if len(declared) == 0 {
				x.global = true
			} else if len(x.decls) == 0 {
				continue // managed, a BOM, or not for compiling
			}
			slices.SortFunc(x.decls, func(a, b jvmDecl) int { return strings.Compare(a.dir, b.dir) })
			x.roots = append([]string{g}, jvmRoots[g]...)
			x.roots = append(x.roots, jvmRoots[n.Name]...)
			x.words = strings.FieldsFunc(a, func(r rune) bool { return r == '-' || r == '.' || r == '_' })
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b jvmArtifact) int { return strings.Compare(a.key, b.key) })
	l.jvm = &out
	return out
}

type jvmDecl struct {
	dir  string
	test bool
}

// covers reports whether a build declaring x puts it on the compile
// classpath of src, a test source when test.
func (x *jvmArtifact) covers(src string, test bool) bool {
	if x.global {
		return true
	}
	for _, d := range x.decls {
		if (d.dir == "" || strings.HasPrefix(src, d.dir+"/")) && (test || !d.test) {
			return true
		}
	}
	return false
}

// jvmTestSource reports whether src is in a test source set: a directory
// under src/ whose name has "test" in it (src/test, src/androidTest,
// src/jvmTest, src/integrationTest, src/testFixtures).
func jvmTestSource(src string) bool {
	segs := strings.Split(src, "/")
	for i := 0; i+1 < len(segs)-1; i++ {
		if segs[i] == "src" && strings.Contains(strings.ToLower(segs[i+1]), "test") {
			return true
		}
	}
	return false
}

// rootLen is the segment count of x's longest root that pkg is in, or 0.
func (x *jvmArtifact) rootLen(pkg string) (n int, root string) {
	for _, r := range x.roots {
		if (pkg == r || strings.HasPrefix(pkg, r+".")) && strings.Count(r, ".")+1 > n {
			n, root = strings.Count(r, ".")+1, r
		}
	}
	return n, root
}

// jvmProviders are the artifacts that best provide the JVM package pkg to
// the file src: one, several tied, or none.
func (l *linker) jvmProviders(src, pkg string) []jvmArtifact {
	var best []jvmArtifact
	bestLen, bestWords, atRoot := 0, 0, false
	test := jvmTestSource(src)
	for _, x := range l.jvmArtifacts() {
		n, root := x.rootLen(pkg)
		if n == 0 || n < bestLen || !x.covers(src, test) {
			continue
		}
		rest := strings.Split(strings.TrimPrefix(strings.TrimPrefix(pkg, root), "."), ".")
		w := 0
		for _, word := range x.words {
			if slices.Contains(rest, word) {
				w++
			}
		}
		switch {
		case n > bestLen || w > bestWords:
			best, bestLen, bestWords, atRoot = []jvmArtifact{x}, n, w, pkg == root
		case w == bestWords:
			best = append(best, x)
		}
	}
	if len(best) > 1 && atRoot {
		var api []jvmArtifact
		for _, x := range best {
			if slices.Contains(x.words, "api") {
				api = append(api, x)
			}
		}
		if len(api) == 1 {
			return api
		}
	}
	return best
}

// maxJVMAmbiguous bounds the ambiguous edges one import gets.
const maxJVMAmbiguous = 3

// jvmDependency resolves a code ref into the JVM package pkg (outside the
// corpus) to the Maven artifact providing it.
func (l *linker) jvmDependency(r Ref, pkg string) {
	fi, ok := l.keyFile[r.Src]
	if !ok {
		return
	}
	src := l.files[fi].Path
	best := l.jvmProviders(src, pkg)
	switch {
	case len(best) == 0:
		return
	case len(best) == 1:
		if r.Symbol != "" {
			dfi := l.keyFile[best[0].key]
			l.external(r, EcoMaven, best[0].name, l.files[dfi].Nodes, best[0].key)
			return
		}
		l.edge(r, best[0].key, codegraph.ProvenanceInferred, linkUnique)
	case len(best) <= maxJVMAmbiguous:
		// A use is recorded against each: the reference worker fetches
		// them all, and only the one that has the declaration resolves it.
		for _, x := range best {
			if r.Symbol != "" {
				dfi := l.keyFile[x.key]
				l.external(r, EcoMaven, x.name, l.files[dfi].Nodes, x.key)
			} else {
				l.edge(r, x.key, codegraph.ProvenanceAmbiguous, linkAmbiguous)
			}
		}
	}
}

// stringMap is a map[string]string attr, as built or decoded from JSON.
func stringMap(v any) map[string]string {
	switch m := v.(type) {
	case map[string]string:
		return m
	case map[string]any:
		out := make(map[string]string, len(m))
		for k, x := range m {
			out[k], _ = x.(string)
		}
		return out
	}
	return nil
}

// MavenExactVersion reports whether v names one Maven version: not a range
// ([1.0,2.0)), an uninterpolated property, or LATEST or RELEASE.
func MavenExactVersion(v string) bool {
	return v != "" && v != "LATEST" && v != "RELEASE" && !strings.ContainsAny(v, "[](),${} \t") && DependencyName(v)
}
