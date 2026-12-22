package csharp

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

func TestCSharp(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/shop")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const cart = "src/Shop/Cart.cs::Shop.Orders.Cart"
	g.WantNodes(t, map[string]string{
		"src/Shop/Cart.cs::Shop.Orders": "namespace",
		cart:                            "class",
		cart + ".Add":                   "method",
		cart + "..ctor":                 "method",
		cart + ".Count":                 "property",
		cart + "._items":                "field",
		cart + ".State":                 "enum",
		cart + ".State.Busy":            "enum_member",
		"src/Shop/Cart.Pricing.cs::Shop.Orders.Cart":           "class", // the other part
		"src/Shop/Cart.Pricing.cs::Shop.Orders.Cart.Recompute": "method",
		"src/Shop/Base.cs::Shop.Orders.IPriced":                "interface",
		"src/Shop/Models/Item.cs::Shop.Models.Item":            "record",
		"src/Shop/Models/Item.cs::Shop.Models.Item.Price":      "property", // positional
	})
	if n := g.Nodes[cart]; n.Summary != "A cart of Items." || n.Signature != "public partial class Cart : Base, IPriced" ||
		n.QualifiedName != "Shop.Orders.Cart" {
		t.Errorf("Cart: %+v", n)
	}
	if n := g.Nodes[cart+".Add"]; n.Signature != "public int Add(Item item, int count = 1)" || n.Summary != "Adds an item." {
		t.Errorf("Add: %+v", n)
	}
	if g.Nodes["tests/Shop.Tests/CartTests.cs"].Attrs["test"] != true {
		t.Error("test file not marked")
	}
	g.WantEdges(t, map[string]string{
		// Partial parts: the second defines the first; its members are the
		// type's.
		"src/Shop/Cart.Pricing.cs::Shop.Orders.Cart -defines-> " + cart:          ex,
		cart + " -method-> src/Shop/Cart.Pricing.cs::Shop.Orders.Cart.Recompute": ex,
		// Supertypes in the same namespace; the kind is the target's.
		cart + " -inherits-> src/Shop/Base.cs::Shop.Orders.Base":      ex,
		cart + " -implements-> src/Shop/Base.cs::Shop.Orders.IPriced": ex,
		// [Audited] is AuditedAttribute, in an enclosing namespace.
		cart + " -references-> src/Shop/Audited.cs::Shop.AuditedAttribute": ex,
		// Implicit this into the other part, and back; inherited; a static
		// call; through stated types: a field (via a using alias), var x =
		// new T(), a call's result.
		cart + ".Add -calls-> src/Shop/Cart.Pricing.cs::Shop.Orders.Cart.Recompute":             ex,
		"src/Shop/Cart.Pricing.cs::Shop.Orders.Cart.Recompute -calls-> " + cart + ".Total":      ex,
		"src/Shop/Cart.Pricing.cs::Shop.Orders.Cart.Recompute -references-> " + cart + ".Count": ex,
		cart + ".Add -calls-> src/Shop/Base.cs::Shop.Orders.Base.Audit":                         inf,
		cart + ".Add -calls-> src/Shop/Base.cs::Shop.Orders.Helper.Assist":                      ex,
		cart + ".Add -calls-> src/Shop/Pricing/Pricer.cs::Shop.Pricing.Pricer.Quote":            ex,
		cart + ".Add -calls-> " + cart + ".Total":                                               ex,
		cart + ".Add -calls-> src/Shop/Pricing/Pricer.cs::Shop.Pricing.Quote.Round":             ex,
		cart + ".Add -references-> " + cart + ".Count":                                          ex,
		cart + "._items -references-> src/Shop/Models/Item.cs::Shop.Models.Item":                ex,
		cart + ".Total -references-> " + cart + ".State.Busy":                                   ex,
		// A test project, through usings and a local's stated type.
		"tests/Shop.Tests/CartTests.cs::Shop.Tests.CartTests.Adds -calls-> " + cart + ".Add": ex,
		"tests/Shop.Tests/CartTests.cs::Shop.Tests.CartTests.Adds -calls-> " + cart:          ex,
		// The environment.
		cart + ".Add -references-> env:SHOP_HOME": ex,
	})
	g.NoEdges(t,
		// _items.Add(): a .NET method, not Cart.Add by name.
		cart+".Add -calls-> "+cart+".Add",
		// The other part is not a second type with its own members.
		"src/Shop/Cart.Pricing.cs::Shop.Orders.Cart -method-> src/Shop/Cart.Pricing.cs::Shop.Orders.Cart.Recompute",
	)
}
