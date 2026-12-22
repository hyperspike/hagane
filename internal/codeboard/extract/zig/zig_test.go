package zig

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

func TestZig(t *testing.T) {
	// Through extract.Extract, which resolves @embedFile's refs.
	g := extracttest.RunAll(t, "testdata/shop", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		cart    = "src/Cart.zig"
		pricing = "src/pricing.zig::"
	)
	g.WantNodes(t, map[string]string{
		cart:                                  "file",
		cart + "::items":                      "field",
		cart + "::add":                        "method", // a struct file's functions are its methods
		cart + "::test.add updates the total": "test",
		cart + "::test.recompute":             "test",
		pricing + "Pricer":                    "struct",
		pricing + "Pricer.rate":               "field",
		pricing + "Pricer.Mode":               "enum",
		pricing + "Pricer.Mode.flat":          "enum_member",
		pricing + "Pricer.Mode.label":         "method",
		pricing + "Pricer.Inner.helper":       "method",
		pricing + "Failure":                   "error_set",
		pricing + "calls":                     "variable",
		pricing + "price":                     "function",
		pricing + "List":                      "function",
		pricing + "List.first":                "method", // of the struct List returns
		pricing + "List.items":                "field",
		"src/item.zig::Item":                  "struct",
		"src/rates.zon":                       "file",
		"build.zig.zon":                       "file",
	})
	for _, k := range []string{cart + "::Cart", cart + "::std", cart + "::Pricer", pricing + "List.Self"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("binding %s is a node", k)
		}
	}
	if n := g.Nodes["src/root.zig"]; n.Summary != "The shop library.\nCarts and pricing." {
		t.Errorf("root.zig summary %q", n.Summary)
	}
	if n := g.Nodes[cart+"::add"]; n.Summary != "Adds an item." || n.Signature != "pub fn add(self: *Cart, item: Item) !void" {
		t.Errorf("add: %+v", n)
	}
	if n := g.Nodes[pricing+"Pricer"]; n.Summary != "Quotes prices at a rate." || n.Signature != "pub const Pricer = struct" ||
		n.QualifiedName != "Pricer" {
		t.Errorf("Pricer: %+v", n)
	}
	if n := g.Nodes[pricing+"Pricer.Mode"]; n.Signature != "pub const Mode = enum(u8)" {
		t.Errorf("Mode: %+v", n)
	}
	n := g.Nodes[cart+"::test.add updates the total"]
	if n.Name != "add updates the total" || n.Attrs["test_kind"] != "test" || n.Attrs["test_framework"] != "zig" ||
		n.Attrs["test_id"] != "add updates the total" || n.Attrs["test"] != true {
		t.Errorf("test: %+v", n)
	}
	if g.Nodes["tests/cart_test.zig"].Attrs["test"] != true {
		t.Error("test file not marked")
	}
	if g.Nodes[cart].Attrs["test"] == true {
		t.Error("a file with inline tests is not a test file")
	}
	g.WantEdges(t, map[string]string{
		// Relative imports, a .zon import, and package names: a module
		// build.zig names (createModule held in a variable, addModule), and a
		// dependency's through build.zig.zon's .path.
		"src/root.zig -imports-> " + cart:                          ex,
		cart + " -imports-> src/pricing.zig":                       ex,
		cart + " -imports-> src/rates.zon":                         ex,
		cart + " -imports-> libs/util/src/util.zig":                ex,
		"src/main.zig -imports-> src/root.zig":                     ex,
		"tests/cart_test.zig -imports-> " + cart:                   ex,
		"build.zig.zon -imports-> libs/util/build.zig":             ex,
		"build.zig -references-> src/main.zig":                     ex,
		"libs/util/build.zig -references-> libs/util/src/util.zig": ex,
		// Calls through an imported file's constant, through a package, and
		// through an alias of an imported declaration.
		cart + "::add -calls-> " + pricing + "price":          ex,
		cart + "::add -calls-> libs/util/src/util.zig::clamp": ex,
		cart + "::init -calls-> " + pricing + "Pricer.init":   ex,
		// Through self: the file's own struct, its fields and their types.
		cart + "::add -calls-> " + cart + "::recompute":           ex,
		cart + "::add -references-> " + cart + "::items":          ex,
		cart + "::recompute -calls-> " + pricing + "Pricer.quote": ex,
		cart + "::pricer -references-> " + pricing + "Pricer":     ex,
		// A value of an imported file's type, from a call's result.
		"src/main.zig::main -calls-> " + cart + "::init": ex,
		"src/main.zig::main -calls-> " + cart + "::add":  ex,
		// Lexical scope: a nested container's sibling, an enclosing file's
		// function, a nested type by name.
		pricing + "Pricer.Inner.deep -calls-> " + pricing + "Pricer.Inner.helper": ex,
		pricing + "Pricer.quote -calls-> " + pricing + "applyRate":                ex,
		pricing + "Pricer.quote -calls-> " + pricing + "Pricer.Inner.deep":        ex,
		pricing + "Pricer.quote -references-> " + pricing + "Pricer.rate":         ex,
		pricing + "price -calls-> " + pricing + "Pricer.quote":                    ex,
		pricing + "price -references-> src/item.zig::Item.cents":                  ex,
		// A type function's struct, through its Self.
		pricing + "List.first -calls-> " + pricing + "List.at":         ex,
		pricing + "test.List.first -calls-> " + pricing + "List.first": ex,
		// Tests: a decltest references its declaration.
		cart + "::test.add updates the total -calls-> " + cart + "::add":            ex,
		cart + "::test.recompute -references-> " + cart + "::recompute":             ex,
		"tests/cart_test.zig::test.a new cart is empty -calls-> " + cart + "::init": ex,
		// An unknown receiver, by unique method name.
		"src/main.zig::run -calls-> " + pricing + "Pricer.quote": inf,
		pricing + "rate -references-> env:SHOP_RATE":             ex,
		pricing + "banner -references-> src/banner.txt":          ex,
	})
	g.NoEdges(t,
		// std and builtin are outside the corpus; deinit is a std name.
		cart+"::add -calls-> "+cart+"::add",
		"src/main.zig::run -calls-> "+cart+"::recompute", // private to its file
	)
}
