package typescript

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
	amb = codegraph.ProvenanceAmbiguous
)

func TestShop(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/shop")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"src/lib/money.ts::format":       "function",
		"src/lib/money.ts::CURRENCY":     "constant",
		"src/lib/money.ts::Priced":       "interface",
		"src/lib/money.ts::Priced.price": "method",
		"src/item.ts::Base":              "class",
		"src/item.ts::Item":              "class",
		"src/item.ts::Item.label":        "method",
		"src/item.ts::Item.constructor":  "method",
		"src/cart.ts::Cart":              "namespace",
		"src/cart.ts::Cart.total":        "function",
		"src/cart.ts::Basket.add":        "method",
		"src/cart.ts::overloaded":        "function",
		"web/App.tsx::App":               "function",
		"web/App.tsx::Row":               "function",
		"legacy/util.js::helper":         "function",
		"src/cart.ts#L7":                 "rationale",
	})
	if _, ok := g.Nodes["node_modules/dep/index.js"]; ok {
		t.Error("node_modules extracted")
	}
	if n := g.Nodes["src/lib/money.ts::format"]; n.Summary != "Formats cents." ||
		n.Signature != "function format(cents: number): string" {
		t.Errorf("format: summary %q signature %q", n.Summary, n.Signature)
	}
	if n := g.Nodes["src/item.ts::Item"]; n.Signature != "class Item extends Base implements Priced" {
		t.Errorf("Item signature %q", n.Signature)
	}
	if g.Nodes["legacy/util.js"].Attrs != nil || g.NodeFile["legacy/util.js::helper"] != "legacy/util.js" {
		t.Error("legacy/util.js")
	}
	for _, f := range g.Files {
		want := "typescript"
		if f.Path == "legacy/util.js" {
			want = "javascript"
		}
		if f.Language != want {
			t.Errorf("%s: language %s", f.Path, f.Language)
		}
	}
	if g.Nodes["src/cart.test.ts"].Attrs["test"] != true {
		t.Error("test file not marked")
	}
	g.WantEdges(t, map[string]string{
		// A .js specifier naming a .ts file; tsconfig paths; an index file.
		"src/item.ts -imports-> src/lib/money.ts":                           ex,
		"src/cart.ts -imports-> src/lib/money.ts":                           ex,
		"src/cart.ts -imports-> src/item.ts":                                ex,
		"web/App.tsx -imports-> src/index.ts":                               ex,
		"legacy/util.js -imports-> src/lib/money.ts":                        ex,
		"src/item.ts::Item -inherits-> src/item.ts::Base":                   ex,
		"src/item.ts::Item -implements-> src/lib/money.ts::Priced":          ex,
		"src/item.ts::Item -method-> src/item.ts::Item.price":               ex,
		"src/lib/money.ts::Priced -method-> src/lib/money.ts::Priced.price": ex,
		"src/cart.ts::Cart -contains-> src/cart.ts::Cart.total":             ex,
		// this.describe() is inherited.
		"src/item.ts::Item.label -calls-> src/item.ts::Base.describe": inf,
		// Namespace imports, namespace members and constants.
		"src/cart.ts::Basket.show -calls-> src/lib/money.ts::format":        ex,
		"src/cart.ts::Basket.show -calls-> src/cart.ts::Cart.total":         ex,
		"src/cart.ts::Basket.show -references-> src/lib/money.ts::CURRENCY": ex,
		// Types, through a type-only import and a default import.
		"src/cart.ts::Cart.total -references-> src/lib/money.ts::Priced": ex,
		"src/cart.ts::Basket.add -references-> src/item.ts::Item":        ex,
		"src/cart.ts::Basket -references-> src/item.ts::Item":            ex,
		// i.price(): two methods share the name.
		"src/cart.ts::Cart.total -calls-> src/item.ts::Item.price":        amb,
		"src/cart.ts::Cart.total -calls-> src/lib/money.ts::Priced.price": amb,
		// Through export * and a re-exported default; JSX components.
		"web/App.tsx::App -calls-> src/cart.ts::Basket":      ex,
		"web/App.tsx::App -calls-> src/item.ts::Item":        ex,
		"web/App.tsx::App -calls-> web/App.tsx::Row":         ex,
		"web/App.tsx::App -calls-> src/cart.ts::Basket.add":  inf,
		"web/App.tsx::App -calls-> src/cart.ts::Basket.show": inf,
		"web/App.tsx::Row -calls-> src/item.ts::Item.label":  inf,
		// CommonJS destructuring require.
		"legacy/util.js::helper -calls-> src/lib/money.ts::format": ex,
		"src/cart.test.ts::add -calls-> src/cart.ts::Basket":       ex, // from the test block
		"src/cart.ts#L7 -rationale_for-> src/cart.ts::Cart.total":  ex,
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
		"model.ts::Color.Red":       "enum_member",
		"model.ts::Color.Green":     "enum_member",
		"model.ts::Shape.name":      "field",
		"model.ts::Shape.area":      "method",
		"model.ts::Shape.onChange":  "method",
		"model.ts::Counter.limit":   "field",
		"model.ts::Counter.count":   "field",
		"model.ts::Counter.color":   "field",
		"model.ts::Counter.start":   "field",
		"model.ts::Counter.label":   "field",
		"model.ts::Counter.created": "field",
		"model.ts::Counter.reset":   "method",
		"legacy.js::Box.size":       "field",
	})
	if n := g.Nodes["model.ts::Shape.name"]; n.Summary != "Display name." || n.Signature != "name: string" {
		t.Errorf("Shape.name: %+v", n)
	}
	if n := g.Nodes["model.ts::Counter.count"]; n.StartLine != 15 {
		t.Errorf("count declared at line %d, want its field declaration", n.StartLine)
	}
	if _, ok := g.Nodes["legacy.js::Box.ignored"]; ok {
		t.Error("this inside a nested function declared a field")
	}
	g.WantEdges(t, map[string]string{
		"model.ts::Counter -contains-> model.ts::Counter.count":         ex,
		"model.ts::Color -contains-> model.ts::Color.Red":               ex,
		"model.ts::Counter.color -references-> model.ts::Color":         ex,
		"model.ts::Counter.color -references-> model.ts::Color.Red":     ex,
		"model.ts::Counter.bump -references-> model.ts::Counter.count":  ex,
		"model.ts::Counter.bump -references-> model.ts::Counter.start":  ex,
		"model.ts::Counter.bump -references-> model.ts::Counter.limit":  ex,
		"model.ts::Counter.bump -calls-> model.ts::Counter.reset":       ex,
		"model.ts::Counter.reset -references-> model.ts::Counter.count": ex,
		"model.ts::describe -references-> model.ts::Color.Green":        ex,
		"legacy.js::Box.grow -references-> legacy.js::Box.size":         ex,
	})
	if t.Failed() {
		g.Dump(t)
	}
}

// TestDispatch: new runs the constructor; an interface method can run each
// implementation's, and a base method each override.
func TestDispatch(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/dispatch")
	const s = "src/store.ts::"
	g.WantEdges(t, map[string]string{
		s + "open -calls-> " + s + "MemoryStore":                    ex,
		s + "open -calls-> " + s + "MemoryStore.constructor":        ex,
		s + "Store.get -indirect_call-> " + s + "MemoryStore.get":   inf,
		s + "Base.describe -indirect_call-> " + s + "Loud.describe": inf,
	})
	g.NoEdges(t,
		// Constructing a Base does not run Loud's constructor.
		s+"Base.constructor -indirect_call-> "+s+"Loud.constructor",
	)
}
