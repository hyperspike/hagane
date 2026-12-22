package csharp

import (
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
)

// Packages (docs/decisions/package-manifests.md, "Code to dependency"):
// each using directive is a dependency ref "dotnet:<namespace>", which the
// linker links to the NuGet package providing it (extract/nugetdeps.go),
// when the file's project declares one; the framework's and the corpus's
// own namespaces match no package. `using X.Y;` imports a namespace, so
// it gives the edge alone. `using static X.Y.T;` and `using A = X.Y.T;`
// name a type, which is an external reference by qualified name
// (X.Y.T), and so is each use of an alias in code, with the members after
// it (A.Parse is X.Y.T.Parse). A project's <Using> items (msbuild.go) are
// usings of each of its files, at line 0, and the refs carry the MSBuild
// files the project reads, whose PackageReferences reach the file.
//
// A use of a name the corpus does not declare (Escaper.Escape, where the
// file has `using Tiny.Text;`) is an external reference in each namespace
// the file imports whole (Tiny.Text.Escaper.Escape): only the one the
// package declares resolves, and C# rejects a name two imported
// namespaces both declare, so the one that resolves is the use's.

type csUsing struct {
	line          int
	segs          []string
	static, alias bool
	local         string
}

func (f *file) externalRefs(own, names map[string]bool) []extract.Ref {
	var out []extract.Ref
	bound := map[string]string{} // alias -> namespace NUL qualified type
	var whole []string           // namespaces imported whole, not the corpus's
	for _, u := range append(slices.Clone(f.usings), f.implicit...) {
		ns := strings.Join(u.segs, ".")
		typed := u.static || u.alias
		if typed {
			if len(u.segs) < 2 {
				continue
			}
			ns = strings.Join(u.segs[:len(u.segs)-1], ".")
		}
		if own[ns] {
			continue
		}
		dep := extract.EcoDotNet + ":" + ns
		out = append(out, extract.Ref{Src: f.rel, Kind: "imports", Line: u.line, Dependency: dep, Manifests: f.manifests})
		if !typed && !slices.Contains(whole, ns) {
			whole = append(whole, ns)
		}
		if typed {
			q := strings.Join(u.segs, ".")
			out = append(out, extract.Ref{Src: f.rel, Kind: "imports", Line: u.line, Dependency: dep, Symbol: q, Manifests: f.manifests})
			if u.local != "" {
				bound[u.local] = ns + "\x00" + q
			}
		}
	}
	if len(bound) == 0 && len(whole) == 0 {
		return out
	}
	use := func(src string, u resolve.Use) {
		if u.From != "" || len(u.Path) == 0 {
			return
		}
		rest := u.Path[1:]
		for i, p := range rest {
			if p == "" || strings.ContainsAny(p, "()") {
				rest = rest[:i]
				break
			}
		}
		kind := "references"
		if u.Call {
			kind = "calls"
		}
		if b, ok := bound[u.Path[0]]; ok {
			ns, q, _ := strings.Cut(b, "\x00")
			out = append(out, extract.Ref{Src: src, Kind: kind, Line: u.Line, Dependency: extract.EcoDotNet + ":" + ns,
				Symbol: strings.Join(append([]string{q}, rest...), "."), Manifests: f.manifests})
			return
		}
		first := u.Path[0]
		if first == "" || first[0] < 'A' || first[0] > 'Z' || names[first] {
			return // a local, a keyword or the corpus's own
		}
		for _, ns := range whole {
			out = append(out, extract.Ref{Src: src, Kind: kind, Line: u.Line, Dependency: extract.EcoDotNet + ":" + ns,
				Symbol: strings.Join(append([]string{ns, first}, rest...), "."), Manifests: f.manifests})
		}
	}
	for _, d := range f.m.Defs {
		for _, u := range d.Uses {
			use(d.Key, u)
		}
	}
	for _, u := range f.m.Uses {
		use(f.rel, u)
	}
	return out
}
