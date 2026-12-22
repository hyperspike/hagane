package extract

import (
	"path"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// C# namespaces to NuGet packages (docs/decisions/package-manifests.md,
// "Code to dependency"). A using directive names a namespace, which C#
// code refs carry as Dependency "dotnet:<namespace>"; the linker picks the
// NuGet package among those the file's projects reference:
//
//   - A project covers a file when its manifest's directory contains the
//     file (a .csproj, or a Directory.Build.props above it). Central
//     versions (Directory.Packages.props PackageVersion) reference
//     nothing on their own; lock-only packages cover every file.
//   - A package provides the namespaces under its id, compared ignoring
//     case (xunit is Xunit), and under nugetRoots for the well-known ones
//     whose namespaces differ (AWSSDK.S3 is Amazon.S3).
//   - The longest matching root wins. A unique winner gets an inferred
//     imports edge, and type uses (using static, type aliases) external
//     references by qualified name; ties get ambiguous edges and none.
//   - Packages flow to a project from more places than directories say:
//     ProjectReferences pass theirs on, and Directory.Build.targets often
//     imports a .targets chosen by a property (eng/$(ProjectType).targets).
//     So when no package covering the file matches, any package the
//     repository references may, at a lower confidence: a using of a
//     namespace outside the corpus compiles only against some package.
//
// The framework's namespaces (System.*, Microsoft.AspNetCore.* from the
// shared framework) match no package unless one is referenced.
const EcoDotNet = "dotnet"

// linkRepoWide is the confidence of a link to a package referenced
// elsewhere in the repository than the file's projects.
const linkRepoWide = 40

// nugetRoots lists namespace roots that are not the package id, by
// lower-cased id. AWSSDK.<Service> is Amazon.<Service> by rule.
var nugetRoots = map[string][]string{
	"awssdk.core":                      {"Amazon", "Amazon.Runtime"},
	"castle.core":                      {"Castle"},
	"bouncycastle.cryptography":        {"Org.BouncyCastle"},
	"portable.bouncycastle":            {"Org.BouncyCastle"},
	"sharpziplib":                      {"ICSharpCode.SharpZipLib"},
	"protobuf-net":                     {"ProtoBuf"},
	"protobuf-net.core":                {"ProtoBuf"},
	"entityframework":                  {"System.Data.Entity"},
	"xunit.assert":                     {"Xunit"},
	"xunit.extensibility.core":         {"Xunit", "Xunit.Sdk"},
	"xunit.v3":                         {"Xunit"},
	"xunit.v3.assert":                  {"Xunit"},
	"xunit.v3.core":                    {"Xunit"},
	"xunit.v3.mtp-v1":                  {"Xunit"},
	"xunit.v3.mtp-v2":                  {"Xunit"},
	"xunit.v3.mtp-off":                 {"Xunit"},
	"nunit":                            {"NUnit.Framework"},
	"mstest.testframework":             {"Microsoft.VisualStudio.TestTools.UnitTesting"},
	"system.reactive":                  {"System.Reactive"},
	"microsoft.aspnetcore.mvc.testing": {"Microsoft.AspNetCore.Mvc.Testing", "Microsoft.AspNetCore.TestHost"},
}

type nugetPackage struct {
	key, name string
	dirs      []string
	manifests []string // declaring them, as dirs are their directories
	global    bool
	roots     []string // lower-cased
}

func (l *linker) nugetPackages() []nugetPackage {
	if l.nuget != nil {
		return *l.nuget
	}
	var out []nugetPackage
	for _, f := range l.files {
		if f.Path != DependencyPath {
			continue
		}
		for _, n := range f.Nodes {
			if eco, _ := n.Attrs["ecosystem"].(string); eco != EcoNuGet {
				continue
			}
			x := nugetPackage{key: n.Key, name: n.Name}
			declared, scope := stringMap(n.Attrs["declared"]), stringMap(n.Attrs["scope"])
			for m := range declared {
				if scope[m] == ScopeManaged {
					continue
				}
				dir := path.Dir(m)
				if dir == "." {
					dir = ""
				}
				x.dirs = append(x.dirs, dir)
				x.manifests = append(x.manifests, m)
			}
			if len(declared) == 0 {
				x.global = true
			} else if len(x.dirs) == 0 {
				continue
			}
			id := strings.ToLower(n.Name)
			x.roots = []string{id}
			for _, r := range nugetRoots[id] {
				x.roots = append(x.roots, strings.ToLower(r))
			}
			if svc, ok := strings.CutPrefix(id, "awssdk."); ok && svc != "core" {
				x.roots = append(x.roots, "amazon."+svc)
			}
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b nugetPackage) int { return strings.Compare(a.key, b.key) })
	l.nuget = &out
	return out
}

// covers reports whether x reaches the file src: through manifests, when
// the ref says which reach it, else by directory.
func (x *nugetPackage) covers(src string, manifests []string) bool {
	if x.global {
		return true
	}
	if manifests != nil {
		for _, m := range x.manifests {
			if slices.Contains(manifests, m) {
				return true
			}
		}
		return false
	}
	for _, d := range x.dirs {
		if d == "" || strings.HasPrefix(src, d+"/") {
			return true
		}
	}
	return false
}

// nugetDependency resolves a code ref into the namespace ns to the NuGet
// package providing it.
func (l *linker) nugetDependency(r Ref, ns string) {
	fi, ok := l.keyFile[r.Src]
	if !ok {
		return
	}
	src := l.files[fi].Path
	lns := strings.ToLower(ns)
	pick := func(covered bool) []nugetPackage {
		var best []nugetPackage
		bestLen := 0
		for _, x := range l.nugetPackages() {
			n := 0
			for _, root := range x.roots {
				if (lns == root || strings.HasPrefix(lns, root+".")) && strings.Count(root, ".")+1 > n {
					n = strings.Count(root, ".") + 1
				}
			}
			if n == 0 || n < bestLen || covered && !x.covers(src, r.Manifests) {
				continue
			}
			if n > bestLen {
				best, bestLen = nil, n
			}
			best = append(best, x)
		}
		return best
	}
	conf := linkUnique
	best := pick(true)
	if len(best) == 0 {
		best, conf = pick(false), linkRepoWide
	}
	switch {
	case len(best) == 1 && r.Symbol != "":
		dfi := l.keyFile[best[0].key]
		l.external(r, EcoNuGet, best[0].name, l.files[dfi].Nodes, best[0].key)
	case len(best) == 1:
		l.edge(r, best[0].key, codegraph.ProvenanceInferred, conf)
	case r.Symbol == "" && len(best) > 1 && len(best) <= maxJVMAmbiguous:
		for _, x := range best {
			l.edge(r, x.key, codegraph.ProvenanceAmbiguous, linkAmbiguous)
		}
	}
}
