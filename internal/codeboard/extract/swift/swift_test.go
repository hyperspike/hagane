package swift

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
		// SwiftPM targets: a declared path, a default path, a test target and
		// an undeclared directory under Sources/.
		"Sources/Kit":        "module",
		"Sources/ShopApp":    "module",
		"Tests/ShopKitTests": "module",
		"Sources/Util":       "module",
		// Outside SwiftPM: beside an Xcode project, and a top-level directory.
		"App/App":      "module",
		"App/AppTests": "module",
		"scripts":      "module",

		"Sources/Kit/Cart.swift::Cart":                  "class",
		"Sources/Kit/Cart.swift::Cart.items":            "field",
		"Sources/Kit/Cart.swift::Cart.init":             "method",
		"Sources/Kit/Cart.swift::Cart.State":            "enum",
		"Sources/Kit/Cart.swift::Cart.State.full":       "enum_member",
		"Sources/Kit/Cart.swift::log":                   "function",
		"Sources/Kit/Item.swift::Item":                  "struct",
		"Sources/Kit/Item.swift::Priced":                "protocol",
		"Sources/Kit/Item.swift::Priced.price":          "field",
		"Sources/Kit/Item.swift::Priced.discounted":     "method",
		"Sources/Kit/Cart+Pricing.swift::Cart.checkout": "method",
		"Sources/Kit/Cart+Pricing.swift::Cart.count":    "field",
		"Sources/ShopApp/main.swift::cart":              "constant",
		"App/App/Support/Haptics.swift::Haptics.buzz":   "method",
		"Sources/Kit/Cart.swift#L18":                    "rationale",
	})
	cart := g.Nodes["Sources/Kit/Cart.swift::Cart"]
	if cart.Summary != "A cart of items." || cart.Signature != "public final class Cart: Priced" || cart.QualifiedName != "ShopKit.Cart" {
		t.Errorf("Cart: %+v", cart)
	}
	if n := g.Nodes["Sources/Kit/Cart.swift::Cart.add"]; n.Signature != "public func add(_ item: Item, count: Int = 1)" ||
		n.Summary != "Adds an item." || n.QualifiedName != "ShopKit.Cart.add" {
		t.Errorf("add: %+v", n)
	}
	if n := g.Nodes["Sources/Kit/Cart+Pricing.swift::Cart.checkout"]; n.QualifiedName != "ShopKit.Cart.checkout" {
		t.Errorf("checkout qualified %q", n.QualifiedName)
	}
	if n := g.Nodes["Sources/Kit"]; n.Name != "ShopKit" || n.QualifiedName != "ShopKit" {
		t.Errorf("module: %+v", n)
	}
	for _, k := range []string{"Tests/ShopKitTests", "Tests/ShopKitTests/CartTests.swift", "App/AppTests",
		"App/AppTests/ModelTests.swift::ModelTests.testTap"} {
		if g.Nodes[k].Attrs["test"] != true {
			t.Errorf("%s not marked test", k)
		}
	}
	if g.Nodes["Sources/Kit/Cart.swift"].Attrs["test"] != nil {
		t.Error("library file marked test")
	}
	g.WantEdges(t, map[string]string{
		// Modules contain their files and are what imports point at.
		"Sources/Kit -contains-> Sources/Kit/Cart.swift":                          ex,
		"Sources/Kit/Cart+Pricing.swift -imports-> Sources/Util":                  ex,
		"Sources/ShopApp/main.swift -imports-> Sources/Kit":                       ex,
		"Tests/ShopKitTests/CartTests.swift -imports-> Sources/Kit":               ex,
		"App/AppTests/ModelTests.swift -imports-> App/App":                        ex,
		"App/App -contains-> App/App/Support/Haptics.swift":                       ex,
		"Sources/Util/Format.swift -contains-> Sources/Util/Format.swift::format": ex,
		// Stated supertypes: protocols are implemented, in the declaration
		// and in extensions in other files.
		"Sources/Kit/Cart.swift::Cart -implements-> Sources/Kit/Item.swift::Priced":         ex,
		"Sources/Kit/Cart.swift::Cart -implements-> Sources/Kit/Item.swift::Discountable":   ex,
		"Sources/Kit/Item.swift::Discountable -implements-> Sources/Kit/Item.swift::Priced": ex,
		// Extension members belong to the extended type.
		"Sources/Kit/Cart.swift::Cart -method-> Sources/Kit/Cart+Pricing.swift::Cart.checkout":   ex,
		"Sources/Kit/Cart.swift::Cart -contains-> Sources/Kit/Cart+Pricing.swift::Cart.count":    ex,
		"Sources/Kit/Cart.swift::Cart.State -contains-> Sources/Kit/Cart.swift::Cart.State.full": ex,
		// Implicit self: members, from the type and from an extension.
		"Sources/Kit/Cart.swift::Cart.add -calls-> Sources/Kit/Cart.swift::Cart.recompute":             ex,
		"Sources/Kit/Cart.swift::Cart.add -references-> Sources/Kit/Cart.swift::Cart.items":            ex,
		"Sources/Kit/Cart.swift::Cart.add -references-> Sources/Kit/Cart.swift::Cart.State.full":       ex,
		"Sources/Kit/Cart+Pricing.swift::Cart.count -references-> Sources/Kit/Cart.swift::Cart.items":  ex,
		"Sources/Kit/Cart.swift::Cart.State.isEmpty -calls-> Sources/Kit/Cart.swift::Cart.State.label": ex,
		// A static property of the enclosing type, from a nested type.
		"Sources/Kit/Cart.swift::Cart.State.label -references-> Sources/Kit/Cart.swift::Cart.shared": ex,
		// A protocol extension's default, through the stated conformance.
		"Sources/Kit/Cart+Pricing.swift::Cart.checkout -calls-> Sources/Kit/Item.swift::Priced.discounted": inf,
		// Module scope: another file's declarations without an import, and
		// the file's own helper rather than another file's fileprivate one.
		"Sources/Kit/Cart.swift::Cart.items -references-> Sources/Kit/Item.swift::Item":                 ex,
		"Sources/Kit/Cart+Pricing.swift::Cart.checkout -calls-> Sources/Kit/Cart+Pricing.swift::helper": ex,
		"App/App/Model.swift::Model.tap -calls-> App/App/Support/Haptics.swift::Haptics.buzz":           ex,
		"Sources/Kit/Cart.swift::Cart.add -calls-> Sources/Kit/Cart.swift::log":                         ex,
		// Through `import Util`, `import ShopKit`, `import struct` and a
		// module-qualified name.
		"Sources/Kit/Cart+Pricing.swift::Cart.description -calls-> Sources/Util/Format.swift::format": ex,
		"Sources/ShopApp/main.swift::cart -references-> Sources/Kit/Cart.swift::Cart.shared":          ex,
		"Sources/ShopApp/main.swift -calls-> Sources/Kit/Item.swift::Item":                            ex,
		"Sources/ShopApp/main.swift -references-> Sources/Kit/Cart.swift::Cart.shared":                ex,
		"Tests/ShopKitTests/CartTests.swift::CartTests.testAdd -calls-> Sources/Kit/Cart.swift::Cart": ex,
		// A method on a local initialised by calling its type.
		"Tests/ShopKitTests/CartTests.swift::CartTests.testAdd -calls-> Sources/Kit/Cart.swift::Cart.add": ex,
		"App/AppTests/ModelTests.swift::ModelTests.testTap -calls-> App/App/Model.swift::Model.tap":       ex,
		// Rationale and the environment.
		"Sources/Kit/Cart.swift#L18 -rationale_for-> Sources/Kit/Cart.swift::Cart.add": ex,
		"Sources/ShopApp/main.swift::url -references-> env:SHOP_URL":                   ex,
		"Sources/ShopApp/main.swift -configures-> env:SHOP_MODE":                       ex,
		"scripts/tool.swift::home -references-> env:TOOL_HOME":                         ex,
	})
	g.NoEdges(t,
		// A parameter named like a member is the parameter.
		"Sources/Kit/Cart.swift::Cart.add -references-> Sources/Kit/Cart+Pricing.swift::Cart.count",
		// fileprivate: not visible from other files of the module.
		"Sources/Kit/Cart+Pricing.swift::Cart.checkout -calls-> Sources/Kit/Item.swift::helper",
		// items.append(): a standard method, not matched by name.
		"Sources/Kit/Cart.swift::Cart.add -calls-> Sources/Util/Format.swift::Log.append",
		// Package.swift is not part of any module.
		"Sources/Kit -contains-> Package.swift",
	)
}

// TestKeys: calls on locals of a stated type, constructors, and protocol
// methods dispatching to their implementations.
func TestKeys(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/keys")
	const k = "Sources/Keys/Keys.swift::"
	const u = "Sources/Keys/Use.swift::"
	g.WantEdges(t, map[string]string{
		// A parameter's stated protocol type, after its label.
		u + "prove -calls-> " + k + "Signer.sign": ex,
		// Calling a type runs its init; the local then has that type.
		u + "make -calls-> " + k + "SoftKey":      ex,
		u + "make -calls-> " + k + "SoftKey.init": ex,
		u + "make -calls-> " + k + "SoftKey.sign": ex,
		// A protocol method can run each conformer's.
		k + "Signer.sign -indirect_call-> " + k + "SoftKey.sign": inf,
		k + "Signer.sign -indirect_call-> " + k + "HardKey.sign": inf,
		// A local of unknown type: its method matched by unique name.
		u + "fallback -calls-> " + k + "Shadow.flicker": inf,
	})
	g.NoEdges(t,
		// Odd has a sign but does not conform.
		k+"Signer.sign -indirect_call-> "+k+"Odd.sign",
		// key is rebound by if let, so its type is unknown there.
		u+"both -calls-> "+k+"Signer.sign",
	)
}
