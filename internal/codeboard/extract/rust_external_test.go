package extract_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// Rust external references (docs/decisions/reference-graphs.md): paths
// into a declared crate, by the path after the crate name, at the version
// Cargo.lock pins; and a crate's own re-exports, which its users' paths
// go through.
func TestRustExternalRefs(t *testing.T) {
	root := writeTree(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde_json = \"1.0\"\nsyn = \"2\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"serde_json\", \"syn 2.0.60\"]\n\n" +
			"[[package]]\nname = \"serde_json\"\nversion = \"1.0.100\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\nchecksum = \"aa\"\n\n" +
			"[[package]]\nname = \"syn\"\nversion = \"1.0.109\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\nchecksum = \"bb\"\n\n" +
			"[[package]]\nname = \"syn\"\nversion = \"2.0.60\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\nchecksum = \"cc\"\n",
		"src/main.rs": `use serde_json::Value;

fn main() {
    let v = Value::from(1);
    let s = serde_json::to_string(&v);
    let _ = syn::parse_str::<syn::Expr>("x");
}
`,
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	var got []string
	for _, f := range g.Files {
		for _, x := range f.ExternalRefs {
			got = append(got, strings.Join([]string{x.Src, x.Kind, x.Ecosystem, x.Package, x.Version, x.Target}, " "))
		}
	}
	slices.Sort(got)
	for _, w := range []string{
		"src/main.rs imports cargo serde_json 1.0.100 Value",
		"src/main.rs::main calls cargo serde_json 1.0.100 Value::from",
		"src/main.rs::main calls cargo serde_json 1.0.100 to_string",
		"src/main.rs::main calls cargo syn 2.0.60 parse_str",
	} {
		if !slices.Contains(got, w) {
			t.Errorf("missing %q in\n%s", w, strings.Join(got, "\n"))
		}
	}
	if err := codegraph.Validate(codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40),
		Extractor: "codeboard/1", Full: true, Files: g.Files}); err != nil {
		t.Fatal(err)
	}

	lib := writeTree(t, map[string]string{
		"Cargo.toml":       "[package]\nname = \"serde_json\"\nversion = \"1.0.100\"\n",
		"src/lib.rs":       "pub mod value;\nmod ser;\n\npub use crate::value::Value;\npub use self::ser::*;\n",
		"src/value/mod.rs": "pub enum Value { Null }\n\nimpl Value {\n    pub fn from(n: i64) -> Value { Value::Null }\n}\n",
		"src/ser.rs":       "pub fn to_string<T>(v: &T) -> String { String::new() }\n",
	})
	d := extracttest.RunAll(t, lib, languages.All()...)
	re, _ := d.Nodes["src/lib.rs"].Attrs["reexports"].([]any)
	var pairs []string
	for _, p := range re {
		if a, ok := p.([]any); ok && len(a) == 2 {
			pairs = append(pairs, a[0].(string)+" -> "+a[1].(string))
		}
	}
	slices.Sort(pairs)
	if want := []string{"serde_json::* -> serde_json::ser::*", "serde_json::Value -> serde_json::value::Value"}; !slices.Equal(pairs, want) {
		t.Errorf("reexports %v, want %v", pairs, want)
	}
	if q := d.Nodes["src/value/mod.rs::Value"].QualifiedName; q != "serde_json::value::Value" {
		t.Errorf("Value's qualified name %q", q)
	}
	for k, n := range d.Nodes {
		if strings.HasSuffix(k, ".from") {
			t.Logf("method %s qualified %s", k, n.QualifiedName)
		}
	}
}
