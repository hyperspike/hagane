package java

import (
	"strings"
	"unicode"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
)

// Packages outside the corpus (docs/decisions/package-manifests.md, "Code
// to dependency"): an import from a package no corpus file declares is a
// dependency ref "jvm:<package>", which the linker links to the Maven
// artifact providing it (extract/jvmdeps.go). Each class or member it
// imports is an external reference by qualified name (org.slf4j.Logger),
// and so is each use of the bound name in code, with the members after
// it (org.slf4j.LoggerFactory.getLogger). Declarations in the
// dependency's own graph have the same keys, since Java's and Kotlin's
// keys are package-qualified. Star imports give the edge alone, and
// fully qualified names in code are not followed.

// externalRefs are the dependency refs of r's imports from packages
// outside the corpus: pkgs are the corpus packages, keys its node keys.
func externalRefs(r *raw, pkgs map[string][]*raw, keys map[string]bool) []extract.Ref {
	var out []extract.Ref
	bound := map[string]string{} // local name -> qualified
	for _, imp := range r.imports {
		if imp.pkg == "" || pkgs[imp.pkg] != nil || imp.wildcard && keys[imp.pkg+".*"] {
			continue
		}
		if len(imp.names) > 0 && keys[imp.pkg+"."+imp.names[0]] {
			continue
		}
		dep := extract.EcoJVM + ":" + imp.pkg
		out = append(out, extract.Ref{Src: r.mod.Path, Kind: "imports", Line: imp.line, Dependency: dep})
		if len(imp.names) == 0 {
			continue
		}
		q := imp.pkg + "." + strings.Join(imp.names, ".")
		out = append(out, extract.Ref{Src: r.mod.Path, Kind: "imports", Line: imp.line, Dependency: dep, Symbol: q})
		local := imp.alias
		if local == "" {
			local = imp.names[len(imp.names)-1]
		}
		bound[local] = imp.pkg + "\x00" + q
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
		pkg, q, _ := strings.Cut(b, "\x00")
		// Members up to the first call result: a.b().c names b, not c.
		rest := u.Path[1:]
		for i, p := range rest {
			if !isIdent(p) {
				rest = rest[:i]
				break
			}
		}
		full := strings.Join(append([]string{q}, rest...), ".")
		kind := "references"
		if u.Call {
			kind = "calls"
		}
		out = append(out, extract.Ref{Src: src, Kind: kind, Line: u.Line, Dependency: extract.EcoJVM + ":" + pkg, Symbol: full})
	}
	for _, d := range r.mod.Defs {
		for _, u := range d.Uses {
			use(d.Key, u)
		}
	}
	for _, u := range r.mod.Uses {
		use(r.mod.Path, u)
	}
	return out
}

// isIdent reports whether s is a Java or Kotlin identifier, not a path
// marker such as a call result's "()".
func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r != '_' && r != '$' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}
