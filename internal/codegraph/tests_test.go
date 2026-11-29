package codegraph

import (
	"reflect"
	"slices"
	"testing"
)

func TestTestInfo(t *testing.T) {
	got := testInfo([]byte(`{"test":true,"test_kind":"test","test_framework":"go","test_id":"TestAdd"}`))
	if got == nil || *got != (TestInfo{Kind: "test", Framework: "go", ID: "TestAdd"}) {
		t.Errorf("got %+v", got)
	}
	for _, a := range []string{``, `{"test":true}`, `not json`, `{"test_kind":""}`} {
		if testInfo([]byte(a)) != nil {
			t.Errorf("%q: want nil", a)
		}
	}
}

// TestTestRuns: commands group by framework (and package or file) and run
// exactly the affected tests, quoted for a shell.
func TestTestRuns(t *testing.T) {
	tc := func(file, fw, kind, id string) NodeView {
		return NodeView{Key: file + "::" + id, Name: id, File: file, Test: &TestInfo{Kind: kind, Framework: fw, ID: id}}
	}
	nodes := []NodeView{
		tc("calc/calc_test.go", "go", "test", "TestAdd"),
		tc("calc/calc_test.go", "go", "test", "TestCart_Add"),
		tc("calc/calc_test.go", "go", "benchmark", "BenchmarkAdd"),
		tc("other/x_test.go", "go", "test", "TestX"),
		tc("tests/test_cart.py", "pytest", "test", "tests/test_cart.py::TestCart::test_add"),
		tc("web/cart.test.ts", "vitest", "test", "Cart it's (fine)"),
		tc("src/test/java/A.java", "junit5", "test", "com.shop.CartTest#add"),
		tc("T.cs", "xunit", "test", "Shop.CartTests.Add"),
		tc("T.cs", "xunit", "test", "Shop.CartTests.Remove"),
		tc("lib.rs", "rust", "test", "tests::parse_works"),
		tc("cart_test.cc", "gtest", "test", "CartTest.Add"),
		tc("src/Cart.zig", "zig", "test", "add updates the total"),
		tc("src/Cart.zig", "zig", "test", "recompute"),
		tc("spec/cart_spec.lua", "busted", "test", "Cart :add (twice)"),
		tc("src/test/kotlin/CartSpec.kt", "kotest", "test", "com.shop.CartSpec -- cart -- adds items"),
		tc("src/test/kotlin/CartSpec.kt", "kotest", "test", "com.shop.CartSpec -- cart -- removes items"),
		{Key: "suite", File: "web/cart.test.ts", Test: &TestInfo{Kind: "suite", Framework: "vitest", ID: "Cart"}},
		{Key: "fx", File: "tests/conftest.py", Test: &TestInfo{Kind: "fixture", Framework: "pytest", ID: "db"}},
		{Key: "plain", File: "calc/calc.go"},
	}
	cases, runs := affectedTests(nodes)
	if len(cases) != 16 {
		t.Errorf("%d cases, want 16 (no suites, fixtures or plain nodes)", len(cases))
	}
	var cmds []string
	for _, r := range runs {
		cmds = append(cmds, r.Command)
	}
	want := []string{
		`go test -run '^(?:TestAdd|TestCart_Add)$' ./calc`,
		`go test -run '^$' -bench '^(?:BenchmarkAdd)$' ./calc`,
		`go test -run '^(?:TestX)$' ./other`,
		`pytest tests/test_cart.py::TestCart::test_add`,
		`npx vitest run web/cart.test.ts -t '^(?:Cart it'\''s \(fine\))$'`,
		`mvn test -Dtest='com.shop.CartTest#add'`,
		`dotnet test --filter 'FullyQualifiedName=Shop.CartTests.Add|FullyQualifiedName=Shop.CartTests.Remove'`,
		`cargo test -- --exact tests::parse_works`,
		`<test binary> --gtest_filter=CartTest.Add`,
		`zig test src/Cart.zig --test-filter 'add updates the total' --test-filter recompute`,
		`busted spec/cart_spec.lua --filter '^Cart :add %(twice%)$'`,
		`./gradlew test --tests com.shop.CartSpec`,
	}
	slicesSort := func(s []string) []string { o := slices.Clone(s); slices.Sort(o); return o }
	if !reflect.DeepEqual(slicesSort(cmds), slicesSort(want)) {
		t.Errorf("commands:\n%q\nwant:\n%q", cmds, want)
	}
	if empty, runs := affectedTests(nil); empty == nil || runs == nil {
		t.Error("empty results must be empty slices, not nil")
	}
}
