package manifest_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/java"
	"github.com/hyperspike/hagane/internal/codeboard/extract/manifest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rust"
	"github.com/hyperspike/hagane/internal/codeboard/extract/xmldoc"
)

func wantEdges(t *testing.T, g extracttest.Graph, edges ...string) {
	t.Helper()
	for _, e := range edges {
		if _, ok := g.Edges[e]; !ok {
			t.Errorf("missing edge %s", e)
		}
	}
}

func noEdges(t *testing.T, g extracttest.Graph, edges ...string) {
	t.Helper()
	for _, e := range edges {
		if _, ok := g.Edges[e]; ok {
			t.Errorf("unexpected edge %s", e)
		}
	}
}

// attrs is a node's attrs as JSON decodes them.
func attrs(t *testing.T, g extracttest.Graph, key string) map[string]any {
	t.Helper()
	n, ok := g.Nodes[key]
	if !ok {
		t.Fatalf("no node %s", key)
	}
	if n.Kind != extract.DependencyKind || g.NodeFile[key] != extract.DependencyPath {
		t.Fatalf("%s: kind %s in %s", key, n.Kind, g.NodeFile[key])
	}
	b, _ := json.Marshal(n.Attrs)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func TestGoModules(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/gows", golang.Extractor{}, manifest.Extractor{})
	const mod = "go.mod::example.com/app"
	wantEdges(t, g,
		"go.mod -contains-> "+mod,
		mod+" -imports-> dep:go:github.com/spf13/cobra",
		mod+" -imports-> dep:go:golang.org/x/text",
		// replace => ./lib, and a require of a module the corpus declares
		mod+" -imports-> lib/go.mod::example.com/lib",
		mod+" -imports-> other/go.mod::example.com/other",
		"go.work -imports-> "+mod,
		"go.work -imports-> lib/go.mod::example.com/lib",
		// code: by longest module path
		"main.go -imports-> dep:go:github.com/spf13/cobra",
		"main.go -imports-> dep:go:golang.org/x/text",
	)
	for _, k := range []string{"dep:go:example.com/lib", "dep:go:example.com/other", "dep:go:fmt"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("%s: internal module or standard library got a dependency node", k)
		}
	}
	a := attrs(t, g, "dep:go:github.com/spf13/cobra")
	if a["direct"] != true || a["ecosystem"] != "go" || a["registry"] != nil {
		t.Errorf("cobra attrs %v", a)
	}
	if sums, _ := a["checksums"].(map[string]any); sums["v1.8.0"] != "h1:7aJaZx1B85qltLMc546zn58BxxfZdR/W22ej9CFoEf0=" {
		t.Errorf("cobra checksum from the module line, not /go.mod: %v", a["checksums"])
	}
	x := attrs(t, g, "dep:go:golang.org/x/text")
	if x["direct"] != false || x["scope"].(map[string]any)["go.mod"] != "indirect" {
		t.Errorf("x/text attrs %v", x)
	}
	if e := g.Edges[mod+" -imports-> dep:go:golang.org/x/text"]; e.Line != 11 || e.Provenance != codegraph.ProvenanceExtracted {
		t.Errorf("require edge %+v", e)
	}
}

func TestCargoWorkspace(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/cargows", rust.Extractor{}, manifest.Extractor{})
	const app, lib = "Cargo.toml::app", "crates/core-lib/Cargo.toml::core-lib"
	wantEdges(t, g,
		"Cargo.toml -imports-> "+lib, // members glob
		app+" -imports-> "+lib,       // path dependency
		app+" -imports-> dep:cargo:serde",
		app+" -imports-> dep:cargo:libc",     // target table
		app+" -imports-> dep:cargo:tempfile", // [dev-dependencies.x]
		lib+" -imports-> dep:cargo:serde_json",
		lib+" -imports-> dep:cargo:cc",
		"Cargo.toml -imports-> dep:cargo:serde", // [workspace.dependencies]
		// Cargo.lock: the tree, by name
		"dep:cargo:serde -imports-> dep:cargo:serde_derive",
		"dep:cargo:serde_derive -imports-> dep:cargo:syn",
		"dep:cargo:syn -imports-> dep:cargo:proc-macro2",
		"dep:cargo:serde_json -imports-> dep:cargo:itoa",
		// code
		"src/main.rs -imports-> dep:cargo:serde",
		"crates/core-lib/src/lib.rs -imports-> dep:cargo:serde_json", // `use json::...` renamed via the workspace
		"crates/core-lib/src/lib.rs::parse -references-> dep:cargo:serde_json",
		"src/main.rs::main -references-> dep:cargo:libc",
	)
	if _, ok := g.Nodes["crates/skip/Cargo.toml::skip"]; !ok {
		t.Error("an excluded member still has its own manifest node")
	}
	noEdges(t, g, "Cargo.toml -imports-> crates/skip/Cargo.toml::skip")
	for _, k := range []string{"dep:cargo:core-lib", "dep:cargo:app", "dep:cargo:json"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("%s: corpus crate or rename got a dependency node", k)
		}
	}
	syn := attrs(t, g, "dep:cargo:syn")
	if !slices.Equal(toStrings(syn["locked"]), []string{"1.0.109", "2.0.60"}) || syn["direct"] != false || syn["registry"] != "public" {
		t.Errorf("syn attrs %v", syn)
	}
	if len(syn["checksums"].(map[string]any)) != 2 {
		t.Errorf("syn checksums %v", syn["checksums"])
	}
	if itoa := attrs(t, g, "dep:cargo:itoa"); itoa["registry"] != "private" {
		t.Errorf("a git source is private: %v", itoa)
	}
	sj := attrs(t, g, "dep:cargo:serde_json")
	if sj["declared"].(map[string]any)["crates/core-lib/Cargo.toml"] != "1" || sj["direct"] != true {
		t.Errorf("serde_json attrs %v", sj)
	}
	if cc := attrs(t, g, "dep:cargo:cc"); cc["scope"].(map[string]any)["crates/core-lib/Cargo.toml"] != "build" {
		t.Errorf("cc attrs %v", cc)
	}
}

func TestDotNet(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/dotnet", xmldoc.Extractor{}, manifest.Extractor{})
	const app = "src/App/App.csproj::Shop.App"
	wantEdges(t, g,
		app+" -imports-> dep:nuget:Newtonsoft.Json", // case folded to one node
		app+" -imports-> dep:nuget:Serilog",
		"src/App/App.csproj -imports-> src/Lib/Lib.csproj",
		"src/App/App.csproj -imports-> Directory.Packages.props",
		"src/App/App.csproj -imports-> Directory.Build.props",
		"Directory.Packages.props -imports-> dep:nuget:xunit",
		"Directory.Build.props -imports-> dep:nuget:Nerdbank.GitVersioning",
		"dep:nuget:Serilog -imports-> dep:nuget:System.Diagnostics.DiagnosticSource",
	)
	if _, ok := g.Nodes["dep:nuget:newtonsoft.json"]; ok {
		t.Error("NuGet ids differing in case got two nodes")
	}
	if _, ok := g.Nodes["dep:nuget:lib"]; ok {
		t.Error("a project in the lockfile got a dependency node")
	}
	nj := attrs(t, g, "dep:nuget:Newtonsoft.Json")
	if nj["declared"].(map[string]any)["src/App/App.csproj"] != "13.0.3" || nj["direct"] != true ||
		nj["checksums"].(map[string]any)["13.0.3"] == nil || nj["registry"] != nil {
		t.Errorf("Newtonsoft.Json attrs %v", nj)
	}
	if x := attrs(t, g, "dep:nuget:xunit"); x["direct"] != false {
		t.Errorf("a central version alone is not a direct dependency: %v", x)
	}
	if d := attrs(t, g, "dep:nuget:System.Diagnostics.DiagnosticSource"); d["direct"] != false || d["declared"] != nil {
		t.Errorf("transitive attrs %v", d)
	}
}

func TestMaven(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/maven", xmldoc.Extractor{}, manifest.Extractor{})
	const parent, core, app = "pom.xml::com.example:shop-parent", "core/pom.xml::com.example:shop-core", "app/pom.xml::com.example:shop-app"
	wantEdges(t, g,
		"pom.xml -imports-> core/pom.xml",
		core+" -inherits-> "+parent,
		app+" -inherits-> "+parent,
		app+" -imports-> "+core, // ${project.groupId}: a corpus project
		core+" -imports-> dep:maven:org.slf4j:slf4j-api",
		core+" -imports-> dep:maven:org.junit.jupiter:junit-jupiter",
		parent+" -imports-> dep:maven:org.slf4j:slf4j-api",
	)
	if _, ok := g.Nodes["dep:maven:org.opentest4j:opentest4j"]; ok {
		t.Error("an exclusion became a dependency")
	}
	if _, ok := g.Nodes["dep:maven:com.example:shop-core"]; ok {
		t.Error("a corpus project became a dependency")
	}
	s := attrs(t, g, "dep:maven:org.slf4j:slf4j-api")
	decl, scope := s["declared"].(map[string]any), s["scope"].(map[string]any)
	if decl["core/pom.xml"] != "2.0.13" || decl["pom.xml"] != "2.0.13" || scope["pom.xml"] != "managed" || s["direct"] != true {
		t.Errorf("slf4j attrs %v", s)
	}
	if j := attrs(t, g, "dep:maven:org.junit.jupiter:junit-jupiter"); j["scope"].(map[string]any)["core/pom.xml"] != "test" ||
		!slices.Equal(toStrings(j["locked"]), []string{"5.10.2"}) {
		t.Errorf("junit attrs %v", j)
	}
	// A version from the parent's <dependencyManagement> is what core
	// resolves, so it is locked; the managed entry alone locks nothing.
	if !slices.Equal(toStrings(s["locked"]), []string{"2.0.13"}) {
		t.Errorf("slf4j locked %v", s["locked"])
	}
	if j := attrs(t, g, "dep:maven:com.fasterxml.jackson.core:jackson-databind"); j["locked"] != nil {
		t.Errorf("a version range was locked: %v", j)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// TestGradle: settings projects, project and catalog dependencies, Groovy
// and Kotlin DSL scripts, and a build no settings file covers.
func TestGradle(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/gradle", java.Extractor{}, manifest.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		root  = "build.gradle.kts:::"
		app   = "app/build.gradle.kts:::app"
		core  = "core/build.gradle:::core"
		net   = "libs/net/build.gradle.kts:::libs:net"
		tools = "tools/build.gradle.kts:::"
	)
	for _, k := range []string{root, app, core, net, tools} {
		if n, ok := g.Nodes[k]; !ok || n.Kind != "project" {
			t.Errorf("no project node %s", k)
		}
	}
	if n := g.Nodes[root]; n.Name != "shop" {
		t.Errorf("root project %+v", n)
	}
	wantEdges(t, g,
		"settings.gradle.kts -imports-> "+app,
		"settings.gradle.kts -imports-> "+core,
		"settings.gradle.kts -imports-> "+net,
		app+" -imports-> "+core,                              // project(":core")
		app+" -imports-> "+net,                               // projects.libs.net
		app+" -imports-> dep:maven:com.squareup.okio:okio",   // libs.okio
		app+" -imports-> dep:maven:io.ktor:ktor-client-core", // a bundle
		app+" -imports-> dep:maven:io.ktor:ktor-client-cio",
		app+" -imports-> dep:maven:com.squareup.okhttp3:okhttp-bom", // platform()
		app+" -imports-> dep:maven:com.squareup.okhttp3:okhttp",
		app+" -imports-> dep:maven:org.jetbrains.kotlin:kotlin-stdlib", // kotlin("stdlib")
		app+" -imports-> dep:maven:org.junit.jupiter:junit-jupiter",
		core+" -imports-> dep:maven:com.google.guava:guava", // Groovy
		core+" -imports-> dep:maven:org.projectlombok:lombok",
		core+" -imports-> dep:maven:com.squareup.okio:okio",
		net+" -imports-> dep:maven:org.slf4j:slf4j-simple",
		net+" -imports-> dep:maven:org.jetbrains.kotlinx:atomicfu", // an interpolated version
		tools+" -imports-> dep:maven:com.github.ajalt.clikt:clikt",
		"gradle/libs.versions.toml -imports-> dep:maven:com.squareup.okio:okio",
	)
	noEdges(t, g, "settings.gradle.kts -imports-> tools/build.gradle.kts:::")
	if _, ok := g.Nodes["dep:maven:com.example:commented"]; ok {
		t.Error("a commented-out dependency was read")
	}
	okio := attrs(t, g, "dep:maven:com.squareup.okio:okio")
	if decl, scope := okio["declared"].(map[string]any), okio["scope"].(map[string]any); decl["app/build.gradle.kts"] != "3.9.0" ||
		decl["gradle/libs.versions.toml"] != "3.9.0" || scope["gradle/libs.versions.toml"] != "managed" {
		t.Errorf("okio attrs %v", okio)
	}
	for dep, want := range map[string]string{"org.junit.jupiter:junit-jupiter": "test", "org.projectlombok:lombok": "provided",
		"org.slf4j:slf4j-simple": "runtime", "com.squareup.okhttp3:okhttp-bom": "import"} {
		a := attrs(t, g, "dep:maven:"+dep)
		sc, _ := a["scope"].(map[string]any)
		found := false
		for _, v := range sc {
			found = found || v == want
		}
		if !found {
			t.Errorf("%s scope %v, want %s", dep, a["scope"], want)
		}
	}
	// Lockfiles: gradle.lockfile, and the per-configuration format before
	// Gradle 6.4. A lock-only artifact gets a node, not direct.
	if a := attrs(t, g, "dep:maven:com.squareup.okhttp3:okhttp"); !slices.Equal(toStrings(a["locked"]), []string{"4.12.0"}) {
		t.Errorf("okhttp locked %v", a["locked"])
	}
	if a := attrs(t, g, "dep:maven:com.google.guava:failureaccess"); a["direct"] != false ||
		!slices.Equal(toStrings(a["locked"]), []string{"1.0.2"}) {
		t.Errorf("failureaccess attrs %v", a)
	}
	if a := attrs(t, g, "dep:maven:com.google.guava:guava"); !slices.Equal(toStrings(a["locked"]), []string{"33.2.1-jre"}) {
		t.Errorf("guava locked %v", a["locked"])
	}
	if _, ok := g.Nodes["dep:maven:empty"]; ok {
		t.Error("the lockfile's empty= line became a dependency")
	}
	// The Kotlin extractor's file and the manifest's merge.
	if g.NodeFile[app] != "app/build.gradle.kts" {
		t.Errorf("app project in %s", g.NodeFile[app])
	}
}
