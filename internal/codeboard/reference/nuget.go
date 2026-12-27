package reference

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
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
	"github.com/hyperspike/hagane/internal/codeboard/extract/csharp"
	"github.com/hyperspike/hagane/internal/codeboard/extract/xmldoc"
)

// NuGet packages hold compiled assemblies, not source
// (docs/decisions/reference-graphs.md, "C#"). Most published since 2019
// say where their source is: SourceLink writes the repository and commit
// into the package's .nuspec (<repository type="git" url="..." commit="..."/>).
// The fetcher reads that from the package, verified against the SHA-512
// nuget.org's catalog publishes for it, then fetches the source tree at
// that commit from GitHub and extracts its C# whole, tests and samples
// left out. Nothing is built or run.
//
// The trust chain: the package is verified by the registry's hash; the
// commit is the one its publisher recorded in it; the tree comes from the
// GitHub host over HTTPS, which serves that commit. GitHub's tarball has
// no published checksum, so the tree is not checked against the commit's
// hash; `verified` is "sourcelink" to say so. Repositories elsewhere than
// github.com are not fetched.

// VerifiedSourceLink: the package matched the registry's hash, and its
// source is the GitHub tree at the commit its nuspec names.
const VerifiedSourceLink = "sourcelink"

// DefaultNuGet is nuget.org's v3 service index.
const DefaultNuGet = "https://api.nuget.org/v3/index.json"

const (
	maxNuGetSourceGz  = 200 << 20 // a source tarball, compressed
	maxNuGetSource    = 48 << 20  // the C# kept from it
	maxSourceEntries  = 500_000
	maxSourceScanned  = 4 << 30 // bytes of entries scanned past
	defaultGitHubHost = "https://codeload.github.com"
)

// NuGetFetcher fetches NuGet packages' source through their SourceLink
// repository.
type NuGetFetcher struct {
	// Index is the v3 service index URL.
	Index string
	// GitHub is the tarball host (codeload.github.com; a stand-in in
	// tests).
	GitHub string
	HTTP   *http.Client
}

// NewNuGetFetcher builds a fetcher from cfg, or an error when NuGet
// fetching is off (it is unless CODEBOARD_REFERENCE_REGISTRIES lists
// nuget=, the service index URL).
func NewNuGetFetcher(cfg Config) (*NuGetFetcher, error) {
	if !cfg.Enabled(EcosystemNuGet) {
		return nil, errors.New("reference: fetching NuGet packages is off")
	}
	return &NuGetFetcher{Index: cfg.Registries[EcosystemNuGet], GitHub: defaultGitHubHost, HTTP: cfg.client(5 * time.Minute)}, nil
}

var (
	nugetID      = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	nugetVer     = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)
	githubRepo   = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
	gitCommitHex = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func (f *NuGetFetcher) getJSON(ctx context.Context, u string, v any) error {
	c := &CargoFetcher{HTTP: f.HTTP}
	b, err := c.get(ctx, u)
	if err != nil {
		return err
	}
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b { // registration pages are gzip-encoded
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return err
		}
		if b, err = io.ReadAll(io.LimitReader(zr, 32<<20)); err != nil {
			return err
		}
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("reference: %s: unusable JSON", u)
	}
	return nil
}

// resources reads the service index: the package content and registration
// base URLs.
func (f *NuGetFetcher) resources(ctx context.Context) (content, registration string, err error) {
	var idx struct {
		Resources []struct {
			ID   string `json:"@id"`
			Type string `json:"@type"`
		} `json:"resources"`
	}
	if err := f.getJSON(ctx, f.Index, &idx); err != nil {
		return "", "", err
	}
	for _, r := range idx.Resources {
		switch {
		case r.Type == "PackageBaseAddress/3.0.0" && content == "":
			content = r.ID
		case strings.HasPrefix(r.Type, "RegistrationsBaseUrl/3.6.0") && registration == "",
			r.Type == "RegistrationsBaseUrl/Versioned" && registration == "":
			registration = r.ID
		}
	}
	if content == "" || registration == "" {
		return "", "", errors.New("reference: the NuGet service index lacks package content or registrations")
	}
	return strings.TrimSuffix(content, "/") + "/", strings.TrimSuffix(registration, "/") + "/", nil
}

// sameHost reports whether u is an https URL on the index's host, or on
// api.nuget.org's own CDN hosts for nuget.org.
func (f *NuGetFetcher) sameHost(u string) bool {
	idx, err1 := url.Parse(f.Index)
	x, err2 := url.Parse(u)
	if err1 != nil || err2 != nil || x.User != nil || x.Scheme != idx.Scheme {
		return false
	}
	return x.Host == idx.Host || idx.Host == "api.nuget.org" && strings.HasSuffix(x.Host, ".nuget.org")
}

// Fetch fetches name at version and extracts its source.
func (f *NuGetFetcher) Fetch(ctx context.Context, name, version string) (*GoModule, error) {
	if !nugetID.MatchString(name) || strings.Contains(name, "..") || !nugetVer.MatchString(version) || strings.Contains(version, "..") {
		return nil, fmt.Errorf("reference: %q@%q is not a NuGet package version", name, version)
	}
	id, ver := strings.ToLower(name), strings.ToLower(version)
	content, registration, err := f.resources(ctx)
	if err != nil {
		return nil, err
	}
	var leaf struct {
		CatalogEntry string `json:"catalogEntry"`
	}
	if err := f.getJSON(ctx, registration+id+"/"+ver+".json", &leaf); err != nil {
		return nil, err
	}
	if !f.sameHost(leaf.CatalogEntry) {
		return nil, fmt.Errorf("reference: %s@%s: catalog entry %q is not on the registry", name, version, leaf.CatalogEntry)
	}
	var entry struct {
		PackageHash          string `json:"packageHash"`
		PackageHashAlgorithm string `json:"packageHashAlgorithm"`
	}
	if err := f.getJSON(ctx, leaf.CatalogEntry, &entry); err != nil {
		return nil, err
	}
	want, err := base64.StdEncoding.DecodeString(entry.PackageHash)
	if err != nil || !strings.EqualFold(entry.PackageHashAlgorithm, "SHA512") || len(want) != sha512.Size {
		return nil, fmt.Errorf("%w: %s@%s has no SHA-512 package hash", ErrNotFound, name, version)
	}
	c := &CargoFetcher{HTTP: f.HTTP}
	pkg, err := c.get(ctx, content+id+"/"+ver+"/"+id+"."+ver+".nupkg")
	if err != nil {
		return nil, err
	}
	if sum := sha512.Sum512(pkg); !bytes.Equal(sum[:], want) {
		return nil, fmt.Errorf("%w: %s.%s.nupkg does not match its catalog hash", ErrHashMismatch, id, ver)
	}
	files, err := readZip(pkg)
	if err != nil {
		return nil, fmt.Errorf("reference: %s.%s.nupkg: %w", id, ver, err)
	}
	owner, repo, commit, err := nuspecSource(files)
	if err != nil {
		return nil, fmt.Errorf("%w: %s@%s: %v", ErrNotFound, name, version, err)
	}
	src, err := f.githubSource(ctx, owner, repo, commit, name)
	if err != nil {
		return nil, err
	}
	// The nuspec's dependencies give the package's uses of other packages
	// their dependency nodes, so they are kept as external references:
	// stated as a project at the root that covers every file kept.
	if proj := nuspecProject(files); proj != nil {
		src[name+".nuspec.csproj"] = &fstest.MapFile{Data: proj, Mode: 0o444}
	}
	res, err := extract.Extract(ctx, extract.Options{FS: src}, csharp.Extractor{}, xmldoc.Extractor{})
	if err != nil {
		return nil, err
	}
	sum := sha512.Sum512(pkg)
	m := &GoModule{Path: name, Version: version, Hash: "sha512:" + hex.EncodeToString(sum[:]), Verified: VerifiedSourceLink,
		CheckedBy: "github.com/" + owner + "/" + repo + "@" + commit, Files: res.Files, Warnings: res.Warnings, Source: map[string][]byte{},
		Licence: nuspecLicence(files)}
	nss := map[string]bool{}
	for _, file := range m.Files {
		for _, n := range file.Nodes {
			if n.Kind == "namespace" && n.QualifiedName != "" {
				nss[n.QualifiedName] = true
			}
		}
		if b, err := fs.ReadFile(src, file.Path); err == nil {
			m.Source[file.Path] = b
		}
	}
	for ns := range nss {
		m.Packages = append(m.Packages, ns)
	}
	slices.Sort(m.Packages)
	if len(m.Packages) == 0 {
		m.Packages = []string{name}
	}
	return m, nil
}

// nuspecSource reads the package's SourceLink repository: a github.com
// repository and a full commit hash.
func nuspecSource(files map[string][]byte) (owner, repo, commit string, err error) {
	for p, b := range files {
		if strings.Contains(p, "/") || !strings.HasSuffix(strings.ToLower(p), ".nuspec") {
			continue
		}
		var spec struct {
			Metadata struct {
				Repository struct {
					Type   string `xml:"type,attr"`
					URL    string `xml:"url,attr"`
					Commit string `xml:"commit,attr"`
				} `xml:"repository"`
			} `xml:"metadata"`
		}
		dec := xml.NewDecoder(bytes.NewReader(b))
		dec.Strict = false
		dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
		if err := dec.Decode(&spec); err != nil {
			return "", "", "", errors.New("unparsable nuspec")
		}
		r := spec.Metadata.Repository
		m := githubRepo.FindStringSubmatch(strings.TrimSpace(r.URL))
		commit := strings.ToLower(strings.TrimSpace(r.Commit))
		switch {
		case r.URL == "":
			return "", "", "", errors.New("its nuspec names no source repository")
		case m == nil:
			return "", "", "", fmt.Errorf("its source repository %q is not on github.com", r.URL)
		case !gitCommitHex.MatchString(commit):
			return "", "", "", errors.New("its nuspec names no source commit")
		}
		return m[1], m[2], commit, nil
	}
	return "", "", "", errors.New("the package has no nuspec")
}

// nuspecProject is an SDK project referencing the packages the nuspec
// depends on, in any target framework's group, at the versions (ranges)
// it states; nil when it names none.
func nuspecProject(files map[string][]byte) []byte {
	type dep struct {
		ID      string `xml:"id,attr"`
		Version string `xml:"version,attr"`
	}
	seen := map[string]string{}
	for p, b := range files {
		if strings.Contains(p, "/") || !strings.HasSuffix(strings.ToLower(p), ".nuspec") {
			continue
		}
		var spec struct {
			Metadata struct {
				Dependencies struct {
					Deps   []dep `xml:"dependency"`
					Groups []struct {
						Deps []dep `xml:"dependency"`
					} `xml:"group"`
				} `xml:"dependencies"`
			} `xml:"metadata"`
		}
		dec := xml.NewDecoder(bytes.NewReader(b))
		dec.Strict = false
		dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
		if dec.Decode(&spec) != nil {
			return nil
		}
		all := spec.Metadata.Dependencies.Deps
		for _, g := range spec.Metadata.Dependencies.Groups {
			all = append(all, g.Deps...)
		}
		for _, d := range all {
			if id := strings.TrimSpace(d.ID); nugetID.MatchString(id) {
				if _, ok := seen[id]; !ok || seen[id] == "" {
					seen[id] = strings.TrimSpace(d.Version)
				}
			}
		}
		break
	}
	if len(seen) == 0 {
		return nil
	}
	var out bytes.Buffer
	out.WriteString("<Project Sdk=\"Microsoft.NET.Sdk\">\n  <ItemGroup>\n")
	for _, id := range slices.Sorted(maps.Keys(seen)) {
		out.WriteString("    <PackageReference Include=\"")
		_ = xml.EscapeText(&out, []byte(id))
		out.WriteString("\" Version=\"")
		_ = xml.EscapeText(&out, []byte(seen[id]))
		out.WriteString("\" />\n")
	}
	out.WriteString("  </ItemGroup>\n</Project>\n")
	return out.Bytes()
}

// githubSource fetches the C# of owner/repo at commit. In a repository of
// many packages (dotnet/runtime), the package's own project, the
// directory of a <id>.csproj, is what is kept.
func (f *NuGetFetcher) githubSource(ctx context.Context, owner, repo, commit, id string) (fstest.MapFS, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.GitHub+"/"+owner+"/"+repo+"/tar.gz/"+commit, nil)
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
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("%w: github.com/%s/%s@%s", ErrNotFound, owner, repo, commit)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("reference: github.com/%s/%s@%s: %s", owner, repo, commit, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxNuGetSourceGz+1))
	if err != nil {
		return nil, fmt.Errorf("reference: %w", err)
	}
	if len(data) > maxNuGetSourceGz {
		return nil, fmt.Errorf("%w: github.com/%s/%s is over %d bytes compressed", ErrTooLarge, owner, repo, maxNuGetSourceGz)
	}
	var projects []string
	if _, err := readSourceTarGz(data, func(string) bool { return false }, func(p string) {
		// A ref/ project is a reference assembly: signatures, no bodies.
		if strings.EqualFold(path.Base(p), id+".csproj") && path.Base(path.Dir(p)) != "ref" {
			projects = append(projects, path.Dir(p))
		}
	}); err != nil {
		return nil, err
	}
	keep := keepCSharp
	if len(projects) > 0 {
		// The shortest path: src/X/X.csproj over a copy in a sample.
		slices.SortFunc(projects, func(a, b string) int { return len(a) - len(b) })
		dir := projects[0]
		keep = func(p string) bool { return (dir == "." || strings.HasPrefix(p, dir+"/")) && keepCSharp(p) }
	}
	return readSourceTarGz(data, keep, nil)
}

// keepCSharp keeps a repository's C# library sources: no tests, samples,
// benchmarks or build output.
func keepCSharp(p string) bool {
	if !strings.HasSuffix(p, ".cs") {
		return false
	}
	for _, seg := range strings.Split(path.Dir(p), "/") {
		l := strings.ToLower(seg)
		switch {
		case l == "test" || l == "tests" || l == "samples" || l == "sample" || l == "examples" || l == "benchmarks" ||
			l == "bin" || l == "obj" || l == "perf" || l == "docs",
			strings.HasSuffix(l, ".tests") || strings.HasSuffix(l, ".test") || strings.HasSuffix(l, ".benchmarks"),
			strings.HasSuffix(l, ".unittests") || strings.HasSuffix(l, ".specs"):
			return false
		}
	}
	return true
}

// readSourceTarGz reads the files keep accepts from a source tarball,
// under its one top directory. Unlike a registry archive, a repository may
// hold symlinks and the like: entries other than regular files are
// skipped, as are files keep refuses, without reading them into memory.
// Kept files must have clean paths; at most 48 MB of them are kept.
//
// seen, when set, is called with every regular file's path first, so a
// caller can choose what to keep by what the tree holds.
func readSourceTarGz(data []byte, keep func(string) bool, seen func(string)) (fstest.MapFS, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	out := fstest.MapFS{}
	folded := map[string]bool{}
	prefix := ""
	var kept, scanned int64
	for n := 0; ; n++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if n > maxSourceEntries {
			return nil, fmt.Errorf("%w: over %d entries", ErrTooLarge, maxSourceEntries)
		}
		if scanned += max(h.Size, 0); scanned > maxSourceScanned {
			return nil, fmt.Errorf("%w: over %d bytes", ErrTooLarge, int64(maxSourceScanned))
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // GitHub's tarballs open with the commit's pax header
		}
		if prefix == "" {
			top, _, _ := strings.Cut(h.Name, "/")
			if top == "" || top == "." || top == ".." {
				return nil, fmt.Errorf("entry %q is not under a top directory", h.Name)
			}
			prefix = top + "/"
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		rest, ok := strings.CutPrefix(h.Name, prefix)
		if !ok || rest == "" || path.Clean(rest) != rest || strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "../") ||
			strings.Contains(rest, "\\") {
			continue
		}
		if seen != nil {
			seen(rest)
		}
		if !keep(rest) {
			continue
		}
		fold := strings.ToLower(rest)
		if folded[fold] {
			continue
		}
		folded[fold] = true
		if kept += h.Size; kept > maxNuGetSource {
			return out, nil // the rest is left out, as for npm's limit
		}
		b, err := io.ReadAll(io.LimitReader(tr, h.Size+1))
		if err != nil {
			return nil, err
		}
		if int64(len(b)) != h.Size {
			return nil, fmt.Errorf("entry %q is not its declared size", rest)
		}
		out[rest] = &fstest.MapFile{Data: b, Mode: 0o444}
	}
}
