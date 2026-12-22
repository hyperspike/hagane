package graphsvc

import (
	"archive/tar"
	"bytes"
	"errors"
	"slices"
	"testing"
)

func TestReadTar(t *testing.T) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	add := func(name string, typ byte, data string) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: typ, Size: int64(len(data)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(data))
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "abc"}}); err != nil {
		t.Fatal(err)
	}
	add("./a/b.go", tar.TypeReg, "package a\n")
	add("../escape.go", tar.TypeReg, "x")
	add("/abs.go", tar.TypeReg, "x")
	add("link", tar.TypeSymlink, "")
	add("c.txt", tar.TypeReg, "hello")
	_ = tw.Close()
	fsys, err := readTar(bytes.NewReader(b.Bytes()), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for n := range fsys {
		names = append(names, n)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"a/b.go", "c.txt"}) || string(fsys["a/b.go"].Data) != "package a\n" {
		t.Fatalf("files: %v", names)
	}
	if _, err := readTar(bytes.NewReader(b.Bytes()), 12); !errors.Is(err, ErrTreeTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
}
