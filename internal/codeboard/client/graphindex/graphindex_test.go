package graphindex

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func sample() Snapshot {
	return Snapshot{Commit: "0123456789abcdef0123456789abcdef01234567", Extractor: "codeboard/89",
		Files: []File{{Path: "cart/cart.go", Language: "go", GitBlob: "aa", SHA: "bb"}, {Path: "README.md", Language: "markdown"}},
		Nodes: []Node{
			{Key: "cart::New", Kind: "function", Name: "New", QualifiedName: "cart.New", Signature: "func New() *Cart", File: 0, Start: 3, End: 5,
				Calls: 2, Complexity: 14, Nesting: 3},
			{Key: "README.md", Kind: "file", Name: "README.md", File: 1, Calls: 4, Imports: 3},
			{Key: "cart::Cart", Kind: "struct", Name: "Cart", QualifiedName: "cart.Cart", Summary: "Cart holds items.", File: 0, Start: 7, End: 7,
				Test: "test\x00go\x00TestCart"},
		}}
}

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g.cbg")
	if err := Write(path, sample()); err != nil {
		t.Fatal(err)
	}
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ix.Close() }()
	if ix.Commit() != sample().Commit || ix.Extractor() != "codeboard/89" || ix.Len() != 3 || ix.FileCount() != 2 {
		t.Fatalf("header: %s %s %d %d", ix.Commit(), ix.Extractor(), ix.Len(), ix.FileCount())
	}
	// Nodes come back in key byte order: "README.md" < "cart::Cart" < "cart::New".
	for i, want := range []string{"README.md", "cart::Cart", "cart::New"} {
		if got := ix.String(i, Key); got != want {
			t.Errorf("node %d is %q, want %q", i, got, want)
		}
	}
	i, ok := ix.Find("cart::New")
	if !ok {
		t.Fatal("cart::New not found")
	}
	if n := ix.Node(i); n != sample().Nodes[0] {
		t.Errorf("node %+v, want %+v", n, sample().Nodes[0])
	}
	if got := string(ix.Bytes(i, LowerQualifiedName)); got != "cart.new" {
		t.Errorf("lowercased qualified name %q", got)
	}
	if _, ok := ix.Find("cart::Nope"); ok {
		t.Error("found a missing key")
	}
	if f := ix.File(0); f != sample().Files[0] {
		t.Errorf("file %+v", f)
	}
	// A file node's measures word holds its unresolved imports.
	if r, _ := ix.Find("README.md"); ix.Node(r) != sample().Nodes[1] {
		t.Errorf("file node %+v, want %+v", ix.Node(r), sample().Nodes[1])
	}
	j, _ := ix.Find("cart::Cart")
	if n := ix.Node(j); n.Test != "test\x00go\x00TestCart" || n.Summary != "Cart holds items." {
		t.Errorf("cart::Cart %+v", n)
	}
}

func TestRefusesDamage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "g.cbg")
	if err := Write(path, sample()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	b[len(b)-3] ^= 0xff
	bad := filepath.Join(dir, "bad.cbg")
	if err := os.WriteFile(bad, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(bad); !errors.Is(err, ErrFormat) {
		t.Errorf("a damaged snapshot opened: %v", err)
	}
	if err := os.WriteFile(bad, b[:30], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(bad); !errors.Is(err, ErrFormat) {
		t.Errorf("a short file opened: %v", err)
	}
	s := sample()
	s.Nodes = append(s.Nodes, s.Nodes[0])
	if err := Write(filepath.Join(dir, "dup.cbg"), s); err == nil {
		t.Error("duplicate keys were written")
	}
	s = sample()
	s.Nodes[0].File = 9
	if err := Write(filepath.Join(dir, "file.cbg"), s); err == nil {
		t.Error("a node naming a missing file was written")
	}
}

func TestReadFileFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g.cbg")
	if err := Write(path, sample()); err != nil {
		t.Fatal(err)
	}
	data, unmap, err := readFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unmap() }()
	ix, err := parse(data)
	if err != nil || ix.Len() != 3 {
		t.Fatalf("parse: %v", err)
	}
}
