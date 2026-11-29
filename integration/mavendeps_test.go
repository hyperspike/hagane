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

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/languages"
	"vouchersecurity.com/codeboard/internal/reference"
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
