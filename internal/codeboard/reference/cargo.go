package reference

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"testing/fstest"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/manifest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rust"
)

// VerifiedIndex: the archive's SHA-256 matched the registry index's cksum.
const VerifiedIndex = "index"

// userAgent names the reference worker to registries.
const userAgent = "codeboard-reference"

// CargoFetcher fetches crates from crates.io (or a mirror of its static
// files and sparse index), verifies each against the index's checksum,
// and extracts the crate whole: a crate is one unit.
type CargoFetcher struct {
	// Static serves /crates/{name}/{name}-{version}.crate; Index is the
	// sparse index (https://index.crates.io).
	Static, Index string
	HTTP          *http.Client
}

// DefaultCargoIndex is crates.io's sparse index.
const DefaultCargoIndex = "https://index.crates.io"

// NewCargoFetcher builds a fetcher from cfg, or an error when Cargo
// fetching is off. The index is crates.io's for the default registry, and
// CODEBOARD_REFERENCE_CARGO_INDEX's otherwise.
func NewCargoFetcher(cfg Config) (*CargoFetcher, error) {
	if !cfg.Enabled(EcosystemCargo) {
		return nil, errors.New("reference: fetching crates is off")
	}
	index := cfg.CargoIndex
	if index == "" {
		index = DefaultCargoIndex
	}
	return &CargoFetcher{Static: cfg.Registries[EcosystemCargo], Index: index, HTTP: cfg.client(2 * time.Minute)}, nil
}

// indexPath is a crate's file in the sparse index (Cargo's layout).
func indexPath(name string) string {
	n := strings.ToLower(name)
	switch len(n) {
	case 1:
		return "1/" + n
	case 2:
		return "2/" + n
	case 3:
		return "3/" + n[:1] + "/" + n
	}
	return n[:2] + "/" + n[2:4] + "/" + n
}

// Fetch downloads name@version, checks its SHA-256 against the index and
// extracts its Rust sources. Only src/ and the manifest are read; tests,
// examples, benches and build scripts are not, and nothing is run.
func (f *CargoFetcher) Fetch(ctx context.Context, name, version string) (*GoModule, error) {
	if !extract.DependencyName(name) || strings.ContainsAny(name, "/\\") || strings.ContainsAny(version, "/\\ ") || version == "" {
		return nil, fmt.Errorf("reference: %q@%q is not a crate version", name, version)
	}
	sum, err := f.checksum(ctx, name, version)
	if err != nil {
		return nil, err
	}
	data, err := f.get(ctx, f.Static+"/crates/"+name+"/"+name+"-"+version+".crate")
	if err != nil {
		return nil, err
	}
	got := sha256.Sum256(data)
	if hex.EncodeToString(got[:]) != sum {
		return nil, fmt.Errorf("%w: %s@%s is sha256 %x, the index records %s", ErrHashMismatch, name, version, got, sum)
	}
	files, err := readTarGz(data, name+"-"+version+"/")
	if err != nil {
		return nil, fmt.Errorf("reference: %s@%s: %w", name, version, err)
	}
	m := &GoModule{Path: name, Version: version, Hash: "sha256:" + sum, Verified: VerifiedIndex, CheckedBy: f.Index}
	src := fstest.MapFS{}
	for p, b := range files {
		if p == "Cargo.toml" || strings.HasPrefix(p, "src/") && strings.HasSuffix(p, ".rs") {
			src[p] = &fstest.MapFile{Data: b, Mode: 0o444}
		}
	}
	if _, ok := src["Cargo.toml"]; !ok {
		return nil, fmt.Errorf("reference: %s@%s has no Cargo.toml", name, version)
	}
	// Cargo.toml's dependencies give the crate's uses of other crates
	// their dependency nodes, so they are kept as external references.
	res, err := extract.Extract(ctx, extract.Options{FS: src}, rust.Extractor{}, manifest.Extractor{})
	if err != nil {
		return nil, err
	}
	m.Packages = []string{name}
	m.Files, m.Warnings = res.Files, res.Warnings
	m.Licence = cargoLicence(files["Cargo.toml"])
	m.Source = map[string][]byte{}
	for _, file := range m.Files {
		if b, err := fs.ReadFile(src, file.Path); err == nil {
			m.Source[file.Path] = b
		}
	}
	return m, nil
}

// checksum is the index's cksum for name@version.
func (f *CargoFetcher) checksum(ctx context.Context, name, version string) (string, error) {
	data, err := f.get(ctx, f.Index+"/"+indexPath(name))
	if err != nil {
		return "", err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var e struct {
			Name  string `json:"name"`
			Vers  string `json:"vers"`
			Cksum string `json:"cksum"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil || !strings.EqualFold(e.Name, name) || e.Vers != version {
			continue
		}
		if len(e.Cksum) != 64 {
			return "", fmt.Errorf("reference: the index's checksum of %s@%s is malformed", name, version)
		}
		return strings.ToLower(e.Cksum), nil
	}
	return "", fmt.Errorf("%w: %s@%s is not in the index", ErrNotFound, name, version)
}

func (f *CargoFetcher) get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	c := f.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reference: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return nil, fmt.Errorf("%w: %s", ErrNotFound, url)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("reference: %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxArchiveBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reference: %w", err)
	}
	if len(data) > MaxArchiveBytes {
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrTooLarge, url, MaxArchiveBytes)
	}
	return data, nil
}

// readTarGz reads a gzipped tar archive in memory: every entry under
// prefix (with prefix "", under the first entry's top directory, which
// npm tarballs name freely), regular files only (directories skipped;
// links, devices and the rest refused), clean relative paths, no
// duplicates that differ only in case, and at most MaxArchiveFiles files
// and MaxArchiveBytes in all.
func readTarGz(data []byte, prefix string) (map[string][]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	out := map[string][]byte{}
	seen := map[string]bool{}
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeXGlobalHeader:
			continue
		case tar.TypeReg:
		default:
			return nil, fmt.Errorf("entry %q is not a regular file", h.Name)
		}
		if prefix == "" {
			top, _, ok := strings.Cut(h.Name, "/")
			if !ok || top == "" || top == "." || top == ".." {
				return nil, fmt.Errorf("entry %q is not under a top directory", h.Name)
			}
			prefix = top + "/"
		}
		rest, ok := strings.CutPrefix(h.Name, prefix)
		if !ok || rest == "" || path.Clean(rest) != rest || strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "../") ||
			rest == ".." || strings.Contains(rest, "\\") {
			return nil, fmt.Errorf("entry %q is outside %s", h.Name, prefix)
		}
		fold := strings.ToLower(rest)
		if seen[fold] {
			return nil, fmt.Errorf("duplicate entry %q", rest)
		}
		seen[fold] = true
		if len(out) >= MaxArchiveFiles {
			return nil, fmt.Errorf("%w: over %d files", ErrTooLarge, MaxArchiveFiles)
		}
		if total += h.Size; h.Size < 0 || total > MaxArchiveBytes {
			return nil, fmt.Errorf("%w: unpacks to over %d bytes", ErrTooLarge, MaxArchiveBytes)
		}
		b, err := io.ReadAll(io.LimitReader(tr, h.Size+1))
		if err != nil {
			return nil, err
		}
		if int64(len(b)) != h.Size {
			return nil, fmt.Errorf("entry %q is not its declared size", rest)
		}
		out[rest] = b
	}
}
