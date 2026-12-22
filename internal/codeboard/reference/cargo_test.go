package reference

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
)

// crateArchive builds a .crate (tar.gz) of files under name-version/.
func crateArchive(t *testing.T, prefix string, files map[string]string, extra ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for p, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: prefix + p, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range extra {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestCargoFetcher: a crate is verified against the sparse index's
// checksum and its sources extracted; a mismatch, an unknown version and an
// archive entry outside the crate are refused.
func TestCargoFetcher(t *testing.T) {
	good := crateArchive(t, "tinyjson-1.0.0/", map[string]string{
		"Cargo.toml":   "[package]\nname = \"tinyjson\"\nversion = \"1.0.0\"\n\n[dependencies]\nitoa = \"1.0\"\n",
		"src/lib.rs":   "pub mod value;\npub use crate::value::Value;\n",
		"src/value.rs": "pub enum Value { Null }\n\npub fn number(n: u64) -> String { itoa::fmt(n) }\n",
		"tests/t.rs":   "fn t() {}\n",
	})
	evil := crateArchive(t, "evil-1.0.0/", map[string]string{"Cargo.toml": "[package]\nname = \"evil\"\n"},
		&tar.Header{Name: "evil-1.0.0/../escape.rs", Mode: 0o644, Typeflag: tar.TypeReg})
	link := crateArchive(t, "link-1.0.0/", map[string]string{"Cargo.toml": "[package]\nname = \"link\"\n"},
		&tar.Header{Name: "link-1.0.0/src/lib.rs", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	index := map[string]string{
		"/ti/ny/tinyjson": `{"name":"tinyjson","vers":"0.9.0","cksum":"` + strings.Repeat("0", 64) + `"}` + "\n" +
			`{"name":"tinyjson","vers":"1.0.0","cksum":"` + sum(good) + `"}` + "\n" +
			`{"name":"tinyjson","vers":"1.0.1","cksum":"` + strings.Repeat("1", 64) + `"}`,
		"/ev/il/evil": `{"name":"evil","vers":"1.0.0","cksum":"` + sum(evil) + `"}`,
		"/li/nk/link": `{"name":"link","vers":"1.0.0","cksum":"` + sum(link) + `"}`,
	}
	crates := map[string][]byte{"/crates/tinyjson/tinyjson-1.0.0.crate": good, "/crates/tinyjson/tinyjson-1.0.1.crate": good,
		"/crates/evil/evil-1.0.0.crate": evil, "/crates/link/link-1.0.0.crate": link}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := index[r.URL.Path]; ok {
			_, _ = w.Write([]byte(b))
			return
		}
		if b, ok := crates[r.URL.Path]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	f := &CargoFetcher{Static: srv.URL, Index: srv.URL}
	ctx := context.Background()

	m, err := f.Fetch(ctx, "tinyjson", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if m.Verified != VerifiedIndex || m.Hash != "sha256:"+sum(good) {
		t.Errorf("verification %s %s", m.Verified, m.Hash)
	}
	paths := map[string]bool{}
	for _, file := range m.Files {
		paths[file.Path] = true
	}
	if !paths["src/lib.rs"] || !paths["src/value.rs"] || paths["tests/t.rs"] {
		t.Errorf("extracted %v (src/ only)", paths)
	}
	// Cargo.toml is read, so the crate's uses of its dependencies are kept.
	if got := usesOf(m, "itoa"); len(got) != 1 || got[0].Target != "fmt" || got[0].Src != "src/value.rs::number" {
		t.Errorf("uses of itoa: %+v", got)
	}
	if _, err := f.Fetch(ctx, "tinyjson", "1.0.1"); !errors.Is(err, ErrHashMismatch) {
		t.Errorf("checksum mismatch: %v", err)
	}
	if _, err := f.Fetch(ctx, "tinyjson", "2.0.0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown version: %v", err)
	}
	for _, name := range []string{"evil", "link"} {
		if _, err := f.Fetch(ctx, name, "1.0.0"); err == nil {
			t.Errorf("%s crate accepted", name)
		}
	}
	if _, err := f.Fetch(ctx, "../x", "1.0.0"); err == nil {
		t.Error("a crate name with a path accepted")
	}
}

// TestPathIndex: Rust paths resolve by qualified name and through
// re-exports, globs included.
func TestPathIndex(t *testing.T) {
	ids := map[string]uuid.UUID{}
	node := func(kind, q string) db.ReferenceGraphIndexRow {
		ids[q] = uuid.New()
		return db.ReferenceGraphIndexRow{ID: ids[q], Kind: kind, QualifiedName: q}
	}
	rows := []db.ReferenceGraphIndexRow{
		node("enum", "serde_json::value::Value"),
		node("method", "serde_json::value::Value::from"),
		node("function", "serde_json::ser::to_string"),
		node("struct", "serde_json::de::de_impl::Deserializer"),
		{Kind: "file", Reexports: []any{
			[]any{"serde_json::Value", "serde_json::value::Value"},
			[]any{"serde_json::*", "serde_json::ser::*"},
			[]any{"serde_json::de::Deserializer", "serde_json::de::de_impl::Deserializer"},
		}},
	}
	ix := newPathIndex(pathEcosystems[0], rows)
	for target, want := range map[string]string{
		"value::Value": "serde_json::value::Value", "Value": "serde_json::value::Value",
		"Value::from": "serde_json::value::Value::from", "to_string": "serde_json::ser::to_string",
		"de::Deserializer": "serde_json::de::de_impl::Deserializer",
	} {
		if got, ok := ix.Resolve(target); !ok || got != ids[want] {
			t.Errorf("%s: %v %v, want %s", target, got, ok, want)
		}
	}
	if _, ok := ix.Resolve("nothing"); ok {
		t.Error("an unknown path resolved")
	}
}
