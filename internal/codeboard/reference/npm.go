package reference

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/jsondoc"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
)

// VerifiedIntegrity: the tarball's SHA-512 matched the registry's
// integrity hash for the version.
const VerifiedIntegrity = "integrity"

// maxNPMSource bounds the source extracted from one package.
const maxNPMSource = 32 << 20

// NPMFetcher fetches packages from an npm registry, verified against the
// integrity hash the registry publishes for the version, and extracts
// them whole: the type declarations when the package ships them, its
// sources otherwise. Nothing is installed or run.
type NPMFetcher struct {
	Registry string
	HTTP     *http.Client
}

// NewNPMFetcher builds a fetcher from cfg, or an error when npm fetching
// is off (it is unless CODEBOARD_REFERENCE_REGISTRIES lists npm=).
func NewNPMFetcher(cfg Config) (*NPMFetcher, error) {
	if !cfg.Enabled(EcosystemNPM) {
		return nil, errors.New("reference: fetching npm packages is off")
	}
	return &NPMFetcher{Registry: cfg.Registries[EcosystemNPM], HTTP: cfg.client(2 * time.Minute)}, nil
}

var npmName = regexp.MustCompile(`^(@[A-Za-z0-9][A-Za-z0-9._~-]*/)?[A-Za-z0-9][A-Za-z0-9._~-]*$`)

// Fetch downloads name@version and extracts it.
func (f *NPMFetcher) Fetch(ctx context.Context, name, version string) (*GoModule, error) {
	if !npmName.MatchString(name) || len(name) > 214 || version == "" || strings.ContainsAny(version, "/\\ ?#%") {
		return nil, fmt.Errorf("reference: %q@%q is not an npm package version", name, version)
	}
	c := &CargoFetcher{HTTP: f.HTTP} // the shared HTTP getter
	meta, err := c.get(ctx, f.Registry+"/"+strings.Replace(name, "/", "%2f", 1)+"/"+url.PathEscape(version))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Version string `json:"version"`
		Dist    struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}
	if err := json.Unmarshal(meta, &doc); err != nil || doc.Version != version {
		return nil, fmt.Errorf("reference: %s@%s: the registry's version document is unusable", name, version)
	}
	want, err := sha512Integrity(doc.Dist.Integrity)
	if err != nil {
		return nil, fmt.Errorf("reference: %s@%s: %w", name, version, err)
	}
	// The tarball must come from the registry itself: its document is
	// not a reason to fetch from anywhere else.
	reg, _ := url.Parse(f.Registry)
	tb, err := url.Parse(doc.Dist.Tarball)
	if err != nil || tb.Scheme != reg.Scheme || tb.Host != reg.Host || tb.User != nil {
		return nil, fmt.Errorf("reference: %s@%s: tarball %q is not on the registry", name, version, doc.Dist.Tarball)
	}
	data, err := c.get(ctx, tb.String())
	if err != nil {
		return nil, err
	}
	if got := sha512.Sum512(data); base64.StdEncoding.EncodeToString(got[:]) != want {
		return nil, fmt.Errorf("%w: %s@%s does not match its integrity hash", ErrHashMismatch, name, version)
	}
	files, err := readTarGz(data, "")
	if err != nil {
		return nil, fmt.Errorf("reference: %s@%s: %w", name, version, err)
	}
	m, err := extractNPM(ctx, name, version, "sha512-"+want, files)
	if err == nil {
		m.Licence = npmLicence(files["package.json"])
	}
	return m, err
}

// sha512Integrity is the base64 SHA-512 of a Subresource Integrity value.
func sha512Integrity(sri string) (string, error) {
	for _, part := range strings.Fields(sri) {
		if h, ok := strings.CutPrefix(part, "sha512-"); ok {
			if b, err := base64.StdEncoding.DecodeString(h); err == nil && len(b) == sha512.Size {
				return h, nil
			}
		}
	}
	return "", errors.New("no sha512 integrity hash")
}

func npmSource(p string) bool {
	for _, ext := range []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"} {
		if strings.HasSuffix(p, ext) {
			return true
		}
	}
	return false
}

func isDeclaration(p string) bool {
	return strings.HasSuffix(p, ".d.ts") || strings.HasSuffix(p, ".d.mts") || strings.HasSuffix(p, ".d.cts")
}

// extractNPM extracts a package's files with the TypeScript extractor,
// and gives package.json a node listing the package's entry points as
// re-exports: "<subpath>::*" for "file:<entry>::*".
func extractNPM(ctx context.Context, name, version, hash string, files map[string][]byte) (*GoModule, error) {
	declarations := slices.ContainsFunc(slices.Collect(func(yield func(string) bool) {
		for p := range files {
			if !yield(p) {
				return
			}
		}
	}), isDeclaration)
	src := fstest.MapFS{}
	total := 0
	keys := make([]string, 0, len(files))
	for p := range files {
		keys = append(keys, p)
	}
	slices.Sort(keys)
	for _, p := range keys {
		if strings.Contains("/"+p, "/node_modules/") || !npmSource(p) || declarations && !isDeclaration(p) {
			continue
		}
		if total += len(files[p]); total > maxNPMSource {
			break
		}
		src[p] = &fstest.MapFile{Data: files[p], Mode: 0o444}
	}
	// package.json's dependencies give the package's imports of other
	// packages their dependency nodes, so they are kept as external
	// references.
	if b, ok := files["package.json"]; ok && len(b) <= maxNPMSource {
		src["package.json"] = &fstest.MapFile{Data: b, Mode: 0o444}
	}
	res, err := extract.Extract(ctx, extract.Options{FS: src}, typescript.Extractor{}, jsondoc.Extractor{})
	if err != nil {
		return nil, err
	}
	m := &GoModule{Path: name, Version: version, Hash: hash, Verified: VerifiedIntegrity, Packages: []string{name},
		Files: res.Files, Warnings: res.Warnings, Source: map[string][]byte{}}
	have := map[string]bool{}
	for _, file := range m.Files {
		have[file.Path] = true
		if b, err := fs.ReadFile(src, file.Path); err == nil {
			m.Source[file.Path] = b
		}
	}
	entries := npmEntries(files["package.json"], have)
	if len(entries) > 0 {
		list := make([]any, 0, len(entries))
		for _, sub := range slices.Sorted(func(yield func(string) bool) {
			for k := range entries {
				if !yield(k) {
					return
				}
			}
		}) {
			list = append(list, []any{sub + "::*", "file:" + entries[sub] + "::*"})
		}
		if !setReexports(m.Files, list) {
			m.Files = append(m.Files, codegraph.File{Path: "package.json", Language: "json", Nodes: []codegraph.Node{{
				Key: "package.json", Kind: "file", Name: "package.json", StartLine: 1, EndLine: 1,
				Attrs: map[string]any{"reexports": list}}}})
		}
	}
	return m, nil
}

// setReexports puts list on package.json's file node, when the
// extraction has one.
func setReexports(files []codegraph.File, list []any) bool {
	for i := range files {
		if files[i].Path != "package.json" {
			continue
		}
		for j := range files[i].Nodes {
			if n := &files[i].Nodes[j]; n.Key == "package.json" && n.Kind == "file" {
				if n.Attrs == nil {
					n.Attrs = map[string]any{}
				}
				n.Attrs["reexports"] = list
				return true
			}
		}
	}
	return false
}

// npmEntries maps the package's subpaths ("." for the package itself) to
// the extracted files that define them: package.json's exports (types,
// then import, module, default, require conditions), else types or
// typings, module, main and index.js; and, without exports, every file by
// its path without extension, as Node resolves "pkg/sub/file".
func npmEntries(pkgJSON []byte, have map[string]bool) map[string]string {
	var pj struct {
		Types, Typings, Module, Main string
		Exports                      json.RawMessage
	}
	_ = json.Unmarshal(pkgJSON, &pj)
	out := map[string]string{}
	find := func(p string) string {
		p = path.Clean(strings.TrimPrefix(p, "./"))
		cands := []string{p}
		base := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(p, ".js"), ".mjs"), ".cjs")
		cands = append(cands, base+".d.ts", base+".d.mts", base+".d.cts", base+".ts", base+".tsx", base+".js",
			p+"/index.d.ts", p+"/index.ts", p+"/index.js")
		for _, c := range cands {
			if have[c] {
				return c
			}
		}
		return ""
	}
	var target func(v any) string
	target = func(v any) string {
		switch x := v.(type) {
		case string:
			return x
		case []any:
			for _, e := range x {
				if t := target(e); t != "" {
					return t
				}
			}
		case map[string]any:
			for _, k := range []string{"types", "import", "module", "default", "require", "node"} {
				if t := target(x[k]); t != "" && find(t) != "" {
					return t
				}
			}
		}
		return ""
	}
	var exp any
	if len(pj.Exports) > 0 && json.Unmarshal(pj.Exports, &exp) == nil && exp != nil {
		subpaths, isMap := exp.(map[string]any)
		if isMap && slices.ContainsFunc(slices.Collect(func(yield func(string) bool) {
			for k := range subpaths {
				if !yield(k) {
					return
				}
			}
		}), func(k string) bool { return strings.HasPrefix(k, ".") }) {
			for k, v := range subpaths {
				if strings.Contains(k, "*") || !strings.HasPrefix(k, ".") {
					continue
				}
				sub := strings.TrimPrefix(strings.TrimPrefix(k, "./"), ".")
				if sub == "" {
					sub = "."
				}
				if f := find(target(v)); f != "" {
					out[sub] = f
				}
			}
		} else if f := find(target(exp)); f != "" {
			out["."] = f
		}
		return out
	}
	for _, e := range []string{pj.Types, pj.Typings, pj.Module, pj.Main, "index.js"} {
		if e == "" {
			continue
		}
		if f := find(e); f != "" {
			out["."] = f
			break
		}
	}
	for p := range have {
		sub := p
		for _, ext := range []string{".d.ts", ".d.mts", ".d.cts", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"} {
			if s, ok := strings.CutSuffix(p, ext); ok {
				sub = s
				break
			}
		}
		sub = strings.TrimSuffix(sub, "/index")
		if _, taken := out[sub]; !taken && sub != "index" {
			out[sub] = p
		}
	}
	return out
}
