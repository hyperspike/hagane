package java

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Test methods, by their annotations: JUnit 4 and 5 and TestNG.
//
//   - @Test, @ParameterizedTest, @RepeatedTest, @TestFactory and
//     @TestTemplate are tests; @BeforeEach, @AfterEach, @BeforeAll,
//     @AfterAll (JUnit 5), @Before, @After, @BeforeClass, @AfterClass
//     (JUnit 4) and TestNG's @BeforeMethod, @AfterMethod, @BeforeSuite and
//     the like are setup.
//   - The framework comes from the file's imports: org.junit.jupiter is
//     junit5, org.junit junit4, org.testng testng; without one it is left
//     out.
//   - test_id is Class#method with the class's package
//     (com.shop.CartTest#addsItem), as Maven's -Dtest and Gradle's --tests
//     (with . for #) select it. Nested classes join with $.

var (
	javaTests = map[string]bool{"Test": true, "ParameterizedTest": true, "RepeatedTest": true, "TestFactory": true, "TestTemplate": true}
	javaSetup = map[string]bool{"BeforeEach": true, "AfterEach": true, "BeforeAll": true, "AfterAll": true, "Before": true,
		"After": true, "BeforeClass": true, "AfterClass": true, "BeforeMethod": true, "AfterMethod": true,
		"BeforeSuite": true, "AfterSuite": true, "BeforeTest": true, "AfterTest": true, "BeforeGroups": true, "AfterGroups": true}
)

// testFramework is the test framework the file imports.
func (f *file) testFramework() string { return frameworkOf(f.r.imports) }

// frameworkOf is the test framework imports name, "" for none.
func frameworkOf(imports []rawImport) string {
	for _, im := range imports {
		switch {
		case strings.HasPrefix(im.pkg, "org.junit.jupiter"):
			return "junit5"
		case strings.HasPrefix(im.pkg, "org.testng"):
			return "testng"
		case strings.HasPrefix(im.pkg, "io.kotest"):
			return "kotest"
		case im.pkg == "org.junit" || strings.HasPrefix(im.pkg, "org.junit."):
			return "junit4"
		}
	}
	return ""
}

// testMethod marks d, method n, when its annotations make it a test or
// setup.
func (f *file) testMethod(n ts.Node, d *resolve.Def) {
	kind := ""
	for _, a := range annotationsOf(n) {
		switch {
		case javaTests[a.name]:
			kind = "test"
		case javaSetup[a.name] && kind == "":
			kind = "setup"
		}
	}
	if kind == "" {
		return
	}
	d.Attrs = map[string]any{"test_kind": kind}
	if fw := f.testFramework(); fw != "" {
		d.Attrs["test_framework"] = fw
	}
	if kind == "test" {
		d.Attrs["test_id"] = javaTestID(f.pkg, d)
	}
}

// javaTestID is pkg.Outer$Inner#method.
func javaTestID(pkg string, d *resolve.Def) string {
	var classes []string
	for c := d.Parent; c != nil; c = c.Parent {
		classes = append([]string{c.Name}, classes...)
	}
	id := strings.Join(classes, "$") + "#" + d.Name
	if pkg != "" {
		id = pkg + "." + id
	}
	return id
}
