package extract_test

import (
	"slices"
	"strings"
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/languages"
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
