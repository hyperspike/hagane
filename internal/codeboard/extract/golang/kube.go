package golang

import (
	"go/ast"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Kubernetes API types: controller-gen and the code generators read a
// package's `+groupName=` marker (and `+versionName=`, else the package
// name) as the API group and version its types belong to. Each exported
// struct of such a package declares that API type (extract.Ref.APIType),
// so a CustomResourceDefinition's version schema links to the type it was
// generated from.

var (
	groupMarker   = regexp.MustCompile(`^\+groupName=([a-z0-9]([a-z0-9.-]*[a-z0-9])?)\s*$`)
	versionMarker = regexp.MustCompile(`^\+versionName=([a-z0-9]+)\s*$`)
)

// apiGroup is the group and version a package's markers declare, from the
// comments before any of its files' package clauses.
func apiGroup(files []*ast.File, pkgName string) (group, version string) {
	version = pkgName
	for _, f := range files {
		for _, cg := range f.Comments {
			if cg.Pos() > f.Package {
				break
			}
			for _, c := range cg.List {
				line := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
				if m := groupMarker.FindStringSubmatch(line); m != nil {
					group = m[1]
				} else if m := versionMarker.FindStringSubmatch(line); m != nil {
					version = m[1]
				}
			}
		}
	}
	return group, version
}

// apiType declares key, an exported struct, as the API type of its
// package's group and version.
func (e *emitter) apiType(u *unit, key, name string) {
	if !ast.IsExported(name) {
		return
	}
	g, ok := e.groups[u.id]
	if !ok {
		gr, v := apiGroup(u.files, u.files[0].Name.Name)
		if gr != "" {
			g = gr + "/" + v
		}
		e.groups[u.id] = g
	}
	if g != "" {
		e.api = append(e.api, extract.Ref{Src: key, APIType: g + "/" + name})
	}
}
