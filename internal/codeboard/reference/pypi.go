package reference

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/manifest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/python"
)

// VerifiedDigest: the file's SHA-256 matched the digest the registry
// publishes for it.
const VerifiedDigest = "digest"

// PyPIFetcher fetches distributions from PyPI's JSON API (or a mirror of
// it), verified against the SHA-256 digest the registry publishes for
// each file, and extracts their Python sources whole: a pure wheel when
// there is one, else the sdist, else any wheel. Nothing is built,
// installed or run.
type PyPIFetcher struct {
	Registry string
	HTTP     *http.Client
}

// NewPyPIFetcher builds a fetcher from cfg, or an error when PyPI fetching
// is off (it is unless CODEBOARD_REFERENCE_REGISTRIES lists pypi=).
func NewPyPIFetcher(cfg Config) (*PyPIFetcher, error) {
	if !cfg.Enabled(EcosystemPyPI) {
		return nil, errors.New("reference: fetching PyPI distributions is off")
	}
	return &PyPIFetcher{Registry: cfg.Registries[EcosystemPyPI], HTTP: cfg.client(2 * time.Minute)}, nil
}

var pypiName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// Fetch downloads name@version (name in PEP 503 normal form) and extracts
// it.
func (f *PyPIFetcher) Fetch(ctx context.Context, name, version string) (*GoModule, error) {
	if !pypiName.MatchString(name) || version == "" || strings.ContainsAny(version, "/\\ ?#%") {
		return nil, fmt.Errorf("reference: %q@%q is not a PyPI distribution version", name, version)
	}
	c := &CargoFetcher{HTTP: f.HTTP}
	meta, err := c.get(ctx, f.Registry+"/pypi/"+name+"/"+url.PathEscape(version)+"/json")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
		URLs []struct {
			Filename    string            `json:"filename"`
			URL         string            `json:"url"`
			PackageType string            `json:"packagetype"`
			Digests     map[string]string `json:"digests"`
		} `json:"urls"`
	}
	if err := json.Unmarshal(meta, &doc); err != nil {
		return nil, fmt.Errorf("reference: %s@%s: the registry's document is unusable", name, version)
	}
	rank := func(fn, kind string) int {
		switch {
		case kind == "bdist_wheel" && (strings.Contains(fn, "-py3-none-any.") || strings.Contains(fn, "-py2.py3-none-any.")):
			return 0
		case kind == "bdist_wheel" && strings.Contains(fn, "-none-any."):
			return 1
		case kind == "sdist" && (strings.HasSuffix(fn, ".tar.gz") || strings.HasSuffix(fn, ".zip")):
			return 2
		case kind == "bdist_wheel":
			return 3
		}
		return 9
	}
	best := -1
	for i, u := range doc.URLs {
		if r := rank(u.Filename, u.PackageType); r < 9 && len(u.Digests["sha256"]) == 64 &&
			(best < 0 || r < rank(doc.URLs[best].Filename, doc.URLs[best].PackageType)) {
			best = i
		}
	}
	if best < 0 {
		return nil, fmt.Errorf("%w: %s@%s has no wheel or sdist with a digest", ErrNotFound, name, version)
	}
	file := doc.URLs[best]
	reg, _ := url.Parse(f.Registry)
	u, err := url.Parse(file.URL)
	onRegistry := u != nil && (u.Host == reg.Host || reg.Host == "pypi.org" && u.Host == "files.pythonhosted.org")
	if err != nil || u.Scheme != reg.Scheme || u.User != nil || !onRegistry {
		return nil, fmt.Errorf("reference: %s@%s: %q is not on the registry", name, version, file.URL)
	}
	data, err := c.get(ctx, u.String())
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != strings.ToLower(file.Digests["sha256"]) {
		return nil, fmt.Errorf("%w: %s does not match its digest", ErrHashMismatch, file.Filename)
	}
	var files map[string][]byte
	switch {
	case strings.HasSuffix(file.Filename, ".whl") || strings.HasSuffix(file.Filename, ".zip"):
		files, err = readZip(data)
		if err == nil && strings.HasSuffix(file.Filename, ".zip") {
			files, err = stripTop(files)
		}
	default:
		files, err = readTarGz(data, "")
	}
	if err != nil {
		return nil, fmt.Errorf("reference: %s: %w", file.Filename, err)
	}
	src := fstest.MapFS{}
	total := 0
	for _, p := range slices.Sorted(func(yield func(string) bool) {
		for k := range files {
			if !yield(k) {
				return
			}
		}
	}) {
		if !strings.HasSuffix(p, ".py") && !strings.HasSuffix(p, ".pyi") || skipPython(p) {
			continue
		}
		if total += len(files[p]); total > maxNPMSource {
			break
		}
		src[p] = &fstest.MapFile{Data: files[p], Mode: 0o444}
	}
	// The distribution's own requirements give its imports of other
	// distributions their dependency nodes, so they are kept as external
	// references. A wheel or sdist states them only in its metadata.
	if req := requiresDist(files); len(req) > 0 {
		src["requirements.txt"] = &fstest.MapFile{Data: req, Mode: 0o444}
	}
	res, err := extract.Extract(ctx, extract.Options{FS: src}, python.Extractor{}, manifest.Extractor{})
	if err != nil {
		return nil, err
	}
	m := &GoModule{Path: name, Version: version, Hash: "sha256:" + hex.EncodeToString(sum[:]), Verified: VerifiedDigest,
		CheckedBy: file.Filename, Packages: []string{name}, Files: res.Files, Warnings: res.Warnings, Source: map[string][]byte{},
		Licence: pypiLicence(files)}
	for _, file := range m.Files {
		if b, err := fs.ReadFile(src, file.Path); err == nil {
			m.Source[file.Path] = b
		}
	}
	return m, nil
}

// requiresDist is a requirements file of the distribution's Requires-Dist
// headers (a wheel's *.dist-info/METADATA, an sdist's PKG-INFO), without
// optional extras' requirements and with environment markers dropped.
func requiresDist(files map[string][]byte) []byte {
	var meta []byte
	for _, p := range slices.Sorted(maps.Keys(files)) {
		dir, base := path.Split(p)
		if base == "METADATA" && strings.Count(dir, "/") == 1 && strings.HasSuffix(dir, ".dist-info/") || p == "PKG-INFO" {
			meta = files[p]
			break
		}
	}
	var out strings.Builder
	for _, line := range strings.Split(string(meta), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			break // the headers end; the description follows
		}
		req, ok := strings.CutPrefix(line, "Requires-Dist:")
		if !ok {
			continue
		}
		req, marker, _ := strings.Cut(req, ";")
		if strings.Contains(marker, "extra") {
			continue
		}
		req = strings.NewReplacer("(", "", ")", "").Replace(strings.TrimSpace(req))
		if req != "" && !strings.ContainsAny(req, "\n#") {
			out.WriteString(req + "\n")
		}
	}
	return []byte(out.String())
}

// skipPython leaves out a distribution's tests, build scripts and
// metadata, which are not its API.
func skipPython(p string) bool {
	base := path.Base(p)
	if base == "setup.py" || base == "conftest.py" || strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") {
		return true
	}
	for _, seg := range strings.Split(path.Dir(p), "/") {
		switch {
		case seg == "tests" || seg == "test" || seg == "testing" || seg == "docs" || seg == "examples" || seg == "benchmarks",
			strings.HasSuffix(seg, ".dist-info"), strings.HasSuffix(seg, ".egg-info"), strings.HasSuffix(seg, ".data"):
			return true
		}
	}
	return false
}

// readZip reads a zip archive in memory under the same rules as tarballs:
// regular files with clean relative paths, no case-folded duplicates, and
// the size and count limits.
func readZip(data []byte) (map[string][]byte, error) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	if len(r.File) > MaxArchiveFiles {
		return nil, fmt.Errorf("%w: over %d files", ErrTooLarge, MaxArchiveFiles)
	}
	out := map[string][]byte{}
	seen := map[string]bool{}
	var total uint64
	for _, f := range r.File {
		if strings.HasSuffix(f.Name, "/") && f.Mode().IsDir() {
			continue
		}
		name := f.Name
		if !f.Mode().IsRegular() || name == "" || path.Clean(name) != name || strings.HasPrefix(name, "/") ||
			strings.HasPrefix(name, "../") || name == ".." || strings.Contains(name, "\\") {
			return nil, fmt.Errorf("entry %q is not a regular file inside the archive", name)
		}
		if seen[strings.ToLower(name)] {
			return nil, fmt.Errorf("duplicate entry %q", name)
		}
		seen[strings.ToLower(name)] = true
		if total += f.UncompressedSize64; total > MaxArchiveBytes {
			return nil, fmt.Errorf("%w: unpacks to over %d bytes", ErrTooLarge, MaxArchiveBytes)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(rc, int64(f.UncompressedSize64)+1)) // #nosec G115 -- the running total above keeps each size within MaxArchiveBytes (100 MiB)
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		if uint64(len(b)) != f.UncompressedSize64 {
			return nil, fmt.Errorf("entry %q is not its declared size", name)
		}
		out[name] = b
	}
	return out, nil
}

// stripTop removes the one top directory a zipped sdist holds everything
// under.
func stripTop(files map[string][]byte) (map[string][]byte, error) {
	top := ""
	for p := range files {
		t, _, ok := strings.Cut(p, "/")
		if !ok || top != "" && t != top {
			return nil, errors.New("the sdist has no single top directory")
		}
		top = t
	}
	out := make(map[string][]byte, len(files))
	for p, b := range files {
		out[strings.TrimPrefix(p, top+"/")] = b
	}
	return out, nil
}
