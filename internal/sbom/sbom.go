// Package sbom writes a repository's dependencies, as its code graph
// found them in manifests and lockfiles, as a software bill of materials:
// CycloneDX 1.6 or SPDX 2.3, in JSON (docs/design/sbom.md).
//
// The output is deterministic for the same input: components are sorted,
// and the document's identity comes from the repo, commit and format.
package sbom

import (
	"crypto/sha1" // #nosec G505 -- a name-based UUID is version 5, SHA-1 by RFC 9562
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Doc is what an SBOM describes.
type Doc struct {
	// Repo is owner/name; Ref and Commit the branch and its graph's head.
	Repo, Ref, Commit string
	// URL is the repo's page on the forge, for SPDX's namespace and the
	// root component.
	URL string
	// Created is when the graph was built, so the same graph gives the
	// same document.
	Created time.Time
	// Tool is Hagane's version.
	Tool string
	Deps []Dep
	// Edges say Deps[i] depends on Deps[j], by Key.
	Edges []Edge
	// Vulns are the advisories that match its dependencies, for VEX;
	// Truncated says there were more than it lists.
	Vulns     []Vuln
	Truncated bool
}

// Dep is one dependency.
type Dep struct {
	Key, Ecosystem, Name string
	Direct               bool
	Scopes               []string
	Versions             []string
	VersionFrom          string
	Checksums            map[string]string
	Registry             string
	// Licences are SPDX expressions by version: what the version
	// declares, as the reference worker read it. One not there isn't
	// known.
	Licences map[string]string
	// Manifests are the repo's manifests that declare it.
	Manifests []string
}

// Edge says From depends on To, by Dep.Key.
type Edge struct{ From, To string }

// component is one version of a dependency, or a dependency with no
// version known.
type component struct {
	ref, name, version, purl string
	// licence is the version's declared SPDX expression, or "".
	licence string
	dep     *Dep
	hashes  []Hash
}

// Hash is a checksum in an SBOM's terms: an algorithm and lowercase hex.
type Hash struct{ Alg, Hex string }

// components are the doc's components, sorted by purl, and each
// dependency key's components.
func (d *Doc) components() ([]component, map[string][]int) {
	var out []component
	for i := range d.Deps {
		dep := &d.Deps[i]
		versions := dep.Versions
		if len(versions) == 0 {
			versions = []string{""}
		}
		for _, v := range versions {
			p := PURL(dep.Ecosystem, dep.Name, v)
			c := component{ref: p, name: dep.Name, version: v, purl: p, dep: dep, licence: dep.Licences[v]}
			if h, ok := ParseChecksum(dep.Ecosystem, dep.Checksums[v]); ok && v != "" {
				c.hashes = []Hash{h}
			}
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b component) int { return strings.Compare(a.purl, b.purl) })
	out = slices.CompactFunc(out, func(a, b component) bool { return a.purl == b.purl })
	byKey := map[string][]int{}
	for i, c := range out {
		byKey[c.dep.Key] = append(byKey[c.dep.Key], i)
	}
	return out, byKey
}

// Scope is CycloneDX's scope for a dependency: excluded when only BOMs
// and parents name it (they manage versions and ship no code), optional
// when it's only for development or the build, else required.
func Scope(d *Dep) string {
	if len(d.Scopes) == 0 {
		return "required"
	}
	allIn := func(set ...string) bool {
		for _, s := range d.Scopes {
			if !slices.Contains(set, s) {
				return false
			}
		}
		return true
	}
	switch {
	case allIn("managed", "parent", "import"):
		return "excluded"
	case allIn("dev", "build", "test", "provided", "managed", "parent", "import"):
		return "optional"
	}
	return "required"
}

// PURL is the package URL of a dependency version
// (https://github.com/package-url/purl-spec); without a version when v is "".
func PURL(eco, name, v string) string {
	typ, ns, n := "", "", name
	switch eco {
	case "go":
		typ = "golang"
		if i := strings.LastIndex(name, "/"); i >= 0 {
			ns, n = name[:i], name[i+1:]
		}
	case "cargo":
		typ = "cargo"
	case "npm":
		typ = "npm"
		if strings.HasPrefix(name, "@") {
			if i := strings.Index(name, "/"); i > 0 {
				ns, n = name[:i], name[i+1:]
			}
		}
	case "pypi":
		typ = "pypi"
		n = strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(name))
	case "maven":
		typ = "maven"
		if g, a, ok := strings.Cut(name, ":"); ok {
			ns, n = g, a
		}
	case "nuget":
		typ = "nuget"
	default:
		typ = "generic"
	}
	var b strings.Builder
	b.WriteString("pkg:" + typ + "/")
	if ns != "" {
		for _, seg := range strings.Split(ns, "/") {
			if seg != "" {
				b.WriteString(escape(seg) + "/")
			}
		}
	}
	b.WriteString(escape(n))
	if v != "" {
		b.WriteString("@" + escape(v))
	}
	return b.String()
}

// escape percent-encodes all but the unreserved characters.
func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// ParseChecksum reads a lockfile's checksum as an algorithm and hex:
// "sha256:<hex>" (pip, uv, Poetry), an SRI "sha512-<base64>" (npm),
// Cargo.lock's bare SHA-256 hex, and NuGet's base64 SHA-512. Go's "h1:"
// hashes a module's tree, not a file, and is left out, as is anything
// else.
func ParseChecksum(eco, s string) (Hash, bool) {
	s = strings.TrimSpace(s)
	algs := map[string]string{"sha1": "SHA-1", "sha256": "SHA-256", "sha384": "SHA-384", "sha512": "SHA-512"}
	size := map[string]int{"SHA-1": 20, "SHA-256": 32, "SHA-384": 48, "SHA-512": 64}
	hexOf := func(alg, h string) (Hash, bool) {
		b, err := hex.DecodeString(strings.ToLower(h))
		if err != nil || len(b) != size[alg] {
			return Hash{}, false
		}
		return Hash{alg, hex.EncodeToString(b)}, true
	}
	b64Of := func(alg, h string) (Hash, bool) {
		b, err := base64.StdEncoding.DecodeString(h)
		if err != nil || len(b) != size[alg] {
			return Hash{}, false
		}
		return Hash{alg, hex.EncodeToString(b)}, true
	}
	if a, h, found := strings.Cut(s, ":"); found {
		if alg, known := algs[strings.ToLower(a)]; known {
			return hexOf(alg, h)
		}
		return Hash{}, false
	}
	if a, h, found := strings.Cut(s, "-"); found {
		if alg, known := algs[strings.ToLower(a)]; known {
			return b64Of(alg, h)
		}
	}
	switch eco {
	case "cargo":
		return hexOf("SHA-256", s)
	case "nuget":
		return b64Of("SHA-512", s)
	}
	return Hash{}, false
}

// serial is the document's id: the same repo, commit and format give the
// same one.
func (d *Doc) serial(format string) uuid.UUID {
	return uuid.NewHash(sha1.New(), uuid.NameSpaceURL, []byte(d.URL+"@"+d.Commit+"#"+format), 5) // #nosec G401 -- a name-based UUID is version 5, SHA-1 by RFC 9562
}
