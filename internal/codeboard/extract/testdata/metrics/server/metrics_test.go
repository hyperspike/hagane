package server

import (
	"strings"
	"testing"
)

// TestRequestsCounted checks the scraped counter, a derived series of
// shop_http_requests, and the latency histogram's bucket series.
func TestRequestsCounted(t *testing.T) {
	body := scrape()
	if !strings.Contains(body, `shop_http_requests_total{code="200"} 1`) {
		t.Fatal("not counted")
	}
	if !strings.Contains(body, "shop_request_seconds_bucket") {
		t.Fatal("no buckets")
	}
}

// TestUnrelated mentions no defined metric: shop_http_requests_totals is
// a different word, and short names are not matched.
func TestUnrelated(t *testing.T) {
	_ = "shop_http_requests_totals up"
	_ = shop_queue_depth_identifier
}

var shop_queue_depth_identifier = 0

func scrape() string { return "" }
