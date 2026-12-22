package csharp

import (
	"bytes"
	"encoding/xml"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// MSBuild projects, evaluated just enough for packages
// (docs/decisions/package-manifests.md, "Code to dependency"): which
// MSBuild files a project reads, so which PackageReferences reach its
// code, and the <Using> items that are implicit usings in every one of
// its .cs files.
//
// A project reads the nearest Directory.Build.props above it, itself and
// the nearest Directory.Build.targets, each with its <Import>s, in
// document order. Properties are those the files set along the way, plus
// MSBuildThisFileDirectory, MSBuildProjectDirectory and MSBuildProjectName;
// an import whose path still holds $(...), a wildcard, or leaves the
// repository is skipped. Conditions are not evaluated: an import or item
// under one counts. A ProjectReference passes the referenced project's
// files on, since PackageReferences flow to referencing projects.

const (
	maxMSBuildFile  = 4 << 20
	maxMSBuildDepth = 16
)

type msbOp struct {
	kind        string // "prop", "import", "using", "unusing", "projref"
	name, value string
	static      bool
	alias       string
}

type msbFile struct{ ops []msbOp }

// project is one evaluated project: the MSBuild files read, and the
// implicit usings.
type project struct {
	files  []string
	usings []csUsing
}

type msbuild struct {
	fsys     fs.FS
	parsed   map[string]*msbFile
	projects map[string]*project
	all      map[string]bool     // every MSBuild file in the corpus
	byDir    map[string][]string // the same, by directory, sorted
}

var msbProp = regexp.MustCompile(`\$\(([A-Za-z_][A-Za-z0-9_.-]*)\)`)

func isProjectFile(rel string) bool {
	switch strings.ToLower(path.Ext(rel)) {
	case ".csproj", ".fsproj", ".vbproj":
		return true
	}
	return false
}

func isMSBuildFile(rel string) bool {
	switch strings.ToLower(path.Ext(rel)) {
	case ".csproj", ".fsproj", ".vbproj", ".props", ".targets":
		return true
	}
	return false
}

func newMSBuild(fsys fs.FS, files []string) *msbuild {
	m := &msbuild{fsys: fsys, parsed: map[string]*msbFile{}, projects: map[string]*project{}, all: map[string]bool{},
		byDir: map[string][]string{}}
	for _, f := range files {
		m.all[f] = true
		m.byDir[path.Dir(f)] = append(m.byDir[path.Dir(f)], f)
	}
	for _, fs := range m.byDir {
		slices.Sort(fs)
	}
	return m
}

func (m *msbuild) parse(rel string) *msbFile {
	if f, ok := m.parsed[rel]; ok {
		return f
	}
	f := &msbFile{}
	m.parsed[rel] = f
	st, err := fs.Stat(m.fsys, rel)
	if err != nil || st.Size() > maxMSBuildFile {
		return f
	}
	b, err := fs.ReadFile(m.fsys, rel)
	if err != nil {
		return f
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	dec.Strict = false
	dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	var stack []string
	var text strings.Builder
	attr := func(t xml.StartElement, name string) string {
		for _, a := range t.Attr {
			if strings.EqualFold(a.Name.Local, name) {
				return strings.TrimSpace(a.Value)
			}
		}
		return ""
	}
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			parent := ""
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			stack = append(stack, t.Name.Local)
			text.Reset()
			switch {
			case t.Name.Local == "Import" && parent == "Project":
				f.ops = append(f.ops, msbOp{kind: "import", value: attr(t, "Project")})
			case t.Name.Local == "Using" && parent == "ItemGroup":
				if inc := attr(t, "Include"); inc != "" {
					f.ops = append(f.ops, msbOp{kind: "using", value: inc, static: strings.EqualFold(attr(t, "Static"), "true"),
						alias: attr(t, "Alias")})
				} else if rm := attr(t, "Remove"); rm != "" {
					f.ops = append(f.ops, msbOp{kind: "unusing", value: rm})
				}
			case t.Name.Local == "ProjectReference" && parent == "ItemGroup":
				f.ops = append(f.ops, msbOp{kind: "projref", value: attr(t, "Include")})
			}
		case xml.CharData:
			text.Write(t)
		case xml.EndElement:
			if len(stack) >= 2 && stack[len(stack)-2] == "PropertyGroup" {
				f.ops = append(f.ops, msbOp{kind: "prop", name: t.Name.Local, value: strings.TrimSpace(text.String())})
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			text.Reset()
		}
	}
	return f
}

// nearest is the nearest file named base in dir or a directory above it.
func (m *msbuild) nearest(dir, base string) string {
	for {
		for _, f := range m.byDir[dir] {
			if strings.EqualFold(path.Base(f), base) {
				return f
			}
		}
		if dir == "." || dir == "" {
			return ""
		}
		dir = path.Dir(dir)
	}
}

// project evaluates the project file rel.
func (m *msbuild) project(rel string) *project {
	if p, ok := m.projects[rel]; ok {
		return p
	}
	p := &project{}
	m.projects[rel] = p // a ProjectReference cycle finds this, unfinished
	dir := path.Dir(rel)
	props := map[string]string{ // by lower-cased name
		"msbuildprojectdirectory": "/" + dir, "msbuildprojectname": strings.TrimSuffix(path.Base(rel), path.Ext(rel)),
	}
	seen := map[string]bool{}
	var refs []string
	var visit func(f string, depth int)
	visit = func(f string, depth int) {
		if f == "" || seen[f] || depth > maxMSBuildDepth || !m.all[f] {
			return
		}
		seen[f] = true
		p.files = append(p.files, f)
		here := path.Dir(f)
		// Directories are "/"-rooted at the repository, so a joined path
		// is told from a relative one.
		props["msbuildthisfiledirectory"] = "/" + here + "/"
		for _, op := range m.parse(f).ops {
			switch op.kind {
			case "prop":
				props[strings.ToLower(op.name)] = expand(op.value, props)
			case "import":
				if t, ok := m.resolvePath(here, expand(op.value, props)); ok {
					visit(t, depth+1)
					props["msbuildthisfiledirectory"] = "/" + here + "/"
				}
			case "using":
				segs := strings.Split(expand(op.value, props), ".")
				if slices.Contains(segs, "") || strings.Contains(op.value, "$(") {
					continue
				}
				u := csUsing{segs: segs, static: op.static, alias: op.alias != "", local: op.alias}
				p.usings = slices.DeleteFunc(p.usings, func(x csUsing) bool { return x.local == u.local && slices.Equal(x.segs, u.segs) })
				p.usings = append(p.usings, u)
			case "unusing":
				segs := strings.Split(expand(op.value, props), ".")
				p.usings = slices.DeleteFunc(p.usings, func(x csUsing) bool { return slices.Equal(x.segs, segs) })
			case "projref":
				if t, ok := m.resolvePath(here, expand(op.value, props)); ok && isProjectFile(t) {
					refs = append(refs, t)
				}
			}
		}
	}
	visit(m.nearest(dir, "Directory.Build.props"), 0)
	visit(rel, 0)
	visit(m.nearest(dir, "Directory.Build.targets"), 0)
	for _, r := range refs {
		if q := m.project(r); q != p {
			for _, f := range q.files {
				if !slices.Contains(p.files, f) {
					p.files = append(p.files, f)
				}
			}
		}
	}
	return p
}

// resolvePath joins an import or reference path to dir, or reports it
// unusable: unexpanded, a wildcard, absolute, or outside the repository.
func (m *msbuild) resolvePath(dir, p string) (string, bool) {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	if p == "" || strings.Contains(p, "$(") || strings.ContainsAny(p, "*?%@") || strings.Contains(p, ":") {
		return "", false
	}
	var t string
	if rooted, ok := strings.CutPrefix(p, "/"); ok {
		t = path.Clean(rooted) // from $(MSBuildThisFileDirectory) and the like
	} else {
		t = path.Join(dir, p)
	}
	if t == ".." || strings.HasPrefix(t, "../") {
		return "", false
	}
	return t, true
}

// maxPropertyValue bounds an expanded property, as a guard: MSBuild
// expands each once, where it is set, so $(NoWarn);X grows only as long
// as the files are.
const maxPropertyValue = 8 << 10

// expand replaces $(Name) with the property's value, by name ignoring
// case, once, as MSBuild evaluates a property where it is set; an unset
// property is empty.
func expand(s string, props map[string]string) string {
	out := msbProp.ReplaceAllStringFunc(s, func(x string) string { return props[strings.ToLower(x[2:len(x)-1])] })
	if len(out) > maxPropertyValue {
		return out[:maxPropertyValue]
	}
	return out
}

// projectOf is the project a .cs file belongs to: the nearest project file
// in its directory or above.
func (m *msbuild) projectOf(rel string) string {
	dir := path.Dir(rel)
	for {
		for _, f := range m.byDir[dir] {
			if isProjectFile(f) {
				return f
			}
		}
		if dir == "." || dir == "" {
			return ""
		}
		dir = path.Dir(dir)
	}
}

// walkMSBuild lists the corpus's MSBuild files.
func walkMSBuild(fsys fs.FS, opts extract.Options) []string {
	var out []string
	_ = extract.WalkFiles(fsys, opts, func(name string) bool { return isMSBuildFile(name) }, func(rel string) error {
		out = append(out, rel)
		return nil
	})
	slices.Sort(out)
	return out
}
