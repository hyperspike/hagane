package rust

import (
	"strings"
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
		"cart/src/lib.rs::Cart":                            "struct",
		"cart/src/lib.rs::Priced":                          "trait",
		"cart/src/lib.rs::Priced.price":                    "method",
		"cart/src/lib.rs::Cart.new":                        "method",
		"cart/src/lib.rs::<Cart as std::fmt::Display>.fmt": "method",
		"cart/src/lib.rs::inner":                           "module",
		"cart/src/lib.rs::inner.helper":                    "function",
		"cart/src/lib.rs::tests.adds":                      "function",
		"cart/src/item.rs::Item.new":                       "method",
		"cart/src/item.rs::<Item as Priced>.price":         "method",
		"cart/src/money/mod.rs::format":                    "function",
		"app/src/main.rs::main":                            "function",
		"app/src/main.rs::log":                             "macro",
		"cart/src/lib.rs#L28":                              "rationale",
	})
	if _, ok := g.Nodes["target/debug/build.rs"]; ok {
		t.Error("target/ extracted")
	}
	cart := g.Nodes["cart/src/lib.rs::Cart"]
	if cart.Summary != "A cart of items." || cart.Signature != "pub struct Cart" || cart.QualifiedName != "shop_cart::Cart" {
		t.Errorf("Cart: %+v", cart)
	}
	if n := g.Nodes["cart/src/lib.rs::inner.helper"]; n.QualifiedName != "shop_cart::inner::helper" ||
		n.Signature != "pub fn helper() -> u64" {
		t.Errorf("helper: %+v", n)
	}
	if n := g.Nodes["cart/src/item.rs::Item.new"]; n.QualifiedName != "shop_cart::item::Item::new" {
		t.Errorf("Item::new qualified %q", n.QualifiedName)
	}
	if g.Nodes["cart/src/lib.rs"].Summary != "Shopping carts." {
		t.Errorf("crate docs %q", g.Nodes["cart/src/lib.rs"].Summary)
	}
	g.WantEdges(t, map[string]string{
		// mod declarations, a mod.rs module, use paths and another crate.
		"cart/src/lib.rs -imports-> cart/src/item.rs":      ex,
		"cart/src/lib.rs -imports-> cart/src/money/mod.rs": ex,
		"cart/src/item.rs -imports-> cart/src/lib.rs":      ex,
		"app/src/main.rs -imports-> cart/src/lib.rs":       ex,
		// impl blocks attach methods to their type, in any file.
		"cart/src/lib.rs::Cart -method-> cart/src/lib.rs::Cart.new":                        ex,
		"cart/src/lib.rs::Cart -method-> cart/src/lib.rs::<Cart as std::fmt::Display>.fmt": ex,
		"cart/src/item.rs::Item -method-> cart/src/item.rs::<Item as Priced>.price":        ex,
		"cart/src/item.rs::Item -implements-> cart/src/lib.rs::Priced":                     ex,
		"cart/src/lib.rs::Priced -method-> cart/src/lib.rs::Priced.price":                  ex,
		"cart/src/lib.rs::inner -contains-> cart/src/lib.rs::inner.helper":                 ex,
		// Through `use crate::money::format`, self in a trait, and a
		// pub use re-export.
		"cart/src/lib.rs::Priced.label -calls-> cart/src/money/mod.rs::format": ex,
		"cart/src/lib.rs::Priced.label -calls-> cart/src/lib.rs::Priced.price": ex,
		"cart/src/lib.rs::Cart.add -references-> cart/src/item.rs::Item":       ex,
		// super:: from an inline module.
		"cart/src/lib.rs::inner.helper -calls-> cart/src/money/mod.rs::cents": ex,
		// Inside a macro's token tree: a free function and self.method().
		"cart/src/lib.rs::<Cart as std::fmt::Display>.fmt -calls-> cart/src/money/mod.rs::format": ex,
		"cart/src/lib.rs::<Cart as std::fmt::Display>.fmt -calls-> cart/src/lib.rs::Cart.total":   ex,
		// i.price(): the trait's method and one implementation.
		"cart/src/lib.rs::Cart.total -calls-> cart/src/lib.rs::Priced.price":            amb,
		"cart/src/lib.rs::Cart.total -calls-> cart/src/item.rs::<Item as Priced>.price": amb,
		// A test module using `use super::*`.
		"cart/src/lib.rs::tests.adds -calls-> cart/src/lib.rs::Cart.new":   ex,
		"cart/src/lib.rs::tests.adds -calls-> cart/src/item.rs::Item.new":  ex,
		"cart/src/lib.rs::tests.adds -calls-> cart/src/lib.rs::Cart.add":   ex, // c = Cart::new()
		"cart/src/lib.rs::tests.adds -calls-> cart/src/lib.rs::Cart.total": inf,
		// Another workspace crate by name; a macro and a call inside it.
		"app/src/main.rs::main -calls-> cart/src/lib.rs::Cart.new":       ex,
		"app/src/main.rs::main -calls-> cart/src/item.rs::Item.new":      ex,
		"app/src/main.rs::main -calls-> cart/src/lib.rs::inner.helper":   ex,
		"app/src/main.rs::main -calls-> app/src/main.rs::log":            ex,
		"app/src/main.rs::main -calls-> app/src/main.rs::checkout":       ex,
		"app/src/main.rs::checkout -references-> cart/src/lib.rs::Cart":  ex,
		"app/src/main.rs::checkout -calls-> cart/src/lib.rs::Cart.total": ex, // c: &Cart
		"cart/src/lib.rs#L28 -rationale_for-> cart/src/lib.rs::Cart.add": ex,
	})
	g.NoEdges(t,
		// push and iter are standard methods, never matched by name.
		"cart/src/lib.rs::Cart.add -calls-> cart/src/lib.rs::Cart.add",
	)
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
		"src/lib.rs::Counter.count": "field",
		"src/lib.rs::Counter.tag":   "field",
		// The getter keeps the plain key; the field it reads is suffixed.
		"src/lib.rs::Counter.len":       "method",
		"src/lib.rs::Counter.len#field": "field",
		"src/lib.rs::Tag.Plain":         "enum_member",
		"src/lib.rs::Tag.Labeled":       "enum_member",
		"src/lib.rs::Tag.Weighted":      "enum_member",
	})
	if n := g.Nodes["src/lib.rs::Counter.count"]; n.Summary != "Current count." || n.Signature != "pub count: u32" ||
		!strings.HasSuffix(n.QualifiedName, "::Counter::count") {
		t.Errorf("count: %+v", n)
	}
	for k := range g.Nodes {
		if strings.HasPrefix(k, "src/lib.rs::Pair.") {
			t.Errorf("tuple struct field emitted: %s", k)
		}
	}
	g.WantEdges(t, map[string]string{
		"src/lib.rs::Counter -contains-> src/lib.rs::Counter.count":     ex,
		"src/lib.rs::Counter -contains-> src/lib.rs::Counter.len#field": ex,
		"src/lib.rs -contains-> src/lib.rs::Counter.count":              ex,
		"src/lib.rs::Tag -contains-> src/lib.rs::Tag.Plain":             ex,
		"src/lib.rs::Counter.tag -references-> src/lib.rs::Tag":         ex,
		// Struct literals, including Self { } and shorthand fields.
		"src/lib.rs::Counter.new -references-> src/lib.rs::Counter.count":     ex,
		"src/lib.rs::Counter.new -references-> src/lib.rs::Counter.len#field": ex,
		"src/lib.rs::make -references-> src/lib.rs::Counter.len#field":        ex,
		// Enum members through paths.
		"src/lib.rs::Counter.new -references-> src/lib.rs::Tag.Plain":    ex,
		"src/lib.rs::make -references-> src/lib.rs::Tag.Weighted":        ex,
		"src/lib.rs::Counter.bump -references-> src/lib.rs::Tag.Labeled": ex,
		// self.field reads and writes; self.len() is the method.
		"src/lib.rs::Counter.len -references-> src/lib.rs::Counter.len#field": ex,
		"src/lib.rs::Counter.bump -references-> src/lib.rs::Counter.count":    ex,
		"src/lib.rs::Counter.bump -references-> src/lib.rs::Counter.tag":      ex,
		"src/lib.rs::Counter.bump -calls-> src/lib.rs::Counter.len":           ex,
	})
	g.NoEdges(t, "src/lib.rs::Counter.bump -references-> src/lib.rs::Counter.len#field")
	if t.Failed() {
		g.Dump(t)
	}
}

// TestTypedLocals: method calls on locals of a stated type resolve through
// it, trait methods dispatch to their implementations, and an impl for
// Arc<T> belongs to T.
func TestTypedLocals(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/typed")
	const l = "src/lib.rs::"
	g.WantEdges(t, map[string]string{
		// dyn Trait, impl Trait and a bound type parameter: the trait.
		l + "through_dyn -calls-> " + l + "Backend.status":   ex,
		l + "through_impl -calls-> " + l + "Backend.status":  ex,
		l + "through_bound -calls-> " + l + "Backend.status": ex,
		// T::new()?, a struct literal, and fields of a typed local.
		l + "built -calls-> " + l + "Daemon.run":      ex,
		l + "literal -calls-> " + l + "Flags.resolve": ex,
		l + "fields -calls-> " + l + "Flags.resolve":  ex,
		// The trait's method can run each implementation, the Arc<App> one
		// included.
		l + "Backend.status -indirect_call-> " + l + "<Fake as Backend>.status":   inf,
		l + "Backend.status -indirect_call-> " + l + "<App as Backend>.status":    inf,
		l + "App -implements-> " + l + "Backend":                                  ex,
		l + "Backend.status -indirect_call-> " + l + "<Daemon as Backend>.status": inf,
		l + "through_arc -calls-> " + l + "App.inherent":                          ex,
		l + "rebound -calls-> " + l + "Daemon.run":                                inf, // by name
		// A type outside the corpus: matched by name, as before.
		l + "external -calls-> " + l + "Signer.sign_once": inf,
	})
	g.NoEdges(t,
		// The trait's dispatch goes to the trait impl, not to Daemon's
		// inherent status.
		l+"Backend.status -indirect_call-> "+l+"Daemon.status",
		// d is bound twice, once by a match arm: its type is unknown.
		l+"rebound -calls-> "+l+"Daemon.status",
	)
}

// TestDBus: zbus interfaces and proxies meet at a node per member, so a
// proxy's caller reaches the method that serves it.
func TestDBus(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/dbus", Extractor{})
	const (
		srv   = "daemon/src/main.rs::"
		bus   = "bus/src/lib.rs::"
		login = srv + "dbus:com.example.Vpn1.StartLogin"
	)
	g.WantNodes(t, map[string]string{
		login:                                   "rpc",
		srv + "dbus:com.example.Vpn1.Reconnect": "rpc",
		srv + "dbus:com.example.Vpn1.Connected": "rpc",
		bus + "VpnProxy":                        "struct",
		bus + "VpnProxyBlocking":                "struct",
	})
	if n := g.Nodes[login]; n.QualifiedName != "com.example.Vpn1.StartLogin" {
		t.Errorf("member qualified %q", n.QualifiedName)
	}
	g.WantEdges(t, map[string]string{
		srv + "Service.start_login -implements-> " + login:                                     ex,
		srv + "Service.reconnect_now -implements-> " + srv + "dbus:com.example.Vpn1.Reconnect": ex,
		srv + "Service.connected -implements-> " + srv + "dbus:com.example.Vpn1.Connected":     ex,
		bus + "Vpn.start_login -calls-> " + login:                                              ex,
		bus + "Vpn.reconnect -calls-> " + srv + "dbus:com.example.Vpn1.Reconnect":              ex,
		bus + "VpnProxy -implements-> " + bus + "Vpn":                                          ex,
		// Through the generated proxy type, and on to the server.
		"gui/src/main.rs::login -calls-> " + bus + "Vpn.start_login":    ex,
		bus + "Vpn.start_login -calls-> " + srv + "Service.start_login": inf,
	})
	if _, ok := g.Nodes[srv+"dbus:com.example.Vpn1.Changed"]; ok {
		t.Error("a signal became a member node")
	}
	g.NoEdges(t, bus+"Vpn.changed -calls-> "+srv+"dbus:com.example.Vpn1.Changed")
}
