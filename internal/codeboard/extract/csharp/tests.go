package csharp

import (
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Test methods, by their attributes, whose names say the framework:
//
//   - xUnit: [Fact] and [Theory] are tests (setup is the constructor and
//     Dispose, which are not marked).
//   - NUnit: [Test], [TestCase], [TestCaseSource] and [Theory]... are tests;
//     [SetUp], [TearDown], [OneTimeSetUp] and [OneTimeTearDown] setup.
//   - MSTest: [TestMethod] and [DataTestMethod] are tests;
//     [TestInitialize], [TestCleanup], [ClassInitialize],
//     [ClassCleanup], [AssemblyInitialize] and [AssemblyCleanup] setup.
//
// test_id is the method's fully qualified name, what `dotnet test --filter
// FullyQualifiedName=...` selects.

var csTests = map[string][2]string{ // attribute -> kind, framework
	"Fact": {"test", "xunit"}, "Theory": {"test", "xunit"},
	"Test": {"test", "nunit"}, "TestCase": {"test", "nunit"}, "TestCaseSource": {"test", "nunit"},
	"SetUp": {"setup", "nunit"}, "TearDown": {"setup", "nunit"}, "OneTimeSetUp": {"setup", "nunit"}, "OneTimeTearDown": {"setup", "nunit"},
	"TestMethod": {"test", "mstest"}, "DataTestMethod": {"test", "mstest"},
	"TestInitialize": {"setup", "mstest"}, "TestCleanup": {"setup", "mstest"}, "ClassInitialize": {"setup", "mstest"},
	"ClassCleanup": {"setup", "mstest"}, "AssemblyInitialize": {"setup", "mstest"}, "AssemblyCleanup": {"setup", "mstest"},
}

// testMethod marks d, method n, when an attribute makes it a test or
// setup.
func testMethod(n ts.Node, d *resolve.Def) {
	for _, a := range attrsOf(n) {
		w, ok := csTests[a.name]
		if !ok {
			continue
		}
		d.Attrs = map[string]any{"test_kind": w[0], "test_framework": w[1]}
		if w[0] == "test" {
			d.Attrs["test_id"] = d.Qualified
		}
		return
	}
}
