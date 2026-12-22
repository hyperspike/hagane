package extract

import "testing"

func TestOTelMetricName(t *testing.T) {
	for _, c := range []struct {
		ns, name, unit string
		counter        bool
		want           string
	}{
		{"", "voucher_conns", "", true, "voucher_conns_total"},
		{"", "voucher_conns_total", "", true, "voucher_conns_total"},
		{"", "http.server.duration", "s", false, "http_server_duration_seconds"},
		{"", "rpc.latency_seconds", "s", false, "rpc_latency_seconds"},
		{"", "voucher.bytes.sent", "By", true, "voucher_bytes_sent_bytes_total"},
		{"", "requests", "{request}", true, "requests_total"},
		{"", "cpu.utilization", "1", false, "cpu_utilization_ratio"},
		{"", "events", "1", true, "events_total"},
		{"", "throughput", "By/s", false, "throughput_bytes_per_second"},
		{"", "rate", "1/s", false, "rate_per_second"},
		{"shop", "orders", "", true, "shop_orders_total"},
		{"", "2xx.count", "", false, "_2xx_count"},
		{"", "...", "", false, ""},
	} {
		if got := OTelMetricName(c.ns, c.name, c.unit, c.counter); got != c.want {
			t.Errorf("OTelMetricName(%q, %q, %q, %v) = %q, want %q", c.ns, c.name, c.unit, c.counter, got, c.want)
		}
	}
}
