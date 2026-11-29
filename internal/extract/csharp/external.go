package csharp

import (
	"strings"

	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/resolve"
)

// Packages (docs/decisions/package-manifests.md, "Code to dependency"):
// each using directive is a dependency ref "dotnet:<namespace>", which the
// linker links to the NuGet package providing it (extract/nugetdeps.go),
// when the file's project declares one; the framework's and the corpus's
// own namespaces match no package. `using X.Y;` imports a namespace, so
// it gives the edge alone. `using static X.Y.T;` and `using A = X.Y.T;`
// name a type, which is an external reference by qualified name
// (X.Y.T), and so is each use of an alias in code, with the members after
// it (A.Parse is X.Y.T.Parse).

type csUsing struct {
	line          int
	segs          []string
	static, alias bool
	local         string
}

func (f *file) externalRefs() []extract.Ref {
	var out []extract.Ref
	bound := map[string]string{} // alias -> namespace NUL qualified type
	for _, u := range f.usings {
		ns := strings.Join(u.segs, ".")
		typed := u.static || u.alias
		if typed {
			if len(u.segs) < 2 {
				continue
			}
			ns = strings.Join(u.segs[:len(u.segs)-1], ".")
		}
		dep := extract.EcoDotNet + ":" + ns
		out = append(out, extract.Ref{Src: f.rel, Kind: "imports", Line: u.line, Dependency: dep})
		if typed {
			q := strings.Join(u.segs, ".")
			out = append(out, extract.Ref{Src: f.rel, Kind: "imports", Line: u.line, Dependency: dep, Symbol: q})
			if u.local != "" {
				bound[u.local] = ns + "\x00" + q
			}
		}
	}
	if len(bound) == 0 {
		return out
	}
	use := func(src string, u resolve.Use) {
		if u.From != "" || len(u.Path) == 0 {
			return
		}
		b, ok := bound[u.Path[0]]
		if !ok {
			return
		}
		ns, q, _ := strings.Cut(b, "\x00")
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
		out = append(out, extract.Ref{Src: src, Kind: kind, Line: u.Line, Dependency: extract.EcoDotNet + ":" + ns,
			Symbol: strings.Join(append([]string{q}, rest...), ".")})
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
