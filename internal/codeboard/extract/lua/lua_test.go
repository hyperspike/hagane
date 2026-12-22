package lua

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

func TestLua(t *testing.T) {
	// Through extract.Extract, which resolves the rockspec's refs.
	g := extracttest.RunAll(t, "testdata/shop", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		cart    = "src/shop/cart.lua"
		shop    = "src/shop/init.lua"
		pricing = "src/shop/pricing.lua"
		util    = "lua/plugin/util.lua"
		plugin  = "lua/plugin/init.lua"
		spec    = "spec/cart_spec.lua"
	)
	g.WantNodes(t, map[string]string{
		"bin/shop":                                "file", // extensionless, with a lua shebang
		"shop-dev-1.rockspec":                     "file",
		shop + "::M":                              "module", // the table the file returns
		shop + "::M.new_cart":                     "function",
		cart + "::Cart":                           "class", // __index, setmetatable and colon methods
		cart + "::Cart.new":                       "function",
		cart + "::Cart.add":                       "method",
		cart + "::MAX_ITEMS":                      "constant",
		cart + "::defaults":                       "object",
		cart + "::apply":                          "function",
		cart + "::rate":                           "function", // a global
		pricing + "::quote":                       "function",
		pricing + "::round":                       "function", // a field of the returned table
		util + "::M.Picker":                       "class",
		util + "::M.Picker.new":                   "method",
		plugin + "::M.config":                     "object",
		plugin + "::M.config.on_open":             "function",
		spec + "::Cart":                           "test",
		spec + "::Cart.add":                       "test",
		spec + "::Cart.before_each":               "test",
		spec + "::Cart.discount.halves the total": "test",
	})
	for _, k := range []string{cart + "::pricing", cart + "::insert", shop + "::cart", cart + "::defaults.rounding"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("%s is a node", k)
		}
	}
	if n := g.Nodes[shop]; n.Summary != "The shop library.\nCarts and pricing." {
		t.Errorf("init.lua summary %q", n.Summary)
	}
	if n := g.Nodes[cart+"::Cart.add"]; n.Summary != "Adds an item." || n.Signature != "function Cart:add(item)" ||
		n.QualifiedName != "Cart.add" {
		t.Errorf("Cart.add: %+v", n)
	}
	if n := g.Nodes[cart+"::Cart.new"]; n.Summary != "Creates an empty cart." {
		t.Errorf("Cart.new: %+v", n)
	}
	if n := g.Nodes[pricing+"::round"]; n.Summary != "Rounds to the nearest step." {
		t.Errorf("round: %+v", n)
	}
	n := g.Nodes[spec+"::Cart.discount.halves the total"]
	if n.Name != "halves the total" || n.Attrs["test_kind"] != "test" || n.Attrs["test_framework"] != "busted" ||
		n.Attrs["test_id"] != "Cart discount halves the total" || n.Attrs["test"] != true {
		t.Errorf("test: %+v", n)
	}
	if n := g.Nodes[spec+"::Cart"]; n.Attrs["test_kind"] != "suite" {
		t.Errorf("suite: %+v", n)
	}
	if g.Nodes[cart].Attrs["test"] == true {
		t.Error("cart.lua marked a test")
	}
	g.WantEdges(t, map[string]string{
		// require through the rockspec's build.modules, through lua/, and
		// from an extensionless script.
		shop + " -imports-> " + cart:                              ex,
		shop + " -imports-> " + pricing:                           ex,
		plugin + " -imports-> " + util:                            ex,
		spec + " -imports-> " + cart:                              ex,
		"bin/shop -imports-> " + shop:                             ex,
		"shop-dev-1.rockspec -references-> " + cart:               ex,
		"shop-dev-1.rockspec -references-> " + shop:               ex,
		"bin/shop -calls-> " + shop + "::M.new_cart":              ex,
		shop + "::M.new_cart -calls-> " + cart + "::Cart.new":     ex, // through the module the file returns
		shop + "::M.quote -calls-> " + pricing + "::quote":        ex, // a returned table's field
		cart + "::Cart.recompute -calls-> " + pricing + "::quote": ex,
		// Lexical names: self in a method, a top-level local and a global.
		cart + "::Cart.add -calls-> " + cart + "::Cart.recompute": ex,
		cart + "::Cart.add -references-> " + cart + "::MAX_ITEMS": ex,
		cart + "::Cart.recompute -calls-> " + cart + "::rate":     ex,
		// A value of a class, from a constructor's result.
		plugin + "::M.setup -calls-> " + util + "::M.Picker.new":         ex,
		plugin + "::M.setup -calls-> " + util + "::M.Picker.find":        ex,
		plugin + "::M.config.on_open -calls-> " + util + "::M.log":       ex,
		util + "::M.Picker.find -calls-> " + util + "::M.log":            ex,
		spec + "::Cart.before_each -calls-> " + cart + "::Cart.new":      ex,
		spec + "::Cart.add -references-> " + spec + "::Cart.before_each": ex,
		// An unknown receiver by unique method name; a global defined in a
		// file nothing requires, by unique name.
		cart + "::apply -calls-> " + cart + "::Cart.discount":                          inf,
		cart + "::apply -calls-> src/helpers.lua::shop_helper":                         inf,
		spec + "::Cart.discount.halves the total -calls-> " + cart + "::Cart.discount": inf,
		// Environment variables.
		cart + "::rate -references-> env:SHOP_RATE":          ex,
		plugin + "::M.setup -configures-> env:PLUGIN_ACTIVE": ex,
		// Rationale.
		cart + "#L28 -rationale_for-> " + cart + "::Cart.recompute": ex,
	})
	g.NoEdges(t,
		// add is a common method name; table.insert is the standard library.
		spec+"::Cart.add -calls-> "+cart+"::Cart.add",
		cart+"::Cart.add -calls-> "+cart+"::Cart.add",
		// A test's title is no name code can call.
		spec+" -references-> "+spec+"::Cart",
	)
}
