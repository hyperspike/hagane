package integration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// mavenRepository serves a Maven repository layout stand-in for one
// sources jar and its .sha512.
func mavenRepository(t *testing.T, group, artifact, version string, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for p, body := range files {
		w, _ := zw.Create(p)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	sum := sha512.Sum512(buf.Bytes())
	jar := "/" + strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/" + version + "/" + artifact + "-" + version + "-sources.jar"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case jar:
			_, _ = w.Write(buf.Bytes())
		case jar + ".sha512":
			_, _ = w.Write([]byte(hex.EncodeToString(sum[:])))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestMavenDependencies: a Java module's uses of an artifact its POM pins
// resolve by qualified key once the reference worker has fetched the
// artifact's sources jar.
func TestMavenDependencies(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	url := mavenRepository(t, "org.tinylog", "tinylog-api", "2.7.0", map[string]string{
		"org/tinylog/Logger.java":        "package org.tinylog;\n\n/** Logs. */\npublic final class Logger {\n    public static void info(String msg) {}\n}\n",
		"org/tinylog/format/Format.java": "package org.tinylog.format;\n\npublic interface Format {}\n",
		"META-INF/MANIFEST.MF":           "Manifest-Version: 1.0\n",
	})
	app := writeModule(t, map[string]string{
		"pom.xml": `<project><groupId>com.shop</groupId><artifactId>app</artifactId><version>1</version>
  <dependencies><dependency><groupId>org.tinylog</groupId><artifactId>tinylog-api</artifactId><version>2.7.0</version></dependency></dependencies>
</project>
`,
		"src/main/java/com/shop/App.java": `package com.shop;

import org.tinylog.Logger;
import org.tinylog.format.Format;

public class App {
    public void run() {
        Logger.info("hi");
        Logger.missing();
    }
}
`,
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemMaven: &reference.MavenFetcher{Repository: url}}}
	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil || pass.Fetched != 1 {
		t.Fatalf("worker: %+v %v", pass, err)
	}
	got := map[string]string{}
	for _, key := range []string{"com.shop.App.run", "src/main/java/com/shop/App.java"} {
		_, d, err := f.graphs.Node(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}, key, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range d.ExternalUses {
			k := ""
			if u.Resolved != nil {
				k = u.Resolved.Key
			}
			got[u.Target] = k
			if u.Dependency != "maven:org.tinylog:tinylog-api@2.7.0" {
				t.Errorf("use %+v: dependency %s", u, u.Dependency)
			}
		}
	}
	for target, key := range map[string]string{
		"org.tinylog.Logger":         "org.tinylog.Logger",
		"org.tinylog.Logger.info":    "org.tinylog.Logger.info",
		"org.tinylog.format.Format":  "org.tinylog.format.Format",
		"org.tinylog.Logger.missing": "",
	} {
		if got[target] != key {
			t.Errorf("%s resolved to %q, want %q (all %v)", target, got[target], key, got)
		}
	}
}

// mavenFiles serves a Maven repository layout stand-in of the files given
// by path, each with its .sha512.
func mavenFiles(t *testing.T, files map[string][]byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[r.URL.Path]; ok {
			_, _ = w.Write(b)
			return
		}
		if b, ok := files[strings.TrimSuffix(r.URL.Path, ".sha512")]; ok {
			sum := sha512.Sum512(b)
			_, _ = w.Write([]byte(hex.EncodeToString(sum[:])))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestMavenBOMVersions: a dependency declared without a version, managed
// by a BOM that an external parent POM imports, gets the BOM's version in
// one worker pass, and its uses then resolve into the fetched jar.
func TestMavenBOMVersions(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	var jar bytes.Buffer
	zw := zip.NewWriter(&jar)
	jw, _ := zw.Create("org/tinylog/Logger.java")
	_, _ = jw.Write([]byte("package org.tinylog;\n\npublic final class Logger {\n    public static void info(String msg) {}\n}\n"))
	_ = zw.Close()
	url := mavenFiles(t, map[string][]byte{
		"/com/shop/shop-parent/7/shop-parent-7.pom": []byte(`<project><groupId>com.shop</groupId><artifactId>shop-parent</artifactId><version>7</version>
  <properties><tinylog.version>2.7.0</tinylog.version></properties>
  <dependencyManagement><dependencies>
    <dependency><groupId>org.tinylog</groupId><artifactId>tinylog-bom</artifactId><version>${tinylog.version}</version><type>pom</type><scope>import</scope></dependency>
  </dependencies></dependencyManagement>
</project>`),
		"/org/tinylog/tinylog-bom/2.7.0/tinylog-bom-2.7.0.pom": []byte(`<project><groupId>org.tinylog</groupId><artifactId>tinylog-bom</artifactId><version>2.7.0</version>
  <dependencyManagement><dependencies>
    <dependency><groupId>org.tinylog</groupId><artifactId>tinylog-api</artifactId><version>${project.version}</version></dependency>
  </dependencies></dependencyManagement>
</project>`),
		"/org/tinylog/tinylog-api/2.7.0/tinylog-api-2.7.0-sources.jar": jar.Bytes(),
	})
	app := writeModule(t, map[string]string{
		"pom.xml": `<project>
  <parent><groupId>com.shop</groupId><artifactId>shop-parent</artifactId><version>7</version><relativePath/></parent>
  <artifactId>app</artifactId>
  <dependencies><dependency><groupId>org.tinylog</groupId><artifactId>tinylog-api</artifactId></dependency></dependencies>
</project>
`,
		"src/main/java/com/shop/App.java": "package com.shop;\n\nimport org.tinylog.Logger;\n\npublic class App {\n    public void run() { Logger.info(\"hi\"); }\n}\n",
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemMaven: &reference.MavenFetcher{Repository: url}}}
	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil || pass.BOMs != 1 || pass.Versioned == 0 || pass.Fetched != 1 {
		t.Fatalf("worker: %+v %v", pass, err)
	}
	_, d, err := f.graphs.Node(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}, "com.shop.App.run", 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range d.ExternalUses {
		if u.Target == "org.tinylog.Logger.info" {
			found = u.Dependency == "maven:org.tinylog:tinylog-api@2.7.0" && u.Resolved != nil && u.Resolved.Key == "org.tinylog.Logger.info"
		}
	}
	if !found {
		t.Errorf("Logger.info not resolved at the BOM's version: %+v", d.ExternalUses)
	}
	// A second pass reads nothing again.
	fetchDependencies(t, f.db)
	if pass, err := w.RunOnce(ctx); err != nil || pass.BOMs != 0 || pass.Failed != 0 {
		t.Errorf("second pass: %+v %v", pass, err)
	}
}

// jarOf zips Java sources into a jar.
func jarOf(files map[string]string) []byte {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for p, body := range files {
		w, _ := zw.Create(p)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	return b.Bytes()
}

// TestMavenRepoint: the extractor guesses tiny-api for org.tiny.Helper
// (the group's root package, the only "api" artifact), but Helper is in
// tiny-impl, which the graph also uses; once both jars are fetched the
// use moves to tiny-impl, resolved and inferred.
func TestMavenRepoint(t *testing.T) {
	ctx := context.Background()
	f := newGraphFixture(t)
	if _, _, err := reference.InitTier(ctx, f.db.Operator, "public-deps", "Public dependencies"); err != nil {
		t.Fatal(err)
	}
	url := mavenFiles(t, map[string][]byte{
		"/org/tiny/tiny-api/1.0/tiny-api-1.0-sources.jar": jarOf(map[string]string{
			"org/tiny/Api.java": "package org.tiny;\n\npublic interface Api {}\n"}),
		"/org/tiny/tiny-impl/1.0/tiny-impl-1.0-sources.jar": jarOf(map[string]string{
			"org/tiny/Helper.java":      "package org.tiny;\n\npublic final class Helper {\n    public static void help() {}\n}\n",
			"org/tiny/impl/Engine.java": "package org.tiny.impl;\n\npublic class Engine {}\n"}),
	})
	app := writeModule(t, map[string]string{
		"pom.xml": `<project><groupId>com.shop</groupId><artifactId>app</artifactId><version>1</version><dependencies>
  <dependency><groupId>org.tiny</groupId><artifactId>tiny-api</artifactId><version>1.0</version></dependency>
  <dependency><groupId>org.tiny</groupId><artifactId>tiny-impl</artifactId><version>1.0</version></dependency>
</dependencies></project>
`,
		"src/main/java/com/shop/App.java": `package com.shop;

import org.tiny.Helper;
import org.tiny.impl.Engine;

public class App {
    public void run() { Helper.help(); new Engine(); }
}
`,
	})
	res, err := extract.Extract(ctx, extract.Options{Root: app}, languages.All()...)
	if err != nil {
		t.Fatal(err)
	}
	f.ingest(t, f.writer, codegraph.IngestInput{Commit: c1, Full: true, Files: res.Files, Extractor: extract.Version, Repo: "app", Ref: "main"})
	w := &reference.Worker{Pool: f.db.Reference, Packages: map[string]reference.PackageFetcher{
		reference.EcosystemMaven: &reference.MavenFetcher{Repository: url}}}
	fetchDependencies(t, f.db)
	pass, err := w.RunOnce(ctx)
	if err != nil || pass.Fetched != 2 || pass.Repointed == 0 {
		t.Fatalf("worker: %+v %v", pass, err)
	}
	_, d, err := f.graphs.Node(ctx, f.writer, codegraph.GraphRef{Scope: "acme/platform/payments", Repo: "app"}, "com.shop.App.run", 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range d.ExternalUses {
		if u.Target == "org.tiny.Helper.help" {
			found = u.Dependency == "maven:org.tiny:tiny-impl@1.0" && u.Resolved != nil && u.Provenance == "inferred"
		}
	}
	if !found {
		t.Errorf("Helper.help not moved to tiny-impl: %+v", d.ExternalUses)
	}
}
