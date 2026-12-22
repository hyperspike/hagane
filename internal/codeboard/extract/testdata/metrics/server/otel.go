package server

import (
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
)

var meter = otel.Meter("shop")

// conns counts connections; the exporter adds _total.
var conns = must(meter.Int64Counter("shop_conns"))

// rpcDuration is a histogram in seconds.
var rpcDuration, _ = meter.Float64Histogram("shop.rpc.duration", metric.WithUnit("s"), metric.WithDescription("RPC time"))

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
