package protobuf_test

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
)

const (
	ex  = codegraph.ProvenanceExtracted
	inf = codegraph.ProvenanceInferred
	amb = codegraph.ProvenanceAmbiguous
	v1  = "proto/acme/v1/"
)

func TestSchemas(t *testing.T) {
	g := extracttest.Run(t, protobuf.Extractor{}, "testdata/repo")
	if len(g.Warnings) != 1 || !strings.HasPrefix(g.Warnings[0], "other/broken.proto: parse error") {
		t.Fatalf("want one warning, for broken.proto: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		v1 + "orders.proto":                             "file",
		"proto/acme/v1::acme.v1":                        "package",
		v1 + "orders.proto::OrderService":               "service",
		v1 + "orders.proto::OrderService.Watch":         "rpc",
		v1 + "orders.proto::Order":                      "message",
		v1 + "orders.proto::Order.Item":                 "message",
		v1 + "orders.proto::Order.Item.Kind":            "enum",
		v1 + "orders.proto::Order.Item.Kind.KIND_GOODS": "enum_member",
		v1 + "orders.proto::Order.totals":               "field",
		v1 + "orders.proto::Order.cash":                 "field", // in a oneof
		v1 + "common.proto::Status.STATUS_REFUNDED":     "enum_member",
		v1 + "edition.proto::Edition.cost":              "field",
		"proto/acme/ext/opts.proto::Legacy.Result":      "message", // a group's type
		"proto/acme/ext/opts.proto::Legacy.result":      "field",   // and its field
		"proto/acme/ext/opts.proto::order":              "field",   // extension
		"proto/acme/ext/opts.proto::Holder.rank":        "field",   // nested extension
		"other/broken.proto::Bad.ok":                    "field",   // after a syntax error
		"other/broken.proto::AlsoFine.fine":             "field",
	})
	g.WantEdges(t, map[string]string{
		// Imports: buf root, public re-export, then path suffix.
		v1 + "orders.proto -imports-> " + v1 + "reexport.proto":                                             ex,
		v1 + "reexport.proto -imports-> " + v1 + "common.proto":                                             ex,
		"proto/acme/ext/opts.proto -imports-> " + v1 + "orders.proto":                                       ex,
		"other/x/legacy.proto -imports-> other/x/util.proto":                                                inf,
		"proto/acme/v1::acme.v1 -contains-> " + v1 + "edition.proto":                                        ex,
		v1 + "orders.proto::OrderService -method-> " + v1 + "orders.proto::OrderService.Get":                ex,
		v1 + "orders.proto::Order -contains-> " + v1 + "orders.proto::Order.items":                          ex,
		v1 + "orders.proto -contains-> " + v1 + "orders.proto::Order.items":                                 ex,
		v1 + "orders.proto::Order.Item.Kind -contains-> " + v1 + "orders.proto::Order.Item.Kind.KIND_GOODS": ex,
		// rpc types, streaming and fully qualified.
		v1 + "orders.proto::OrderService.Get -references-> " + v1 + "orders.proto::GetRequest":   ex,
		v1 + "orders.proto::OrderService.Watch -references-> " + v1 + "orders.proto::Order":      ex,
		v1 + "orders.proto::OrderService.Watch -references-> " + v1 + "orders.proto::GetRequest": ex,
		// Scoping: nested, outer, through a public import, maps.
		v1 + "orders.proto::Order.items -references-> " + v1 + "orders.proto::Order.Item":                 ex,
		v1 + "orders.proto::Order.Item.kind -references-> " + v1 + "orders.proto::Order.Item.Kind":        ex,
		v1 + "orders.proto::Order.main_kind -references-> " + v1 + "orders.proto::Order.Item.Kind":        ex,
		v1 + "orders.proto::Order.Item.price -references-> " + v1 + "common.proto::Money":                 ex,
		v1 + "orders.proto::Order.status -references-> " + v1 + "common.proto::Status":                    ex,
		v1 + "orders.proto::Order.totals -references-> " + v1 + "common.proto::Money":                     ex,
		v1 + "orders.proto::Order.cash -references-> " + v1 + "common.proto::Money":                       ex,
		"proto/acme/ext/opts.proto::order -references-> " + v1 + "orders.proto::Order":                    ex,
		"proto/acme/ext/opts.proto::order -references-> proto/acme/ext/opts.proto::Legacy":                ex,
		"proto/acme/ext/opts.proto::Holder.rank -references-> proto/acme/ext/opts.proto::Legacy":          ex,
		"proto/acme/ext/opts.proto::Legacy.result -references-> proto/acme/ext/opts.proto::Legacy.Result": ex,
		"other/broken.proto::AlsoFine.fine -references-> other/broken.proto::Fine":                        ex,
		// Through an inferred import, or not imported at all.
		"other/x/legacy.proto::UsesUtil.util -references-> other/x/util.proto::Util":       inf,
		"other/x/legacy.proto::UsesUtil.money -references-> " + v1 + "common.proto::Money": inf,
		v1 + "edition.proto::Edition.cost -references-> " + v1 + "common.proto::Money":     inf,
		"other/x/legacy.proto::UsesUtil.thing -references-> dup/a/thing.proto::Thing":      amb,
		"other/x/legacy.proto::UsesUtil.thing -references-> dup/b/thing.proto::Thing":      amb,
	})
	for k, e := range g.Edges {
		// Well-known types, missing imports and unknown names give nothing.
		if e.Src == v1+"orders.proto::Order.created" || e.Src == v1+"orders.proto::Order.unknown" ||
			e.Kind == "imports" && !strings.HasSuffix(e.Dst, ".proto") {
			t.Errorf("unexpected edge %s", k)
		}
	}
	for key, want := range map[string][2]string{
		v1 + "orders.proto::OrderService.Watch": {"rpc Watch(stream GetRequest) returns (stream .acme.v1.Order)", ""},
		v1 + "orders.proto::OrderService.Get":   {"rpc Get(GetRequest) returns (Order)", "Get returns one order."},
		v1 + "orders.proto::Order.items":        {"repeated Item items = 2", ""},
		v1 + "orders.proto::Order.totals":       {"map<string, Money> totals = 4", ""},
		v1 + "common.proto::Money.units":        {"int64 units = 2", "Whole units."},
		v1 + "common.proto::Status.STATUS_PAID": {"STATUS_PAID = 1", "Paid in full."},
		"proto/acme/v1::acme.v1":                {"package acme.v1", "Package acme.v1 is the Acme API."},
		"proto/acme/ext/opts.proto::order":      {"extend Legacy: optional acme.v1.Order order = 100", ""},
	} {
		n := g.Nodes[key]
		if n.Signature != want[0] || n.Summary != want[1] {
			t.Errorf("%s: signature %q summary %q, want %q %q", key, n.Signature, n.Summary, want[0], want[1])
		}
	}
	if n := g.Nodes[v1+"orders.proto::Order.Item"]; n.QualifiedName != "acme.v1.Order.Item" || n.StartLine != 29 || n.EndLine != 37 {
		t.Errorf("Order.Item: %+v", n)
	}
	if n := g.Nodes[v1+"orders.proto::Order.cash"]; n.Attrs["oneof"] != "payment" {
		t.Errorf("Order.cash attrs %v", n.Attrs)
	}
}
