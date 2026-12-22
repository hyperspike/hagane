package cfamily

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

func TestC(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/net")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"include/net/conn.h::conn":                 "struct",
		"include/net/conn.h::conn.fd":              "field",
		"include/net/conn.h::conn.retries":         "field", // an anonymous struct member's field
		"include/net/conn.h::conn_err":             "struct",
		"include/net/conn.h::conn_state":           "enum",
		"include/net/conn.h::conn_state.CONN_BUSY": "enum_member",
		"include/net/conn.h::conn_open":            "function",
		"include/net/conn.h::conn_count":           "variable",
		"include/net/conn.h::CONN_FD":              "macro",
		"include/net/conn.h::CONN_MAX":             "macro",
		"include/net/api.h::net_version":           "function", // behind an export macro
		"src/conn.c::conn_open":                    "function",
		"src/conn.c::retry":                        "function",
		"src/conn.c#L13":                           "rationale",
	})
	for _, k := range []string{
		"include/net/conn.h::NET_CONN_H", // an include guard
		"include/net/conn.h::conn.conn",  // typedef struct conn conn
		"src/conn.c::dead",               // #if 0
	} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	if n := g.Nodes["include/net/conn.h::conn_open"]; n.Signature != "int conn_open(struct conn *c, int port)" ||
		n.Summary != "Opens a connection." {
		t.Errorf("conn_open: %+v", n)
	}
	if n := g.Nodes["include/net/conn.h::conn_state.CONN_BUSY"]; n.QualifiedName != "CONN_BUSY" {
		t.Errorf("enumerator qualified %q", n.QualifiedName)
	}
	g.WantEdges(t, map[string]string{
		// Includes: relative, by unique suffix, and ambiguous.
		"src/conn.c -imports-> src/util.h":         ex,
		"src/main.c -imports-> include/net/conn.h": ex,
		"src/conn.c -imports-> include/net/conn.h": inf,
		"src/conn.c -imports-> a/config.h":         amb,
		"src/conn.c -imports-> b/config.h":         amb,
		// Definitions define their declarations.
		"src/conn.c::conn_open -defines-> include/net/conn.h::conn_open":   ex,
		"src/conn.c::conn_count -defines-> include/net/conn.h::conn_count": ex,
		"src/util.c::util_log -defines-> src/util.h::util_log":             ex,
		// Calls resolve to what the caller sees: the header's declaration,
		// a same-file static function, a static inline in a header, and
		// a function-like macro.
		"src/main.c::main -calls-> include/net/conn.h::conn_open":                      ex,
		"src/main.c::main -calls-> include/net/api.h::net_version":                     ex,
		"src/conn.c::conn_open -calls-> src/util.h::util_log":                          ex,
		"src/conn.c::conn_open -calls-> src/conn.c::retry":                             ex,
		"src/conn.c::conn_open -calls-> include/net/conn.h::conn_ok":                   ex,
		"src/conn.c::conn_open -calls-> include/net/conn.h::CONN_FD":                   ex,
		"include/net/conn.h::CONN_FD -calls-> include/net/conn.h::conn_fd_of":          ex,
		"src/conn.c::retry -references-> include/net/conn.h::CONN_MAX":                 ex,
		"src/conn.c::conn_open -references-> include/net/conn.h::conn_state.CONN_BUSY": ex,
		"src/conn.c::conn_open -references-> include/net/conn.h::conn":                 ex,
		// A function pointer through a typed parameter's fields.
		"src/conn.c::conn_open -references-> include/net/conn.h::conn.ops":       ex,
		"src/conn.c::conn_open -references-> include/net/conn.h::conn_ops.close": ex,
		// No declaration in sight: the unique external definition.
		"src/main.c::main -calls-> src/extra.c::undeclared_fn": inf,
		// Rationale and the environment.
		"src/conn.c#L13 -rationale_for-> src/conn.c::conn_open": ex,
		"src/conn.c::conn_open -references-> env:NET_HOST":      ex,
		"src/main.c::configure -configures-> env:NET_MODE":      ex,
	})
	g.NoEdges(t,
		// A local named like a global is the local.
		"src/conn.c::conn_open -references-> include/net/conn.h::conn_count",
		"src/conn.c::conn_open -references-> src/conn.c::conn_count",
		// #if 0 is skipped.
		"src/conn.c -contains-> src/conn.c::dead",
	)
}

func TestCPP(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/net")
	g.WantNodes(t, map[string]string{
		"cpp/include/shop/cart.hpp::shop":                 "namespace",
		"cpp/include/shop/cart.hpp::shop.Cart":            "class",
		"cpp/include/shop/cart.hpp::shop.Cart.add":        "method",
		"cpp/include/shop/cart.hpp::shop.Cart.count":      "field",
		"cpp/include/shop/cart.hpp::shop.Cart.State":      "enum",
		"cpp/include/shop/cart.hpp::shop.Cart.State.Busy": "enum_member",
		"cpp/src/cart.cpp::shop.Cart.add":                 "method",
		"cpp/src/cart.cpp::shop.Cart.total":               "method",
		"cpp/src/cart.cpp::shop.helper2":                  "function",
		"cpp/src/cart.cpp::helper":                        "function",
		"cpp/src/internal.h::shop.helper2":                "function",
		"cpp/tests/cart_test.cc::TEST(CartTest, Adds)":    "function",
	})
	cart := g.Nodes["cpp/include/shop/cart.hpp::shop.Cart"]
	if cart.QualifiedName != "shop::Cart" || cart.Summary != "A cart of items." || cart.Signature != "class Cart : public Base" {
		t.Errorf("Cart: %+v", cart)
	}
	if n := g.Nodes["cpp/include/shop/cart.hpp::shop.Cart.State.Busy"]; n.QualifiedName != "shop::Cart::State::Busy" {
		t.Errorf("scoped enumerator qualified %q", n.QualifiedName)
	}
	if g.Nodes["cpp/tests/cart_test.cc"].Attrs["test"] != true {
		t.Error("test file not marked")
	}
	g.WantEdges(t, map[string]string{
		"cpp/include/shop/cart.hpp::shop.Cart -inherits-> cpp/include/shop/base.hpp::shop.Base": ex,
		"cpp/include/shop/cart.hpp::shop -contains-> cpp/include/shop/cart.hpp::shop.Cart":      ex,
		// Out-of-line members, a static member and a namespace function
		// define their declarations; the class keeps only the declaration.
		"cpp/src/cart.cpp::shop.Cart.add -defines-> cpp/include/shop/cart.hpp::shop.Cart.add":     ex,
		"cpp/src/cart.cpp::shop.Cart.total -defines-> cpp/include/shop/cart.hpp::shop.Cart.total": ex,
		"cpp/src/cart.cpp::shop.Cart.count -defines-> cpp/include/shop/cart.hpp::shop.Cart.count": ex,
		"cpp/src/cart.cpp::shop.helper2 -defines-> cpp/src/internal.h::shop.helper2":              ex,
		// Implicit this in an out-of-line member: a member, a nested enum,
		// a field; an anonymous-namespace function.
		"cpp/src/cart.cpp::shop.Cart.add -calls-> cpp/include/shop/cart.hpp::shop.Cart.recompute":       ex,
		"cpp/src/cart.cpp::shop.Cart.add -references-> cpp/include/shop/cart.hpp::shop.Cart.State.Busy": ex,
		"cpp/src/cart.cpp::shop.Cart.add -references-> cpp/include/shop/cart.hpp::shop.Cart.items_":     ex,
		"cpp/src/cart.cpp::shop.Cart.add -calls-> cpp/src/cart.cpp::helper":                             ex,
		// this->x, and a namespace function from a member defined at
		// global scope (shop::Cart::total finds shop::helper2).
		"cpp/src/cart.cpp::shop.Cart.total -references-> cpp/include/shop/cart.hpp::shop.Cart.size_": ex,
		"cpp/src/cart.cpp::shop.Cart.total -calls-> cpp/src/cart.cpp::shop.helper2":                  ex,
		// An inherited method through implicit this.
		"cpp/include/shop/cart.hpp::shop.Cart.recompute -calls-> cpp/include/shop/base.hpp::shop.Base.audit": inf,
		// using namespace; a local's stated type; new; a static member.
		"cpp/src/main.cpp::main -calls-> cpp/include/shop/cart.hpp::shop.Cart":                           ex,
		"cpp/src/main.cpp::main -calls-> cpp/include/shop/cart.hpp::shop.Cart.add":                       ex,
		"cpp/src/main.cpp::main -calls-> cpp/include/shop/cart.hpp::shop.Cart.total":                     ex,
		"cpp/src/main.cpp::main -references-> cpp/include/shop/cart.hpp::shop.Cart.count":                ex,
		"cpp/tests/cart_test.cc::TEST(CartTest, Adds) -calls-> cpp/include/shop/cart.hpp::shop.Cart.add": ex,
		// Through a member's stated type and a call's return type.
		"cpp/src/cart.cpp::shop.Cart.add -calls-> cpp/include/shop/cart.hpp::shop.Pricer.quote":  ex,
		"cpp/src/cart.cpp::shop.Cart.add -calls-> cpp/include/shop/cart.hpp::shop.defaultPricer": ex,
		// A TEST_F body is a method of its fixture.
		"cpp/tests/cart_test.cc::TEST_F(CartFixture, Totals) -calls-> cpp/include/shop/cart.hpp::shop.Cart.total": ex,
		// A nested struct defined out of line is the class's member.
		"cpp/include/shop/cart.hpp::shop.Cart -contains-> cpp/src/cart.cpp::shop.Cart.Line": ex,
	})
	g.NoEdges(t,
		// The class holds the declaration, not the out-of-line definition.
		"cpp/include/shop/cart.hpp::shop.Cart -method-> cpp/src/cart.cpp::shop.Cart.add",
		"cpp/src/main.cpp::main -calls-> cpp/src/cart.cpp::shop.Cart.add",
	)
}

func TestHeaderLanguage(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/net")
	lang := map[string]string{}
	for _, f := range g.Files {
		lang[f.Path] = f.Language
	}
	for p, want := range map[string]string{
		"include/net/conn.h": "c",   // included from C
		"cpp/src/internal.h": "cpp", // included only from C++
		"a/config.h":         "c",
	} {
		if got := lang[p]; got != want {
			t.Errorf("%s: language %q, want %q", p, got, want)
		}
	}
}

func TestMaskMacros(t *testing.T) {
	for in, want := range map[string]string{
		"LUA_API int (lua_gettop) (lua_State *L);":    "        int (lua_gettop) (lua_State *L);",
		"class LEVELDB_EXPORT DB {":                   "class                DB {",
		"FMT_BEGIN_NAMESPACE\nint x;":                 "                   \nint x;",
		"ABSL_DEPRECATED(\"x\") static inline int f(": "                     static inline int f(",
		// Left alone: all-caps types and plain code.
		"FILE *fopen(const char *p);": "FILE *fopen(const char *p);",
		"HANDLE h;":                   "HANDLE h;",
		"enum { A,\n  LAST\n};":       "enum { A,\n  LAST\n};",
	} {
		if got := string(maskMacros([]byte(in))); got != want {
			t.Errorf("maskMacros(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}
