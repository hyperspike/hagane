package graphql

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
)

const ex = codegraph.ProvenanceExtracted

func TestGraphQL(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", golang.Extractor{}, typescript.Extractor{}, Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const sc = "graph/schema.graphqls::"
	const mu = "graph/mutation.graphqls::"
	const ts = "web/cart.ts::"
	g.WantNodes(t, map[string]string{
		sc + "Cart":            "type",
		sc + "Cart.items":      "field",
		sc + "Node":            "interface",
		sc + "Money":           "scalar",
		sc + "Role":            "enum",
		sc + "Role.ADMIN":      "enum_member",
		sc + "@auth":           "directive",
		sc + "SearchResult":    "union",
		mu + "Cart":            "type", // the extension
		mu + "Cart.couponCode": "field",
		"ops/fragments.graphql::fragment ItemFields": "fragment",
		ts + "query GetCart":                         "operation",
		ts + "mutation AddItem":                      "operation",
	})
	for k, want := range map[string]string{
		sc + "Cart":          "type Cart implements Node",
		sc + "Cart.items":    "items(first: Int): [Item!]!",
		mu + "Cart":          "extend type Cart",
		ts + "query GetCart": "query GetCart($id: ID!)",
		sc + "SearchResult":  "union SearchResult = Cart | Item",
	} {
		if got := g.Nodes[k].Signature; got != want {
			t.Errorf("%s signature %q, want %q", k, got, want)
		}
	}
	if n := g.Nodes[sc+"Cart.items"]; n.Summary != "The items, newest first." {
		t.Errorf("field summary %q", n.Summary)
	}
	if n := g.Nodes[ts+"query GetCart"]; n.StartLine != 5 || n.EndLine != 13 {
		t.Errorf("embedded operation lines %d-%d, want 5-13", n.StartLine, n.EndLine)
	}
	g.WantEdges(t, map[string]string{
		// The schema.
		sc + "Cart -inherits-> " + sc + "Node":           ex,
		sc + "Cart.items -references-> " + sc + "Item":   ex,
		sc + "Cart.items -references-> " + sc + "@auth":  ex,
		sc + "SearchResult -references-> " + sc + "Item": ex,
		sc + "@auth -references-> " + sc + "Role":        ex,
		mu + "Cart -inherits-> " + sc + "Cart":           ex,
		// Operations walk the schema; extensions add fields.
		ts + "query GetCart -references-> " + sc + "Query.cart":                         ex,
		ts + "query GetCart -references-> " + sc + "Cart.items":                         ex,
		ts + "query GetCart -references-> " + mu + "Cart.couponCode":                    ex,
		ts + "query GetCart -references-> ops/fragments.graphql::fragment ItemFields":   ex,
		ts + "query GetCart -references-> " + sc + "Item.sku":                           ex,
		ts + "mutation AddItem -references-> " + mu + "Mutation.addItem":                ex,
		ts + "mutation AddItem -references-> " + sc + "Cart.total":                      ex,
		"ops/fragments.graphql::fragment ItemFields -references-> " + sc + "Item.price": ex,
		// gqlgen: resolvers and models.
		sc + "Query.cart -references-> graph::queryResolver.Cart":             ex,
		mu + "Mutation.addItem -references-> graph::mutationResolver.AddItem": ex,
		sc + "Cart.items -references-> graph::cartResolver.Items":             ex,
		sc + "Item -references-> graph/model::Item":                           ex,
		sc + "Money -references-> graph/model::Amount":                        ex,
	})
	// Fields without a resolver, and the root types, have no Go links.
	for k, e := range g.Edges {
		if e.Src == sc+"Item.sku" && e.Kind == "references" || e.Src == sc+"Query" && e.Dst == "graph/model::Query" {
			t.Errorf("unexpected edge %s", k)
		}
	}
}
