package reference

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
)

// moduleZip is a module zip read in memory, checked before anything in it
// is used.
type moduleZip struct {
	r      *zip.Reader
	prefix string // "path@version/"
}

// openModuleZip checks a module zip as the go command's own rules do, more
// strictly on size:
//   - every entry is a regular file under "path@version/", with a path
//     module.CheckFilePath accepts (no "..", no absolute or backslashed
//     paths, no reserved names);
//   - no two entries differ only in case;
//   - at most MaxArchiveFiles entries and MaxArchiveBytes in all,
//     uncompressed. archive/zip refuses to read an entry past its declared
//     size, so the declared sizes bound what is decompressed.
func openModuleZip(data []byte, path, version string) (*moduleZip, error) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("reference: %s@%s: %w", path, version, err)
	}
	if len(r.File) > MaxArchiveFiles {
		return nil, fmt.Errorf("%w: %s@%s has %d files", ErrTooLarge, path, version, len(r.File))
	}
	prefix := path + "@" + version + "/"
	seen := make(map[string]bool, len(r.File))
	var total uint64
	for _, f := range r.File {
		rest, ok := strings.CutPrefix(f.Name, prefix)
		if !ok || rest == "" {
			return nil, fmt.Errorf("reference: %s@%s: entry %q is outside the module", path, version, f.Name)
		}
		if !f.Mode().IsRegular() {
			return nil, fmt.Errorf("reference: %s@%s: %q is not a regular file", path, version, rest)
		}
		if err := module.CheckFilePath(rest); err != nil {
			return nil, fmt.Errorf("reference: %s@%s: %w", path, version, err)
		}
		fold := strings.ToLower(rest)
		if seen[fold] {
			return nil, fmt.Errorf("reference: %s@%s: duplicate entry %q", path, version, rest)
		}
		seen[fold] = true
		if total += f.UncompressedSize64; total > MaxArchiveBytes {
			return nil, fmt.Errorf("%w: %s@%s unpacks to over %d bytes", ErrTooLarge, path, version, MaxArchiveBytes)
		}
	}
	return &moduleZip{r: r, prefix: prefix}, nil
}

// hash is the zip's module hash ("h1:..."), as go.sum and the checksum
// database record it (dirhash.HashZip, over the reader in memory).
func (z *moduleZip) hash() (string, error) {
	files := make([]string, 0, len(z.r.File))
	byName := make(map[string]*zip.File, len(z.r.File))
	for _, f := range z.r.File {
		files = append(files, f.Name)
		byName[f.Name] = f
	}
	return dirhash.Hash1(files, func(name string) (io.ReadCloser, error) {
		f := byName[name]
		if f == nil {
			return nil, fmt.Errorf("reference: %s not in the zip", name)
		}
		return f.Open()
	})
}

// fsys is the module's files, rooted at the module directory.
func (z *moduleZip) fsys() (fs.FS, error) {
	return fs.Sub(z.r, strings.TrimSuffix(z.prefix, "/"))
}
