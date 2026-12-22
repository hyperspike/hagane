package rust

import (
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Test functions, by their attributes: #[test], and the test attributes of
// tokio, async-std, actix, rstest, test-case and quickcheck; #[bench] is a
// benchmark. test_id is the function's path within its crate
// (tests::adds_two), which `cargo test` matches.

var rustTests = map[string]string{
	"test": "test", "tokio::test": "test", "async_std::test": "test", "actix_rt::test": "test", "actix_web::test": "test",
	"rstest": "test", "test_case": "test", "quickcheck": "test", "wasm_bindgen_test": "test", "sqlx::test": "test",
	"bench": "benchmark",
}

// testFn marks function d when an attribute makes it a test.
func testFn(d *resolve.Def, attrs []ts.Node) {
	for _, ai := range attrs {
		a := ai.NamedChildren()
		if len(a) == 0 || a[0].Kind() != "attribute" || len(a[0].NamedChildren()) == 0 {
			continue
		}
		kind, ok := rustTests[a[0].NamedChildren()[0].Text()]
		if !ok {
			continue
		}
		// Qualified names are crate-relative already: tests::adds_two.
		d.Attrs = map[string]any{"test_kind": kind, "test_framework": "rust", "test_id": d.Qualified}
		return
	}
}
