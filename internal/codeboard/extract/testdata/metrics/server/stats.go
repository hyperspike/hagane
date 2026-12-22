package server

type stats struct{}

func (stats) Int64Counter(name string) int { return len(name) }

// notOTel calls a same-named method in a file without OpenTelemetry.
func notOTel() int { return stats{}.Int64Counter("shop_not_otel") }
