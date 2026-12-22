package reference

import (
	"context"
	"crypto/sha1" //nolint:gosec // the checksum Central publishes for older artifacts
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// TestMavenFetcher: a sources jar verified by its .sha512 (or, lacking
// one, .sha1), its Java and Kotlin extracted without metadata or tests, its
// packages listed; a mismatch, a missing checksum and a path-escaping
// coordinate are refused. The extracted keys resolve the targets tenants'
// uses name.
func TestMavenFetcher(t *testing.T) {
	jar := wheel(t, map[string]string{
		"org/slf4j/Logger.java":          "package org.slf4j;\n\npublic interface Logger {\n    void info(String msg);\n}\n",
		"org/slf4j/LoggerFactory.java":   "package org.slf4j;\n\nimport com.example.fmt.Fmt;\n\npublic final class LoggerFactory {\n    public static Logger getLogger(Class<?> c) { return null; }\n    static String name(Class<?> c) { return Fmt.format(c); }\n}\n",
		"org/slf4j/event/Level.kt":       "package org.slf4j.event\n\nfun level(): Int = 1\n",
		"META-INF/MANIFEST.MF":           "Manifest-Version: 1.0\n",
		"test/org/slf4j/LoggerTest.java": "package org.slf4j;\nclass LoggerTest {}\n",
	})
	s512 := sha512.Sum512(jar)
	s1 := sha1.Sum(jar) //nolint:gosec
	pom := "<project><modelVersion>4.0.0</modelVersion><groupId>org.slf4j</groupId><artifactId>slf4j-api</artifactId><version>2.0.13</version>" +
		"<dependencies><dependency><groupId>com.example</groupId><artifactId>fmt</artifactId><version>1.2.0</version></dependency></dependencies></project>"
	p512 := sha512.Sum512([]byte(pom))
	files := map[string]string{
		"/org/slf4j/slf4j-api/2.0.13/slf4j-api-2.0.13-sources.jar":        string(jar),
		"/org/slf4j/slf4j-api/2.0.13/slf4j-api-2.0.13-sources.jar.sha512": hex.EncodeToString(s512[:]) + "  slf4j-api-2.0.13-sources.jar\n",
		"/org/slf4j/slf4j-api/2.0.13/slf4j-api-2.0.13.pom":                pom,
		"/org/slf4j/slf4j-api/2.0.13/slf4j-api-2.0.13.pom.sha512":         hex.EncodeToString(p512[:]),
		"/org/slf4j/slf4j-api/1.7.36/slf4j-api-1.7.36-sources.jar":        string(jar),
		"/org/slf4j/slf4j-api/1.7.36/slf4j-api-1.7.36-sources.jar.sha1":   hex.EncodeToString(s1[:]),
		"/org/slf4j/slf4j-api/9.0.0/slf4j-api-9.0.0-sources.jar":          string(jar),
		"/org/slf4j/slf4j-api/9.0.0/slf4j-api-9.0.0-sources.jar.sha1":     strings.Repeat("0", 40),
		"/org/slf4j/slf4j-api/8.0.0/slf4j-api-8.0.0-sources.jar":          string(jar),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[r.URL.Path]; ok {
			_, _ = w.Write([]byte(b))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	f := &MavenFetcher{Repository: srv.URL}
	ctx := context.Background()
	m, err := f.Fetch(ctx, "org.slf4j:slf4j-api", "2.0.13")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	var rows []db.ReferenceGraphIndexRow
	for _, file := range m.Files {
		if strings.HasSuffix(file.Path, ".java") || strings.HasSuffix(file.Path, ".kt") {
			paths = append(paths, file.Path)
		}
		for _, n := range file.Nodes {
			rows = append(rows, db.ReferenceGraphIndexRow{Key: n.Key, Kind: n.Kind, QualifiedName: n.QualifiedName})
		}
	}
	slices.Sort(paths)
	if want := []string{"org/slf4j/Logger.java", "org/slf4j/LoggerFactory.java", "org/slf4j/event/Level.kt"}; !slices.Equal(paths, want) {
		t.Errorf("extracted %v, want %v", paths, want)
	}
	// The POM published beside the jar is read, so the artifact's uses of
	// its dependencies are kept, at the version it declares.
	if got := usesOf(m, "com.example:fmt"); !slices.ContainsFunc(got, func(x codegraph.ExternalRef) bool {
		return x.Kind == "calls" && x.Target == "com.example.fmt.Fmt.format" && x.Version == "1.2.0"
	}) {
		t.Errorf("uses of com.example:fmt: %+v", got)
	}
	if m.Verified != VerifiedChecksum || m.CheckedBy != "sha512" || !strings.HasPrefix(m.Hash, "sha512:") {
		t.Errorf("verified %s by %s (%s)", m.Verified, m.CheckedBy, m.Hash)
	}
	if !slices.Equal(m.Packages, []string{"org.slf4j", "org.slf4j.event"}) {
		t.Errorf("packages %v", m.Packages)
	}
	var pe pathEcosystem
	for _, e := range pathEcosystems {
		if e.Eco == EcosystemMaven {
			pe = e
		}
	}
	ix := newPathIndex(pe, rows)
	for _, target := range []string{"org.slf4j.Logger", "org.slf4j.Logger.info", "org.slf4j.LoggerFactory.getLogger", "org.slf4j.event.level"} {
		if _, ok := ix.Resolve(target); !ok {
			t.Errorf("%s did not resolve", target)
		}
	}
	if m, err := f.Fetch(ctx, "org.slf4j:slf4j-api", "1.7.36"); err != nil || m.CheckedBy != "sha1" {
		t.Errorf("sha1 fallback: %v", err)
	}
	if _, err := f.Fetch(ctx, "org.slf4j:slf4j-api", "9.0.0"); !errors.Is(err, ErrHashMismatch) {
		t.Errorf("checksum mismatch: %v", err)
	}
	if _, err := f.Fetch(ctx, "org.slf4j:slf4j-api", "8.0.0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no checksum file: %v", err)
	}
	for _, bad := range [][2]string{{"org..slf4j:x", "1"}, {"org/slf4j:x", "1"}, {"org.slf4j:slf4j-api", "../1"}, {"slf4j-api", "1"}} {
		if _, err := f.Fetch(ctx, bad[0], bad[1]); err == nil {
			t.Errorf("%s@%s accepted", bad[0], bad[1])
		}
	}
}
