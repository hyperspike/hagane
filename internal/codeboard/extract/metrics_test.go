package extract

import (
	"reflect"
	"testing"
)

func TestPromQLMetrics(t *testing.T) {
	for expr, want := range map[string][]string{
		`rate(http_requests_total{job="api"}[5m])`:                            {"http_requests_total"},
		`sum by (job, le) (rate(req_seconds_bucket[$__rate_interval])) > 0.5`: {"req_seconds_bucket"},
		`histogram_quantile(0.99, sum(rate(a_bucket[5m])) by (le))`:           {"a_bucket"},
		`up == 0 or absent(job:errors:rate5m)`:                                {"up", "job:errors:rate5m"},
		`{__name__="raw_metric", env="prod"}`:                                 {"raw_metric"},
		`a / on (instance) group_left (node) b unless c offset 1h`:            {"a", "b", "c"},
		`count_values("version", build_info) > bool 1`:                        {"build_info"},
		`increase(errors_total[1h] @ end())`:                                  {"errors_total"},
		`label_replace(x, "dst", "$1", "src", "(.*)")`:                        {"x"},
		`{{ $labels.instance }}`:                                              nil,
	} {
		if got := PromQLMetrics(expr); !reflect.DeepEqual(got, want) {
			t.Errorf("PromQLMetrics(%q) = %v, want %v", expr, got, want)
		}
	}
}
