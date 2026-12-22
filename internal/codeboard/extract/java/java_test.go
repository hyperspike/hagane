package java

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

func TestJava(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/shop")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"com.shop.*":                       "package",
		"com.shop.util.*":                  "package",
		"com.shop.Cart":                    "class",
		"com.shop.Cart.add":                "method",
		"com.shop.Cart.<init>":             "method", // the constructor
		"com.shop.Cart.items":              "field",
		"com.shop.Cart.State":              "enum",
		"com.shop.Cart.State.BUSY":         "enum_member",
		"com.shop.Cart.Line":               "record",
		"com.shop.Cart.Line.item":          "field", // a record component
		"com.shop.Priced":                  "interface",
		"com.shop.Audited":                 "interface",
		"com.shop.model.Item":              "record",
		"com.shop.CartTest.adds":           "method",
		"examples/Hello.java::Hello":       "class", // the default package: by file
		"examples/Hello.java::Hello.greet": "method",
	})
	cart := g.Nodes["com.shop.Cart"]
	if cart.Summary != "A cart of items." || cart.Signature != "public class Cart extends Base implements Priced" ||
		cart.QualifiedName != "com.shop.Cart" {
		t.Errorf("Cart: %+v", cart)
	}
	if n := g.Nodes["com.shop.Cart.add"]; n.Signature != "public int add(Item item, int count)" || n.Summary != "Adds an item." {
		t.Errorf("add: %+v", n)
	}
	if g.Nodes["com.shop.*"].Summary != "Shopping carts and checkout." {
		t.Errorf("package summary %q", g.Nodes["com.shop.*"].Summary)
	}
	if g.Nodes["com.shop.CartTest"].Attrs["test"] != true {
		t.Error("test class not marked")
	}
	g.WantEdges(t, map[string]string{
		// Packages contain files; imports by name and wildcard.
		"com.shop.* -contains-> src/main/java/com/shop/Cart.java":         ex,
		"src/main/java/com/shop/Cart.java -imports-> com.shop.model.Item": ex,
		"src/main/java/com/shop/Cart.java -imports-> com.shop.util.*":     ex,
		// Supertypes in the same package, without an import.
		"com.shop.Cart -inherits-> com.shop.Base":     ex,
		"com.shop.Cart -implements-> com.shop.Priced": ex,
		// Annotations reference their types.
		"com.shop.Cart -references-> com.shop.Audited": ex,
		// Implicit this; an inherited method; a static call on a class of
		// the package; a static import.
		"com.shop.Cart.add -calls-> com.shop.Cart.recompute":    ex,
		"com.shop.Cart.add -calls-> com.shop.Base.audit":        inf,
		"com.shop.Cart.add -calls-> com.shop.Helper.assist":     ex,
		"com.shop.Cart.add -calls-> com.shop.util.Money.format": ex,
		// Through stated types: a field, var x = new T(), a call's result.
		"com.shop.Cart.add -calls-> com.shop.util.Pricer.quote":         ex,
		"com.shop.Cart.add -calls-> com.shop.Cart.total":                ex,
		"com.shop.Cart.add -calls-> com.shop.util.Quote.round":          ex,
		"com.shop.Cart.add -calls-> com.shop.Cart":                      ex, // new Cart(...)
		"com.shop.Cart.add -references-> com.shop.Cart.count":           ex,
		"com.shop.Cart.items -references-> com.shop.model.Item":         ex,
		"com.shop.Cart.total -references-> com.shop.Cart.State.BUSY":    ex,
		"com.shop.Cart.Line.cost -references-> com.shop.Cart.Line.item": ex,
		// A test, through its local's stated type and a wildcard-free import.
		"com.shop.CartTest.adds -calls-> com.shop.Cart.add":                         ex,
		"com.shop.CartTest.adds -calls-> com.shop.util.Pricer":                      ex,
		"examples/Hello.java::Hello.main -calls-> examples/Hello.java::Hello.greet": ex,
		// Rationale and the environment.
		"com.shop.Cart.add -references-> env:SHOP_HOME": ex,
	})
	g.NoEdges(t,
		// items.add(): a JDK method on a JDK type.
		"com.shop.Cart.add -calls-> com.shop.Cart.add",
		// The parameter named count is not the static field.
		"com.shop.Cart.add -references-> com.shop.Cart.count#field",
	)
}
