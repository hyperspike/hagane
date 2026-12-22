package extract_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// C# namespaces to NuGet packages (docs/decisions/package-manifests.md):
// using directives link to the packages the file's project references, by
// id prefix ignoring case or the roots table; type aliases and using
// static give external references; central versions alone and the
// framework link nothing.
func TestNuGetExternalRefs(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Directory.Packages.props": `<Project><ItemGroup>
  <PackageVersion Include="Newtonsoft.Json" Version="13.0.3" />
  <PackageVersion Include="Polly" Version="8.4.0" />
</ItemGroup></Project>
`,
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup>
  <PackageReference Include="Newtonsoft.Json" />
  <PackageReference Include="Serilog" Version="3.1.1" />
  <PackageReference Include="AWSSDK.S3" Version="3.7.300" />
</ItemGroup></Project>
`,
		"src/App/Orders.cs": `using System;
using System.Text;
using Newtonsoft.Json;
using Newtonsoft.Json.Linq;
using static Serilog.Log;
using J = Newtonsoft.Json.JsonConvert;
using Amazon.S3.Model;
using Polly;

namespace Shop.App;

public class Orders
{
    public string Save(object o)
    {
        Information("saving");
        var doc = JObject.Parse("{}");
        return J.SerializeObject(o);
    }
}
`,
		"test/App.Tests/App.Tests.csproj": `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup>
  <PackageReference Include="xunit" Version="2.9.0" />
</ItemGroup></Project>
`,
		"test/App.Tests/OrdersTests.cs": "using Xunit;\n\nnamespace Shop.App.Tests;\n\npublic class OrdersTests { [Fact] public void Saves() {} }\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	const orders = "src/App/Orders.cs"
	g.WantEdges(t, map[string]string{
		orders + " -imports-> dep:nuget:Newtonsoft.Json":           codegraph.ProvenanceInferred,
		orders + " -imports-> dep:nuget:AWSSDK.S3":                 codegraph.ProvenanceInferred,
		orders + " -imports-> dep:nuget:Serilog":                   codegraph.ProvenanceInferred,
		"test/App.Tests/OrdersTests.cs -imports-> dep:nuget:xunit": codegraph.ProvenanceInferred,
	})
	g.NoEdges(t, orders+" -imports-> dep:nuget:Polly", "test/App.Tests/OrdersTests.cs -imports-> dep:nuget:Serilog")
	var got []string
	for _, f := range g.Files {
		for _, x := range f.ExternalRefs {
			got = append(got, strings.Join([]string{x.Src, x.Kind, x.Ecosystem, x.Package, x.Version, x.Target}, " "))
		}
	}
	slices.Sort(got)
	for _, w := range []string{
		orders + " imports nuget Newtonsoft.Json 13.0.3 Newtonsoft.Json.JsonConvert",
		orders + " imports nuget Serilog 3.1.1 Serilog.Log",
		"src/App/Orders.cs::Shop.App.Orders.Save calls nuget Newtonsoft.Json 13.0.3 Newtonsoft.Json.JsonConvert.SerializeObject",
		// A name imported with its whole namespace is a use in each such
		// namespace a package provides; the reference worker resolves the
		// one the package declares.
		"src/App/Orders.cs::Shop.App.Orders.Save calls nuget Newtonsoft.Json 13.0.3 Newtonsoft.Json.Linq.JObject.Parse",
		"src/App/Orders.cs::Shop.App.Orders.Save calls nuget AWSSDK.S3 3.7.300 Amazon.S3.Model.JObject.Parse",
	} {
		if !slices.Contains(got, w) {
			t.Errorf("missing %q in\n%s", w, strings.Join(got, "\n"))
		}
	}
	for _, x := range got {
		if strings.Contains(x, " System") {
			t.Errorf("the framework is no package: %q", x)
		}
	}
	if err := codegraph.Validate(codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40),
		Extractor: "codeboard/1", Full: true, Files: g.Files}); err != nil {
		t.Fatal(err)
	}
}

// TestNuGetMSBuildProjects: a test project's packages and <Using> items
// come from a .targets that Directory.Build.targets imports by a property
// the project sets, and from a ProjectReference; its files' implicit
// usings link to them, and src files get none of them.
func TestNuGetMSBuildProjects(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Directory.Build.targets": `<Project>
  <Import Project="$(MsBuildThisFileDirectory)eng/$(ProjectType).targets" Condition="$(ProjectType) != ''" />
</Project>
`,
		"eng/Test.targets": `<Project>
  <ItemGroup>
    <Using Include="Shouldly" />
    <Using Include="Xunit" />
  </ItemGroup>
  <ItemGroup>
    <PackageReference Include="Shouldly" Version="4.3.0" />
    <PackageReference Include="xunit.v3.mtp-v2" Version="3.0.0" />
  </ItemGroup>
</Project>
`,
		"eng/Library.targets": `<Project><ItemGroup><PackageReference Include="Microsoft.SourceLink.GitHub" Version="8.0.0" /></ItemGroup></Project>` + "\n",
		"src/Lib/Lib.csproj":  `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><ProjectType>Library</ProjectType></PropertyGroup></Project>` + "\n",
		"src/Lib/Thing.cs":    "using Shouldly;\n\nnamespace Lib;\n\npublic class Thing {}\n",
		"test/Utils/Utils.csproj": `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup>
  <PackageReference Include="NSubstitute" Version="5.1.0" />
</ItemGroup></Project>
`,
		"test/Lib.Tests/Lib.Tests.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><ProjectType>Test</ProjectType></PropertyGroup>
  <ItemGroup>
    <ProjectReference Include="..\Utils\Utils.csproj" />
    <Using Include="NSubstitute" />
  </ItemGroup>
</Project>
`,
		"test/Lib.Tests/ThingTests.cs": "namespace Lib.Tests;\n\npublic class ThingTests { [Fact] public void Works() => 1.ShouldBe(1); }\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	const tests = "test/Lib.Tests/ThingTests.cs"
	g.WantEdges(t, map[string]string{
		tests + " -imports-> dep:nuget:Shouldly":        codegraph.ProvenanceInferred,
		tests + " -imports-> dep:nuget:xunit.v3.mtp-v2": codegraph.ProvenanceInferred,
		tests + " -imports-> dep:nuget:NSubstitute":     codegraph.ProvenanceInferred,
	})
	for _, k := range []string{"Shouldly", "xunit.v3.mtp-v2", "NSubstitute"} {
		if e := g.Edges[tests+" -imports-> dep:nuget:"+k]; e.Confidence != 60 {
			t.Errorf("%s: confidence %d, want the project's own 60", k, e.Confidence)
		}
	}
	// A library's using of a test package is not its own: only
	// repository-wide.
	if e := g.Edges["src/Lib/Thing.cs -imports-> dep:nuget:Shouldly"]; e.Confidence != 40 {
		t.Errorf("library using Shouldly: %+v", e)
	}
}
