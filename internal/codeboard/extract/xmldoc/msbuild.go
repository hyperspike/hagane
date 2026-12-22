package xmldoc

import (
	"encoding/xml"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// MSBuild packages (docs/decisions/package-manifests.md): a project
// (.csproj, .fsproj, .vbproj) gets a `project` node importing its
// PackageReferences, versioned by the reference or by the nearest
// Directory.Packages.props; .props and .targets import theirs from the
// file. A project also imports its nearest Directory.Build.props and
// Directory.Packages.props, which MSBuild imports implicitly.

type pkgRef struct {
	id, version, override string
	private               bool
	line                  int
	kind                  string // PackageReference, PackageVersion or GlobalPackageReference
}

type msProject struct {
	props map[string]string
	pkgs  []pkgRef
}

var msKinds = map[string]bool{"PackageReference": true, "PackageVersion": true, "GlobalPackageReference": true}

func parseMSBuild(src []byte) *msProject {
	m := &msProject{props: map[string]string{}}
	dec := newDecoder(src)
	var stack []string
	var text strings.Builder
	cur := -1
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
			if msKinds[t.Name.Local] {
				id := attr(t, "Include")
				if id == "" && t.Name.Local == "PackageVersion" {
					id = attr(t, "Update")
				}
				m.pkgs = append(m.pkgs, pkgRef{id: strings.TrimSpace(id), version: attr(t, "Version"), override: attr(t, "VersionOverride"),
					private: strings.EqualFold(attr(t, "PrivateAssets"), "all"), line: line, kind: t.Name.Local})
				cur = len(m.pkgs) - 1
			}
		case xml.CharData:
			text.Write(t)
		case xml.EndElement:
			v := strings.TrimSpace(text.String())
			n := len(stack)
			switch {
			case n >= 2 && stack[n-2] == "PropertyGroup":
				if _, ok := m.props[t.Name.Local]; !ok {
					m.props[t.Name.Local] = v
				}
			case cur >= 0 && n >= 2 && msKinds[stack[n-2]]:
				switch t.Name.Local {
				case "Version":
					m.pkgs[cur].version = v
				case "VersionOverride":
					m.pkgs[cur].override = v
				case "PrivateAssets":
					m.pkgs[cur].private = strings.EqualFold(v, "all")
				}
			case msKinds[t.Name.Local]:
				cur = -1
			}
			if n > 0 {
				stack = stack[:n-1]
			}
			text.Reset()
		}
	}
	return m
}

// msbuildCorpus holds the corpus's Directory.Build.props and
// Directory.Packages.props files, parsed.
type msbuildCorpus struct {
	build, packages map[string]string // directory -> file
	parsed          map[string]*msProject
}

func readMSBuild(fsys fs.FS, paths []string) *msbuildCorpus {
	mc := &msbuildCorpus{build: map[string]string{}, packages: map[string]string{}, parsed: map[string]*msProject{}}
	for _, rel := range paths {
		var into map[string]string
		switch b := path.Base(rel); {
		case strings.EqualFold(b, "Directory.Build.props"):
			into = mc.build
		case strings.EqualFold(b, "Directory.Packages.props"):
			into = mc.packages
		default:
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
		into[path.Dir(rel)] = rel
		mc.parsed[rel] = parseMSBuild(src)
	}
	return mc
}

// nearest is the file of files in dir or the nearest ancestor.
func nearest(files map[string]string, dir string) string {
	for d := dir; ; d = path.Dir(d) {
		if f, ok := files[d]; ok {
			return f
		}
		if d == "." || d == "/" {
			return ""
		}
	}
}

var msProp = regexp.MustCompile(`\$\(([A-Za-z_][A-Za-z0-9_.-]*)\)`)

func isProject(rel string) bool {
	switch strings.ToLower(path.Ext(rel)) {
	case ".csproj", ".fsproj", ".vbproj":
		return true
	}
	return false
}

// msbuild adds an MSBuild file's package references.
func (d *doc) msbuild(mc *msbuildCorpus, src []byte) {
	m := mc.parsed[d.rel]
	if m == nil {
		m = parseMSBuild(src)
	}
	dir := path.Dir(d.rel)
	// Properties: the file's own, then the props MSBuild imports for it.
	var scopes []*msProject
	scopes = append(scopes, m)
	central := ""
	if isProject(d.rel) {
		central = nearest(mc.packages, dir)
		for _, f := range []string{nearest(mc.build, dir), central} {
			if f == "" {
				continue
			}
			d.refs = append(d.refs, extract.Ref{Src: d.rel, Kind: "imports", Line: 1, Path: f})
			scopes = append(scopes, mc.parsed[f])
		}
	} else if strings.EqualFold(path.Base(d.rel), "Directory.Build.props") || strings.EqualFold(path.Base(d.rel), "Directory.Packages.props") {
		scopes = append(scopes, mc.parsed[nearest(mc.build, dir)])
	}
	interp := func(s string) string {
		for range 8 {
			next := msProp.ReplaceAllStringFunc(s, func(x string) string {
				name := x[2 : len(x)-1]
				for _, p := range scopes {
					if p == nil {
						continue
					}
					if v, ok := p.props[name]; ok {
						return v
					}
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
	src0 := d.rel
	if isProject(d.rel) {
		name := m.props["AssemblyName"]
		if name == "" || strings.Contains(interp(name), "$(") {
			name = strings.TrimSuffix(path.Base(d.rel), path.Ext(d.rel))
		} else {
			name = interp(name)
		}
		key := d.rel + "::" + name
		n := nodeOf(key, "project", name, 1)
		n.QualifiedName = name
		n.Attrs = map[string]any{"manifest": true}
		if d.node(n, d.rel) {
			src0 = key
		}
	}
	centralVersion := func(id string) string {
		if c := mc.parsed[central]; c != nil {
			for _, p := range c.pkgs {
				if p.kind == "PackageVersion" && strings.EqualFold(p.id, id) {
					return p.version
				}
			}
		}
		return ""
	}
	seen := map[string]bool{}
	for _, p := range m.pkgs {
		id := interp(p.id)
		if id == "" || strings.Contains(id, "$(") || strings.ContainsAny(id, ";*") || seen[p.kind+"\x00"+strings.ToLower(id)] {
			continue
		}
		seen[p.kind+"\x00"+strings.ToLower(id)] = true
		v := p.override
		if v == "" {
			v = p.version
		}
		scope := ""
		switch {
		case p.kind == "PackageVersion":
			scope = extract.ScopeManaged
		case p.private:
			scope = "private"
		}
		if v == "" && p.kind == "PackageReference" {
			v = centralVersion(id)
		}
		d.refs = append(d.refs, extract.Ref{Src: src0, Kind: "imports", Line: p.line,
			Dep: &extract.Dependency{Ecosystem: extract.EcoNuGet, Name: id, Manifest: d.rel, Version: interp(v), Scope: scope}})
	}
}

// msbuildFile reports whether the XML extractor reads rel's packages.
func msbuildFile(rel string) bool {
	return slices.Contains([]string{".csproj", ".fsproj", ".vbproj", ".props", ".targets"}, strings.ToLower(path.Ext(rel)))
}
