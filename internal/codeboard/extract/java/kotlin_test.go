package java

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

func TestKotlin(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/kotlin")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"com.shop.*":                   "package",
		"com.shop.util.*":              "package",
		"com.shop.legacy.*":            "package",
		"com.shop.Cart":                "class",
		"com.shop.Cart.id":             "field", // a val constructor parameter
		"com.shop.Cart.items":          "field",
		"com.shop.Cart.pricer":         "field",
		"com.shop.Cart.<init>":         "method", // primary, secondary and init
		"com.shop.Cart.add":            "method",
		"com.shop.Cart.empty":          "method", // the companion's, under the class
		"com.shop.Cart.MAX":            "field",
		"com.shop.Cart.Companion":      "field",
		"com.shop.Cart.State":          "enum",
		"com.shop.Cart.State.BUSY":     "enum_member",
		"com.shop.Priced":              "interface",
		"com.shop.Audited":             "interface", // an annotation class
		"com.shop.Helper":              "class",     // an object
		"com.shop.Cart.discount":       "method",    // an extension
		"com.shop.checkout":            "function",  // top-level
		"com.shop.Carts":               "type",
		"com.shop.util.format":         "function",
		"com.shop.util.Money.of":       "method",
		"com.shop.legacy.Ledger":       "class", // Java, beside Kotlin
		"com.shop.CartTest.adds items": "method",
	})
	cart := g.Nodes["com.shop.Cart"]
	if cart.Summary != "A cart of items." ||
		cart.Signature != "data class Cart(val id: String, private val items: MutableList<Item> = mutableListOf()) : Base(id), Priced" {
		t.Errorf("Cart: %+v", cart)
	}
	if n := g.Nodes["com.shop.Cart.add"]; n.Signature != "fun add(item: Item, count: Int = 1): Int" || n.Summary != "Adds an item." {
		t.Errorf("add: %+v", n)
	}
	if n := g.Nodes["com.shop.Cart.discount"]; n.Attrs["receiver"] != "Cart" {
		t.Errorf("discount: %+v", n)
	}
	test := g.Nodes["com.shop.CartTest.adds items"]
	if test.Attrs["test_kind"] != "test" || test.Attrs["test_framework"] != "junit5" || test.Attrs["test_id"] != "com.shop.CartTest#adds items" {
		t.Errorf("test: %+v", test.Attrs)
	}
	if g.Nodes["com.shop.CartTest.setUp"].Attrs["test_kind"] != "setup" {
		t.Error("setUp not marked setup")
	}
	g.WantEdges(t, map[string]string{
		"com.shop.* -contains-> src/main/kotlin/com/shop/Cart.kt":            ex,
		"src/main/kotlin/com/shop/Cart.kt -imports-> com.shop.util.Pricer":   ex,
		"src/main/kotlin/com/shop/Cart.kt -imports-> com.shop.util.format":   ex,
		"src/main/kotlin/com/shop/Cart.kt -imports-> com.shop.legacy.Ledger": ex,
		"com.shop.Cart -inherits-> com.shop.Base":                            ex,
		"com.shop.Cart -implements-> com.shop.Priced":                        ex,
		"com.shop.Cart -references-> com.shop.Audited":                       ex,
		"com.shop.Cart.<init> -calls-> com.shop.Base.audit":                  inf,
		"com.shop.Cart.add -calls-> com.shop.Cart.recompute":                 ex,
		"com.shop.Cart.add -calls-> com.shop.util.Pricer.quote":              ex, // through the field's constructed type
		"com.shop.Cart.add -calls-> com.shop.util.Quote.round":               ex, // through a local and a return type
		"com.shop.Cart.add -calls-> com.shop.legacy.Ledger.record":           ex, // Kotlin to Java
		"com.shop.Cart.add -calls-> com.shop.util.Money.of":                  ex, // through an import alias
		"com.shop.Cart.add -calls-> com.shop.util.format":                    ex, // an imported top-level function
		"com.shop.Cart.add -calls-> com.shop.Cart.total":                     ex,
		"com.shop.Cart.add -references-> com.shop.Cart.items":                ex,
		"com.shop.Cart.recompute -calls-> com.shop.Helper.assist":            ex,
		"com.shop.Cart.recompute -references-> env:SHOP_HOME":                ex,
		"com.shop.Cart.empty -calls-> com.shop.Cart":                         ex,
		"com.shop.Cart.empty -calls-> com.shop.Cart.<init>":                  ex,
		"com.shop.Cart.pricer -calls-> com.shop.util.Pricer":                 ex,
		"com.shop.checkout -calls-> com.shop.Cart.discount":                  ex, // an extension, through the parameter's type
		"com.shop.checkout -calls-> com.shop.Cart.empty":                     ex,
		"com.shop.checkout -calls-> com.shop.Cart.add":                       ex, // in apply { }
		"com.shop.checkout -calls-> com.shop.Cart.recompute2":                ex, // in with(cart) { }
		"com.shop.checkout -calls-> com.shop.Cart.total":                     ex, // it in let { }
		"com.shop.checkout -references-> com.shop.Cart.MAX":                  ex,
		"com.shop.Cart.discount -calls-> com.shop.Cart.total":                ex, // implicit this of an extension
		"com.shop.Carts -references-> com.shop.Cart":                         ex,
		"com.shop.util.format -calls-> com.shop.util.Money.of":               ex,
		"com.shop.legacy.Ledger.record -calls-> com.shop.Cart.add":           ex, // Java to Kotlin
		"com.shop.legacy.Ledger.record -calls-> com.shop.Cart.empty":         ex, // through Companion
		"com.shop.CartTest.adds items -calls-> com.shop.Cart.add":            ex,
		"com.shop.CartTest.setUp -calls-> com.shop.Cart":                     ex,
		"scripts/hello.kts -imports-> com.shop.checkout":                     ex,
	})
	// kotest: containers and tests under the spec, each with its own calls.
	spec := "com.shop.CartSpec."
	g.WantNodes(t, map[string]string{
		spec + "cart":               "test",
		spec + "cart.adds items":    "test",
		spec + "beforeTest":         "test",
		"com.shop.TotalSpec.totals": "test",
		"com.shop.CheckoutSpec.a cart.checked out.it is discounted": "test",
	})
	if a := g.Nodes[spec+"cart.adds items"].Attrs; a["test_kind"] != "test" || a["test_framework"] != "kotest" ||
		a["test_id"] != "com.shop.CartSpec -- cart -- adds items" {
		t.Errorf("kotest test: %+v", a)
	}
	if a := g.Nodes[spec+"cart"].Attrs; a["test_kind"] != "suite" {
		t.Errorf("kotest container: %+v", a)
	}
	if a := g.Nodes[spec+"beforeTest"].Attrs; a["test_kind"] != "setup" {
		t.Errorf("kotest hook: %+v", a)
	}
	g.WantEdges(t, map[string]string{
		spec + "cart.adds items -calls-> com.shop.Cart.add":                                    ex, // the spec's local
		spec + "beforeTest -calls-> com.shop.Cart.empty":                                       ex,
		"com.shop.TotalSpec.totals -calls-> com.shop.Cart.total":                               ex,
		"com.shop.CheckoutSpec.a cart.checked out.it is discounted -calls-> com.shop.checkout": ex,
		"com.shop.CartSpec -calls-> com.shop.Cart":                                             ex, // the spec's own statements
	})
	g.NoEdges(t,
		// items.add(): a standard-library call on a standard-library type.
		"com.shop.Cart.add -calls-> com.shop.Cart.add",
	)
}
