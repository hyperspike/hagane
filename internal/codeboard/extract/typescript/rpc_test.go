package typescript

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
	"github.com/hyperspike/hagane/internal/codeboard/extract/web"
)

// TestRPC: protobuf-es and connect-es output links to the protobuf
// declarations it was generated from, and client calls to the rpcs.
func TestRPC(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/rpc", Extractor{}, protobuf.Extractor{}, web.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		pb      = "web/src/gen/shop/v1/cart_pb.ts::"
		connect = "web/src/gen/shop/v1/cart_connect.ts::"
		proto   = "proto/shop/v1/cart.proto::"
	)
	g.WantEdges(t, map[string]string{
		// Generated declarations.
		pb + "CartService -references-> " + proto + "CartService":        ex,
		pb + "AddRequest -references-> " + proto + "AddRequest":          ex,
		connect + "StockService -references-> " + proto + "StockService": ex,
		// Client calls: a module-level client, a class field client of a
		// namespace-imported connect-es v1 service, and a Vue component.
		"web/src/api/cart.ts::addOne -calls-> " + proto + "CartService.Add":             ex,
		"web/src/api/cart.ts::Stock.reserve -calls-> " + proto + "StockService.Reserve": ex,
		"web/src/components/Cart.vue::refresh -calls-> " + proto + "CartService.List":   ex,
		// A method descriptor.
		"web/src/api/cart.ts::listMethod -references-> " + proto + "CartService.List": ex,
	})
	// The schema constant has no @generated comment of its own.
	g.NoEdges(t, pb+"AddRequestSchema -references-> "+proto+"AddRequest")
}
