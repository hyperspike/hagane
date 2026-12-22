package golang_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
)

// TestRPC: generated connect-go and grpc-go code links to the protobuf
// rpcs, and so do the corpus types that serve them.
func TestRPC(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/rpc", golang.Extractor{}, protobuf.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex   = codegraph.ProvenanceExtracted
		gen  = "gen/shop/v1/shopv1connect::"
		add  = "proto/shop/v1/cart.proto::CartService.Add"
		list = "proto/shop/v1/cart.proto::CartService.List"
		res  = "proto/shop/v1/cart.proto::StockService.Reserve"
	)
	g.WantEdges(t, map[string]string{
		gen + "CartServiceAddProcedure -references-> " + add:  ex,
		gen + "CartServiceHandler.Add -implements-> " + add:   ex,
		gen + "CartServiceHandler.List -implements-> " + list: ex,
		gen + "CartServiceClient.Add -references-> " + add:    ex,
		gen + "cartServiceClient.Add -references-> " + add:    ex,
		// The handler a server implements, found by method set.
		"server::cart.Add -implements-> " + add:   ex,
		"server::cart.List -implements-> " + list: ex,
		// grpc-go: the _FullMethodName constant and the Server interface.
		"gen/shop/v1::StockService_Reserve_FullMethodName -references-> " + res: ex,
		"gen/shop/v1::StockServiceServer.Reserve -implements-> " + res:          ex,
		"server::stock.Reserve -implements-> " + res:                            ex,
		// A caller reaches the rpc through the client interface.
		"client::Add -calls-> " + gen + "CartServiceClient.Add": ex,
	})
	g.NoEdges(t,
		// Only constants named like generated ones count.
		gen+"AddPath -references-> "+add,
		// The generated client calls the rpc; it does not serve it.
		gen+"cartServiceClient.Add -implements-> "+add,
	)
}
