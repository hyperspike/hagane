package reference

import (
	"context"
	"crypto/sha1" //nolint:gosec // Maven Central publishes SHA-1 for older artifacts; see Fetch.
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/java"
	"github.com/hyperspike/hagane/internal/codeboard/extract/xmldoc"
)

// VerifiedChecksum: the archive matched the checksum file the repository
// publishes beside it (CheckedBy names the algorithm).
const VerifiedChecksum = "checksum"

// DefaultMavenCentral is Maven Central's repository root.
const DefaultMavenCentral = "https://repo1.maven.org/maven2"

// MavenFetcher fetches an artifact's -sources.jar from a Maven repository
// layout (Central, or a mirror of it), verified against the checksum file
// published beside it, and extracts its Java and Kotlin sources whole.
// Nothing is compiled or run.
//
// Central has no checksum database or index the way Go and crates.io
// have: the checksum comes from the same host as the jar, so it guards
// the transfer, not the publisher. SHA-512 and SHA-256 are taken where
// Central has them (artifacts published since 2024), SHA-1 otherwise.
// PGP signatures (.asc) are not checked: Central requires them, but has
// no trust path from a signing key to the groupId's owner.
type MavenFetcher struct {
	Repository string
	HTTP       *http.Client

	mu   sync.Mutex
	poms map[string]*pomXML // ResolveBOM's POMs, by group:artifact:version
}

// NewMavenFetcher builds a fetcher from cfg, or an error when Maven
// fetching is off (it is unless CODEBOARD_REFERENCE_REGISTRIES lists
// maven=).
func NewMavenFetcher(cfg Config) (*MavenFetcher, error) {
	if !cfg.Enabled(EcosystemMaven) {
		return nil, errors.New("reference: fetching Maven artifacts is off")
	}
	return &MavenFetcher{Repository: cfg.Registries[EcosystemMaven], HTTP: cfg.client(2 * time.Minute)}, nil
}

var (
	mavenID      = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	mavenVersion = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]*$`)
)

// mavenChecksums are the checksum files tried, strongest first.
var mavenChecksums = []struct {
	ext string
	new func() hash.Hash
}{{"sha512", sha512.New}, {"sha256", sha256.New}, {"sha1", sha1.New}}

// Fetch downloads name ("groupId:artifactId") at version and extracts it.
func (f *MavenFetcher) Fetch(ctx context.Context, name, version string) (*GoModule, error) {
	group, artifact, ok := strings.Cut(name, ":")
	if !ok || !mavenID.MatchString(group) || !mavenID.MatchString(artifact) || strings.Contains(group, "..") ||
		!mavenVersion.MatchString(version) || strings.Contains(version, "..") {
		return nil, fmt.Errorf("reference: %q@%q is not a Maven artifact version", name, version)
	}
	file := artifact + "-" + version + "-sources.jar"
	data, algo, sum, err := f.verified(ctx, group, artifact, version, file)
	if err != nil {
		return nil, err
	}
	files, err := readZip(data)
	if err != nil {
		return nil, fmt.Errorf("reference: %s: %w", file, err)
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
		if !strings.HasSuffix(p, ".java") && !strings.HasSuffix(p, ".kt") || skipJVM(p) {
			continue
		}
		if total += len(files[p]); total > maxNPMSource {
			break
		}
		src[p] = &fstest.MapFile{Data: files[p], Mode: 0o444}
	}
	// The POM's dependencies give the artifact's imports of other
	// artifacts their dependency nodes, so they are kept as external
	// references. A sources jar carries no POM; the one published beside
	// it is checked as the jar is. An artifact without one keeps its code.
	pom, _, _, err := f.verified(ctx, group, artifact, version, artifact+"-"+version+".pom")
	switch {
	case err == nil && len(pom) <= maxPOMBytes:
		src["pom.xml"] = &fstest.MapFile{Data: pom, Mode: 0o444}
	case err != nil && !errors.Is(err, ErrNotFound):
		return nil, err
	}
	res, err := extract.Extract(ctx, extract.Options{FS: src}, java.Extractor{}, xmldoc.Extractor{})
	if err != nil {
		return nil, err
	}
	m := &GoModule{Path: name, Version: version, Hash: algo + ":" + sum, Verified: VerifiedChecksum, CheckedBy: algo,
		Files: res.Files, Warnings: res.Warnings, Source: map[string][]byte{}}
	if pom != nil {
		m.Licence = pomLicence(pom)
	}
	// Packages are the Java packages the artifact declares: its package
	// index (docs/decisions/package-manifests.md, "Code to dependency").
	pkgs := map[string]bool{}
	for _, file := range m.Files {
		for _, n := range file.Nodes {
			if n.Kind == "package" {
				pkgs[n.Name] = true
			}
		}
		if b, err := fs.ReadFile(src, file.Path); err == nil {
			m.Source[file.Path] = b
		}
	}
	m.Packages = slices.Sorted(func(yield func(string) bool) {
		for p := range pkgs {
			if !yield(p) {
				return
			}
		}
	})
	if len(m.Packages) == 0 {
		m.Packages = []string{name}
	}
	return m, nil
}

// verified downloads file from the version's directory and checks it
// against the strongest checksum file published beside it.
func (f *MavenFetcher) verified(ctx context.Context, group, artifact, version, file string) (data []byte, algo, sum string, err error) {
	u := f.Repository + "/" + strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/" + version + "/" + file
	c := &CargoFetcher{HTTP: f.HTTP}
	if data, err = c.get(ctx, u); err != nil {
		return nil, "", "", err
	}
	for _, ck := range mavenChecksums {
		b, err := c.get(ctx, u+"."+ck.ext)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, "", "", err
		}
		h := ck.new()
		h.Write(data)
		got := hex.EncodeToString(h.Sum(nil))
		// The file holds the hex digest, sometimes followed by a file name.
		fields := strings.Fields(string(b))
		if len(fields) == 0 || len(fields[0]) != len(got) || !strings.EqualFold(fields[0], got) {
			return nil, "", "", fmt.Errorf("%w: %s does not match its .%s", ErrHashMismatch, file, ck.ext)
		}
		return data, ck.ext, got, nil
	}
	return nil, "", "", fmt.Errorf("%w: %s has no checksum file", ErrNotFound, file)
}

// skipJVM leaves out a sources jar's metadata and any tests or samples it
// ships.
func skipJVM(p string) bool {
	for _, seg := range strings.Split(path.Dir(p), "/") {
		switch seg {
		case "META-INF", "test", "tests", "samples", "examples", "jvmTest", "commonTest":
			return true
		}
	}
	return false
}
