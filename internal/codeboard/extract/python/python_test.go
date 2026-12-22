package python

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
)

func TestShop(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/shop")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"shop/cart.py":                 "file",
		"shop/cart.py::Base":           "class",
		"shop/cart.py::Cart":           "class",
		"shop/cart.py::Cart.add":       "method",
		"shop/cart.py::Cart.size":      "method",
		"shop/cart.py::MAX_ITEMS":      "constant",
		"shop/items.py::price_of":      "function",
		"shop/items.py::Item.checkout": "method",
		"app.py::main":                 "function",
		"shop/cart.py#L27":             "rationale",
	})
	cart := g.Nodes["shop/cart.py::Cart"]
	if cart.QualifiedName != "shop.cart.Cart" || cart.Summary != "A shopping cart.\n\nHolds lines." ||
		cart.Signature != "class Cart(Base)" || cart.StartLine != 16 {
		t.Errorf("Cart node: %+v", cart)
	}
	if add := g.Nodes["shop/cart.py::Cart.add"]; add.Signature != "def add(self, item: Item) -> None" {
		t.Errorf("add signature %q", add.Signature)
	}
	if g.Nodes["shop/__init__.py"].Summary != "Shop package." {
		t.Errorf("package docstring: %q", g.Nodes["shop/__init__.py"].Summary)
	}
	if g.Nodes["tests/test_cart.py::test_add"].Attrs["test"] != true {
		t.Error("test file not marked")
	}
	g.WantEdges(t, map[string]string{
		"shop/cart.py -imports-> shop/items.py":               ex,
		"shop/__init__.py -imports-> shop/cart.py":            ex,
		"app.py -imports-> shop/cart.py":                      ex,
		"app.py -imports-> shop/__init__.py":                  ex,
		"app.py -imports-> shop/items.py":                     ex,
		"shop/cart.py -contains-> shop/cart.py::Cart":         ex,
		"shop/cart.py::Cart -method-> shop/cart.py::Cart.add": ex,
		"shop/cart.py::Cart -inherits-> shop/cart.py::Base":   ex,
		// Through a from-import and a module alias.
		"shop/cart.py::Cart.total -calls-> shop/items.py::price_of": ex,
		"shop/cart.py::Cart.dump -calls-> shop/items.py::name_of":   ex,
		// Type annotations and module constants.
		"shop/cart.py::Cart.add -references-> shop/items.py::Item":     ex,
		"shop/cart.py::Cart.add -references-> shop/cart.py::MAX_ITEMS": ex,
		// self.describe() is inherited from Base.
		"shop/cart.py::Cart.dump -calls-> shop/cart.py::Base.describe": inf,
		// The property setter merges into the getter's node.
		"shop/cart.py::Cart.size -calls-> shop/cart.py::Cart.reset": ex,
		// A re-export through shop/__init__.py, a star import, and a dotted
		// import.
		"app.py::main -calls-> shop/cart.py::Cart":  ex,
		"app.py::main -calls-> shop/items.py::Item": ex,
		// Receivers of unknown type: matched by unique method name.
		"app.py::main -calls-> shop/cart.py::Cart.add":             inf,
		"app.py::main -calls-> shop/cart.py::Cart.total":           inf,
		"app.py::main -calls-> shop/items.py::Item.checkout":       inf,
		"app.py -calls-> app.py::main":                             ex,
		"tests/test_cart.py::test_add -calls-> shop/cart.py::Cart": ex,
		"shop/cart.py#L27 -rationale_for-> shop/cart.py::Cart.add": ex,
	})
	g.NoEdges(t,
		// Cart.size is never called; constructors do not reference each other.
		"app.py::main -calls-> shop/cart.py::Cart.size",
		"shop/cart.py::Cart.__init__ -references-> shop/items.py::Item.__init__",
	)
	if t.Failed() {
		g.Dump(t)
	}
}

func TestConditionalDefinitions(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/conditional")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"compat.py::fast_path":     "function",
		"compat.py::Accelerated":   "class",
		"compat.py::CLEANED":       "constant",
		"compat.py::slow_path":     "function",
		"compat.py::InWith":        "class",
		"compat.py::in_loop":       "function",
		"compat.py::Three":         "class",
		"compat.py::Three.typed":   "method",
		"compat.py::Three.untyped": "method",
		"compat.py::outer":         "function",
	})
	// Platform variants merge into one node spanning the first variant.
	if n := g.Nodes["compat.py::slow_path"]; n.StartLine != 20 {
		t.Errorf("slow_path starts at %d", n.StartLine)
	}
	if _, ok := g.Nodes["compat.py::inner"]; ok {
		t.Error("function-local definition emitted as a module member")
	}
	g.WantEdges(t, map[string]string{
		"compat.py::fast_path -calls-> compat.py::slow_path":     ex,
		"compat.py::Three.untyped -calls-> compat.py::fast_path": ex,
	})
	if t.Failed() {
		g.Dump(t)
	}
}

func TestFields(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/fields")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"model.py::Color.RED":      "enum_member",
		"model.py::Color.GREEN":    "enum_member",
		"model.py::Color._ignore_": "field",
		"model.py::Point.x":        "field",
		"model.py::Point.y":        "field",
		"model.py::Counter.limit":  "field",
		"model.py::Counter.count":  "field",
		"model.py::Counter.first":  "field",
		"model.py::Counter.last":   "field",
		"model.py::Counter.extra":  "field",
	})
	if n := g.Nodes["model.py::Counter.count"]; n.StartLine != 22 || n.Signature != "self.count = start" ||
		n.QualifiedName != "model.Counter.count" {
		t.Errorf("count: %+v", n)
	}
	for _, k := range []string{"model.py::Point.__slots__", "model.py::Counter.other", "model.py::Counter.make.count"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	g.WantEdges(t, map[string]string{
		"model.py::Counter -contains-> model.py::Counter.count": ex,
		"model.py::Color -contains-> model.py::Color.RED":       ex,
		// Reads and writes through self, a field used as a receiver, and a
		// class attribute through the class.
		"model.py::Counter.bump -references-> model.py::Counter.count":  ex,
		"model.py::Counter.bump -references-> model.py::Counter.limit":  ex,
		"model.py::Counter.reset -references-> model.py::Counter.extra": ex,
		"model.py::Counter.bump -calls-> model.py::Counter.reset":       ex,
		"model.py::Counter.bump -references-> model.py::Color.RED":      ex,
		"model.py::origin -references-> model.py::Point.x":              ex,
		// An inherited field.
		"model.py::Child.show -references-> model.py::Counter.count": inf,
	})
	if t.Failed() {
		g.Dump(t)
	}
}

// Imports under if TYPE_CHECKING: and if __name__ == "__main__": do not
// run when the module is imported, so they are imports_deferred edges (and
// a.py and b.py do not form an import cycle); the else of a TYPE_CHECKING
// block does run. The names still bind: a.py's use of b resolves.
func TestDeferredImports(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/deferred")
	g.WantEdges(t, map[string]string{
		"pkg/a.py -imports-> pkg/c.py":          ex,
		"pkg/a.py -imports_deferred-> pkg/b.py": ex,
		"pkg/b.py -imports-> pkg/a.py":          ex,
		"pkg/b.py -imports-> pkg/c.py":          ex,
		"pkg/b.py::B.go -calls-> pkg/a.py::run": ex,
	})
	g.NoEdges(t, "pkg/a.py -imports-> pkg/b.py", "pkg/b.py -imports_deferred-> pkg/c.py")
}
