package xmldoc

import (
	"encoding/xml"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Maven POMs (docs/decisions/package-manifests.md): a `project` node
// named groupId:artifactId imports what <dependencies> and
// <dependencyManagement> declare, with ${...} interpolated through the
// parent chain inside the corpus; a dependency on a project the corpus
// builds imports that project, and <parent> is inherits.

type pomDep struct {
	group, artifact, version, scope string
	line                            int
	managed                         bool
}

type pom struct {
	rel                      string
	group, artifact, version string
	line                     int
	parent                   struct {
		group, artifact, version, relPath string
		hasRel                            bool
		line                              int
	}
	props map[string]string
	deps  []pomDep
}

func parsePOM(rel string, src []byte) *pom {
	p := &pom{rel: rel, props: map[string]string{}}
	dec := newDecoder(src)
	var stack []string
	var text strings.Builder
	var cur *pomDep
	for {
		line, _ := dec.InputPos()
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			text.Reset()
			if t.Name.Local == "dependency" && len(stack) >= 2 && stack[len(stack)-2] == "dependencies" {
				switch at := strings.Join(stack, "/"); at {
				case "project/dependencies/dependency", "project/dependencyManagement/dependencies/dependency":
					p.deps = append(p.deps, pomDep{line: line, managed: strings.Contains(at, "dependencyManagement")})
					cur = &p.deps[len(p.deps)-1]
				}
			}
			if strings.Join(stack, "/") == "project/parent" {
				p.parent.line = line
			}
		case xml.CharData:
			text.Write(t)
		case xml.EndElement:
			v := strings.TrimSpace(text.String())
			at := strings.Join(stack, "/")
			switch {
			case at == "project/groupId":
				p.group = v
			case at == "project/artifactId":
				p.artifact, p.line = v, line
			case at == "project/version":
				p.version = v
			case at == "project/parent/groupId":
				p.parent.group = v
			case at == "project/parent/artifactId":
				p.parent.artifact = v
			case at == "project/parent/version":
				p.parent.version = v
			case at == "project/parent/relativePath":
				p.parent.relPath, p.parent.hasRel = v, true
			case len(stack) == 3 && stack[1] == "properties":
				p.props[stack[2]] = v
			case cur != nil && strings.HasSuffix(at, "/dependency/groupId"):
				cur.group = v
			case cur != nil && strings.HasSuffix(at, "/dependency/artifactId"):
				cur.artifact = v
			case cur != nil && strings.HasSuffix(at, "/dependency/version"):
				cur.version = v
			case cur != nil && strings.HasSuffix(at, "/dependency/scope"):
				cur.scope = v
			case cur != nil && strings.HasSuffix(at, "/dependencies/dependency"):
				cur = nil
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			text.Reset()
		}
	}
	if p.line == 0 {
		p.line = 1
	}
	return p
}

// mavenCorpus indexes the corpus's POMs.
type mavenCorpus struct {
	byPath   map[string]*pom
	byCoords map[string]*pom // groupId:artifactId -> first POM by path
}

func readMaven(fsys fs.FS, paths []string) *mavenCorpus {
	mc := &mavenCorpus{byPath: map[string]*pom{}, byCoords: map[string]*pom{}}
	for _, rel := range paths {
		if path.Base(rel) != "pom.xml" {
			continue
		}
		st, err := fs.Stat(fsys, rel)
		if err != nil || st.Size() > maxFile {
			continue
		}
		src, err := fs.ReadFile(fsys, rel)
		if err != nil {
			continue
		}
		mc.byPath[rel] = parsePOM(rel, src)
	}
	for _, rel := range paths {
		if p := mc.byPath[rel]; p != nil {
			if c := mc.coords(p); c != "" {
				if _, dup := mc.byCoords[c]; !dup {
					mc.byCoords[c] = p
				}
			}
		}
	}
	return mc
}

// parentOf is p's parent POM in the corpus: at relativePath (default
// ../pom.xml) when its artifactId matches, else by coordinates.
func (mc *mavenCorpus) parentOf(p *pom) *pom {
	if p.parent.artifact == "" {
		return nil
	}
	rp := "../pom.xml"
	if p.parent.hasRel {
		rp = p.parent.relPath
	}
	if rp != "" {
		t := path.Join(path.Dir(p.rel), strings.ReplaceAll(rp, `\`, "/"))
		if !strings.HasSuffix(t, ".xml") {
			t = path.Join(t, "pom.xml")
		}
		if q := mc.byPath[t]; q != nil && q != p && q.artifact == p.parent.artifact {
			return q
		}
	}
	if q := mc.byCoords[p.parent.group+":"+p.parent.artifact]; q != nil && q != p {
		return q
	}
	return nil
}

func (mc *mavenCorpus) groupOf(p *pom) string {
	if p.group != "" {
		return p.group
	}
	return p.parent.group
}

func (mc *mavenCorpus) coords(p *pom) string {
	g, a := mc.interp(p, mc.groupOf(p)), mc.interp(p, p.artifact)
	if g == "" || a == "" {
		return ""
	}
	return g + ":" + a
}

var mavenProp = regexp.MustCompile(`\$\{([^}]+)\}`)

// interp replaces ${...} from p's properties and model, then its
// parents'. What does not resolve stays.
func (mc *mavenCorpus) interp(p *pom, s string) string {
	for range 8 {
		if !strings.Contains(s, "${") {
			return s
		}
		next := mavenProp.ReplaceAllStringFunc(s, func(m string) string {
			if v, ok := mc.prop(p, m[2:len(m)-1]); ok {
				return v
			}
			return m
		})
		if next == s {
			return s
		}
		s = next
	}
	return s
}

func (mc *mavenCorpus) prop(p *pom, name string) (string, bool) {
	switch name {
	case "project.version", "pom.version", "version":
		if p.version != "" {
			return p.version, true
		}
		return p.parent.version, p.parent.version != ""
	case "project.groupId", "pom.groupId", "groupId":
		g := mc.groupOf(p)
		return g, g != ""
	case "project.artifactId", "pom.artifactId", "artifactId":
		return p.artifact, p.artifact != ""
	case "project.parent.version", "parent.version":
		return p.parent.version, p.parent.version != ""
	case "project.parent.groupId", "parent.groupId":
		return p.parent.group, p.parent.group != ""
	}
	seen := map[*pom]bool{}
	for q := p; q != nil && !seen[q]; q = mc.parentOf(q) {
		seen[q] = true
		if v, ok := q.props[name]; ok {
			return v, true
		}
	}
	return "", false
}

// managedVersion is the version the nearest <dependencyManagement> in
// p's parent chain gives coords.
func (mc *mavenCorpus) managedVersion(p *pom, coords string) string {
	seen := map[*pom]bool{}
	for q := p; q != nil && !seen[q]; q = mc.parentOf(q) {
		seen[q] = true
		for _, d := range q.deps {
			if d.managed && mc.interp(p, d.group)+":"+mc.interp(p, d.artifact) == coords && d.version != "" {
				return mc.interp(p, d.version)
			}
		}
	}
	return ""
}

// maven adds a POM's project node and its dependency refs.
func (d *doc) maven(mc *mavenCorpus) {
	p := mc.byPath[d.rel]
	if p == nil {
		return
	}
	coords := mc.coords(p)
	if coords == "" || !extract.DependencyName(coords) {
		return
	}
	key := d.rel + "::" + coords
	n := nodeOf(key, "project", mc.interp(p, p.artifact), p.line)
	n.QualifiedName = coords
	n.Attrs = map[string]any{"manifest": true}
	if !d.node(n, d.rel) {
		return
	}
	if q := mc.parentOf(p); q != nil {
		if c := mc.coords(q); c != "" {
			d.refs = append(d.refs, extract.Ref{Src: key, Kind: "inherits", Line: p.parent.line, Path: q.rel, Fragment: c})
		}
	} else if p.parent.group != "" && p.parent.artifact != "" && extract.MavenExactVersion(p.parent.version) {
		// A parent outside the corpus (spring-boot-starter-parent) manages
		// versions as a BOM does; the reference worker reads it
		// (docs/decisions/package-manifests.md, "BOMs and parents").
		d.refs = append(d.refs, extract.Ref{Src: key, Kind: "inherits", Line: p.parent.line,
			Dep: &extract.Dependency{Ecosystem: extract.EcoMaven, Name: p.parent.group + ":" + p.parent.artifact, Manifest: d.rel,
				Version: p.parent.version, Scope: extract.ScopeParent}})
	}
	for _, dep := range p.deps {
		g, a := mc.interp(p, dep.group), mc.interp(p, dep.artifact)
		if g == "" || a == "" {
			continue
		}
		c := g + ":" + a
		if q := mc.byCoords[c]; q != nil {
			if !dep.managed && q != p {
				d.refs = append(d.refs, extract.Ref{Src: key, Kind: "imports", Line: dep.line, Path: q.rel, Fragment: c})
			}
			continue
		}
		v := mc.interp(p, dep.version)
		if v == "" && !dep.managed {
			v = mc.managedVersion(p, c)
		}
		scope := dep.scope
		switch {
		case dep.managed && scope == "import":
		case dep.managed:
			scope = extract.ScopeManaged
		case scope == "compile":
			scope = ""
		}
		// Maven has no lockfile, but a dependency the POM itself lists is
		// nearest in the tree, so its exact version is the one resolved
		// for this module: it is locked. Managed entries and BOMs pin
		// nothing on their own.
		var locked string
		if !dep.managed && extract.MavenExactVersion(v) {
			locked = v
		}
		d.refs = append(d.refs, extract.Ref{Src: key, Kind: "imports", Line: dep.line,
			Dep: &extract.Dependency{Ecosystem: extract.EcoMaven, Name: c, Manifest: d.rel, Version: v, Scope: scope, Locked: locked}})
	}
}
