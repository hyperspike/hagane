package golang

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"io"
	"maps"
	"slices"
	"sync"

	"golang.org/x/tools/go/gcexportdata"
)

// stdlibData is the standard library's types for linux/amd64, as export
// data written by stdlibgen (`make stdlib`) from the Go toolchain named in
// it. It is embedded, rather than read from a GOROOT, so every client sees
// the same types, whether or not it has Go installed.
//
//go:embed stdlib.bin.gz
var stdlibData []byte

var (
	stdOnce    sync.Once
	stdIndex   map[string][]byte // import path -> export data
	stdVersion string
	stdErr     error
)

// stdlib decodes the embedded archive once per process.
func stdlib() (map[string][]byte, error) {
	stdOnce.Do(func() {
		stdIndex, stdVersion, stdErr = decodeStdlib(stdlibData)
	})
	return stdIndex, stdErr
}

// StdlibPackages are the import paths of the embedded standard library
// packages, sorted, or nil if the embedded data cannot be read.
func StdlibPackages() []string {
	index, err := stdlib()
	if err != nil {
		return nil
	}
	return slices.Sorted(maps.Keys(index))
}

// StdlibVersion is the Go version the embedded standard library types come
// from.
func StdlibVersion() string {
	_, _ = stdlib()
	return stdVersion
}

func decodeStdlib(gz []byte) (map[string][]byte, string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, "", fmt.Errorf("standard library types: %w", err)
	}
	raw, err := io.ReadAll(zr) // #nosec G110 -- the standard library data embedded at build time, not input
	if err != nil {
		return nil, "", fmt.Errorf("standard library types: %w", err)
	}
	const magic = "CBSTD1"
	if !bytes.HasPrefix(raw, []byte(magic)) {
		return nil, "", errors.New("standard library types: unknown format")
	}
	raw = raw[len(magic):]
	next := func() ([]byte, bool) {
		n, k := binary.Uvarint(raw)
		if k <= 0 || uint64(len(raw)-k) < n { // #nosec G115 -- Uvarint read k bytes of raw, so len(raw)-k is not negative
			return nil, false
		}
		b := raw[k : k+int(n)] // #nosec G115 -- n is at most len(raw)-k, checked above
		raw = raw[k+int(n):]   // #nosec G115 -- as above
		return b, true
	}
	version, ok := next()
	if !ok {
		return nil, "", errors.New("standard library types: truncated")
	}
	index := map[string][]byte{}
	for len(raw) > 0 {
		p, ok1 := next()
		data, ok2 := next()
		if !ok1 || !ok2 {
			return nil, "", errors.New("standard library types: truncated")
		}
		index[string(p)] = data
	}
	return index, string(version), nil
}

// stdImporter reads standard library packages from the embedded export
// data into one extraction's file set. Packages share imports, so a type
// seen through two packages is one type.
type stdImporter struct {
	fset    *token.FileSet
	imports map[string]*types.Package
}

// load returns the standard library package path, or nil if it is not one.
func (si *stdImporter) load(path string) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	if tp := si.imports[path]; tp != nil && tp.Complete() {
		return tp, nil
	}
	index, err := stdlib()
	if err != nil {
		return nil, err
	}
	data, ok := index[path]
	if !ok {
		return nil, nil
	}
	if si.imports == nil {
		si.imports = map[string]*types.Package{}
	}
	return gcexportdata.Read(bytes.NewReader(data), si.fset, si.imports, path)
}
