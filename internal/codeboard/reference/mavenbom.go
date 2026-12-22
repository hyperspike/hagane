package reference

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Maven BOMs and parents (docs/decisions/package-manifests.md, "BOMs and
// parents"): an artifact a POM or Gradle build declares without a version
// takes it from an imported BOM (<scope>import</scope>, Gradle
// platform()) or a parent POM outside the corpus (spring-boot-starter-
// parent). Those are published POMs, so the reference worker reads them:
// each POM's <dependencyManagement>, through its own parents and the BOMs
// it imports, with ${...} interpolated from the properties along the way.
//
// Precedence follows Maven's model building: a POM's own managed entries
// (merged over its parents', child first) win over those of the BOMs it
// imports, which win in declaration order.

// EcosystemMavenBOM is a BOM's fetch state in reference_fetches.
const EcosystemMavenBOM = "mavenbom"

const (
	maxBOMPOMs  = 128 // POMs read for one BOM, parents and imports included
	// maxPOMCache bounds the POMs a fetcher keeps between BOMs, which share
	// parents and imports (Spring Boot's reads 57).
	maxPOMCache = 1024
	maxBOMDepth = 10
	maxPOMBytes = 4 << 20
)

// BOM is the versions a BOM or parent POM manages, by groupId:artifactId.
type BOM struct {
	Name, Version string
	Managed       map[string]string
	// POMs is how many POMs were read.
	POMs int
}

type pomXML struct {
	GroupID    string `xml:"groupId"`
	ArtifactID string `xml:"artifactId"`
	Version    string `xml:"version"`
	Parent     struct {
		GroupID    string `xml:"groupId"`
		ArtifactID string `xml:"artifactId"`
		Version    string `xml:"version"`
	} `xml:"parent"`
	Properties struct {
		Entries []struct {
			XMLName xml.Name
			Value   string `xml:",chardata"`
		} `xml:",any"`
	} `xml:"properties"`
	Managed []struct {
		GroupID    string `xml:"groupId"`
		ArtifactID string `xml:"artifactId"`
		Version    string `xml:"version"`
		Scope      string `xml:"scope"`
		Type       string `xml:"type"`
	} `xml:"dependencyManagement>dependencies>dependency"`
}

// model is a POM with its parents merged: properties and managed entries,
// child over parent, and the imports still to apply.
type model struct {
	group, version string
	props          map[string]string
	// managed and imports are group, artifact and version as written,
	// parents' first: Maven interpolates after inheritance, so a child's
	// property applies to its parents' entries too.
	managed [][3]string
	imports [][3]string
}

type bomReader struct {
	f    *MavenFetcher
	read int
}

// ResolveBOM reads name ("groupId:artifactId") at version and returns the
// versions it manages.
func (f *MavenFetcher) ResolveBOM(ctx context.Context, name, version string) (*BOM, error) {
	g, a, ok := strings.Cut(name, ":")
	if !ok {
		return nil, fmt.Errorf("reference: %q is not groupId:artifactId", name)
	}
	r := &bomReader{f: f}
	managed, err := r.managed(ctx, g, a, version, 0)
	if err != nil {
		return nil, err
	}
	return &BOM{Name: name, Version: version, Managed: managed, POMs: r.read}, nil
}

// managed is what the POM g:a:v manages, its imports applied.
func (r *bomReader) managed(ctx context.Context, g, a, v string, depth int) (map[string]string, error) {
	m, err := r.model(ctx, g, a, v, depth)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range m.managed { // later (the child's) entries override
		if v := m.interp(c[2]); v != "" && !strings.Contains(v, "${") {
			out[m.interp(c[0])+":"+m.interp(c[1])] = v
		}
	}
	for _, im := range m.imports {
		ig, ia, iv := m.interp(im[0]), m.interp(im[1]), m.interp(im[2])
		sub, err := r.managed(ctx, ig, ia, iv, depth+1)
		if err != nil {
			return nil, fmt.Errorf("%s:%s:%s imports %s:%s:%s: %w", g, a, v, ig, ia, iv, err)
		}
		for k, sv := range sub {
			if _, ok := out[k]; !ok {
				out[k] = sv
			}
		}
	}
	return out, nil
}

// model reads g:a:v and its parents.
func (r *bomReader) model(ctx context.Context, g, a, v string, depth int) (*model, error) {
	if depth > maxBOMDepth {
		return nil, errors.New("reference: BOM parents and imports nest too deep")
	}
	p, err := r.pom(ctx, g, a, v)
	if err != nil {
		return nil, err
	}
	m := &model{props: map[string]string{}}
	if p.Parent.ArtifactID != "" {
		pm, err := r.model(ctx, p.Parent.GroupID, p.Parent.ArtifactID, p.Parent.Version, depth+1)
		if err != nil {
			return nil, fmt.Errorf("parent of %s:%s:%s: %w", g, a, v, err)
		}
		m = pm
	}
	m.group, m.version = firstNonEmpty(p.GroupID, p.Parent.GroupID), firstNonEmpty(p.Version, p.Parent.Version)
	m.props["project.parent.version"] = p.Parent.Version
	m.props["project.parent.groupId"] = p.Parent.GroupID
	m.props["project.version"], m.props["pom.version"], m.props["version"] = m.version, m.version, m.version
	m.props["project.groupId"], m.props["pom.groupId"] = m.group, m.group
	m.props["project.artifactId"] = a
	for _, e := range p.Properties.Entries {
		m.props[e.XMLName.Local] = strings.TrimSpace(e.Value)
	}
	var imports [][3]string
	for _, d := range p.Managed {
		c := [3]string{strings.TrimSpace(d.GroupID), strings.TrimSpace(d.ArtifactID), strings.TrimSpace(d.Version)}
		if strings.TrimSpace(d.Scope) == "import" && strings.TrimSpace(d.Type) == "pom" {
			imports = append(imports, c)
			continue
		}
		m.managed = append(m.managed, c)
	}
	// The child's imports come before its parents'.
	m.imports = append(imports, m.imports...)
	return m, nil
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

var bomProp = regexp.MustCompile(`\$\{([^}]+)\}`)

func (m *model) interp(s string) string {
	for range 8 {
		next := bomProp.ReplaceAllStringFunc(s, func(x string) string {
			if v, ok := m.props[x[2:len(x)-1]]; ok {
				return v
			}
			return x
		})
		if next == s {
			break
		}
		s = next
	}
	return s
}

// pom fetches and parses g:a:v's POM, verified like a sources jar.
func (r *bomReader) pom(ctx context.Context, g, a, v string) (*pomXML, error) {
	id := g + ":" + a + ":" + v
	f := r.f
	f.mu.Lock()
	p, ok := f.poms[id]
	f.mu.Unlock()
	if ok {
		return p, nil
	}
	if !mavenID.MatchString(g) || !mavenID.MatchString(a) || strings.Contains(g, "..") ||
		!mavenVersion.MatchString(v) || strings.Contains(v, "..") {
		return nil, fmt.Errorf("reference: %q is not a Maven POM", id)
	}
	if r.read++; r.read > maxBOMPOMs {
		return nil, fmt.Errorf("%w: over %d POMs", ErrTooLarge, maxBOMPOMs)
	}
	data, _, _, err := r.f.verified(ctx, g, a, v, a+"-"+v+".pom")
	if err != nil {
		return nil, err
	}
	if len(data) > maxPOMBytes {
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrTooLarge, id, maxPOMBytes)
	}
	p = &pomXML{}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	if err := dec.Decode(p); err != nil {
		return nil, fmt.Errorf("reference: %s: unparsable POM: %w", id, err)
	}
	f.mu.Lock()
	if f.poms == nil || len(f.poms) >= maxPOMCache {
		f.poms = map[string]*pomXML{}
	}
	f.poms[id] = p
	f.mu.Unlock()
	return p, nil
}
