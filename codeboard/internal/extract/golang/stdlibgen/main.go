// Command stdlibgen writes the standard library's types as export data, for
// the Go extractor (internal/extract/golang/stdlib.go). Run it with `make
// stdlib` after changing the Go version in go.mod; it type-checks the
// installed toolchain's sources for linux/amd64 without cgo.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"flag"
	"fmt"
	"go/build"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/tools/go/gcexportdata"
)

func main() {
	out := flag.String("o", "stdlib.bin.gz", "output file")
	flag.Parse()
	build.Default.GOOS, build.Default.GOARCH, build.Default.CgoEnabled = "linux", "amd64", false
	goroot := build.Default.GOROOT
	virtualRoot(&build.Default)
	paths, err := packages(goroot)
	if err != nil {
		log.Fatal(err)
	}
	slices.Sort(paths)
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "source", nil).(types.ImporterFrom)
	// Format: "CBSTD1", Go version, then for each package: path, export data,
	// each length-prefixed.
	var buf bytes.Buffer
	buf.WriteString("CBSTD1")
	str := func(b []byte) {
		buf.Write(binary.AppendUvarint(nil, uint64(len(b))))
		buf.Write(b)
	}
	str([]byte(runtime.Version()))
	for _, p := range paths {
		pkg, err := imp.ImportFrom(p, "", 0)
		if err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		var data bytes.Buffer
		if err := gcexportdata.Write(&data, fset, pkg); err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		str([]byte(p))
		str(data.Bytes())
	}
	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	zw, _ := gzip.NewWriterLevel(f, gzip.BestCompression)
	if _, err := zw.Write(buf.Bytes()); err != nil {
		log.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%d packages, %d bytes raw\n", len(paths), buf.Len())
}

// virtualRoot serves GOROOT as /goroot, so the positions in the export
// data do not depend on where the toolchain is installed.
func virtualRoot(c *build.Context) {
	real := filepath.Clean(c.GOROOT)
	const virt = "/goroot"
	c.GOROOT = virt
	c.GOPATH = ""
	toReal := func(p string) string {
		if rest, ok := strings.CutPrefix(p, virt); ok && (rest == "" || rest[0] == '/') {
			return real + rest
		}
		return p
	}
	c.OpenFile = func(p string) (io.ReadCloser, error) { return os.Open(toReal(p)) }
	c.ReadDir = func(p string) ([]fs.FileInfo, error) {
		entries, err := os.ReadDir(toReal(p))
		if err != nil {
			return nil, err
		}
		out := make([]fs.FileInfo, 0, len(entries))
		for _, e := range entries {
			if info, err := e.Info(); err == nil {
				out = append(out, info)
			}
		}
		return out, nil
	}
	c.IsDir = func(p string) bool {
		info, err := os.Stat(toReal(p))
		return err == nil && info.IsDir()
	}
	c.HasSubdir = func(root, dir string) (string, bool) {
		rel, err := filepath.Rel(root, dir)
		if err != nil || strings.HasPrefix(rel, "..") {
			return "", false
		}
		return filepath.ToSlash(rel), true
	}
}

// packages lists the standard library's public packages under goroot
// that have Go files for the context, without running the go command.
func packages(goroot string) ([]string, error) {
	src := filepath.Join(goroot, "src")
	var out []string
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if n := d.Name(); n == "testdata" || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") || !public(rel) {
			return filepath.SkipDir
		}
		if rel == "unsafe" || rel == "builtin" {
			return nil
		}
		if _, err := build.Default.Import(rel, "", 0); err == nil {
			out = append(out, rel)
		}
		return nil
	})
	return out, err
}

// public reports whether p is a standard library package programs import:
// not internal, vendored or a command.
func public(p string) bool {
	for _, e := range strings.Split(p, "/") {
		if e == "internal" || e == "vendor" {
			return false
		}
	}
	return !strings.HasPrefix(p, "cmd/")
}
