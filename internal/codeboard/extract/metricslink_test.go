package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/jsondoc"
	"github.com/hyperspike/hagane/internal/codeboard/extract/python"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
)

func TestMetricLinks(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/metrics", golang.Extractor{}, python.Extractor{}, typescript.Extractor{},
		yaml.Extractor{}, jsondoc.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	ex := codegraph.ProvenanceExtracted
	g.WantNodes(t, map[string]string{
		"metric:shop_http_requests_total":                                   "metric",
		"metric:shop_request_seconds":                                       "metric",
		"metric:shop_queue_depth":                                           "metric",
		"metric:shop_jobs_processed":                                        "metric",
		"metric:shop_worker_inflight":                                       "metric",
		"metric:web_renders_total":                                          "metric",
		"metric:shop:requests:rate5m":                                       "metric",
		"deploy/rules.yaml::alert:HighErrorRate":                            "alert",
		"deploy/rules.yaml::record:shop:requests:rate5m":                    "recording_rule",
		"deploy/prometheusrule.yaml::PrometheusRule/worker/alert:JobsStuck": "alert",
		"deploy/dashboards/shop.json::panels.3":                             "panel",
	})
	if _, ok := g.Nodes["metric:up"]; ok {
		t.Error("up is not defined here")
	}
	g.WantEdges(t, map[string]string{
		// Definitions.
		"server::requests -defines-> metric:shop_http_requests_total":                           ex,
		"server::newLatency -defines-> metric:shop_request_seconds":                             ex,
		"server::queueDesc -defines-> metric:shop_queue_depth":                                  ex,
		"server::Metrics.orders -defines-> metric:shop_orders_total":                            ex,
		"server::Metrics.inflight -defines-> metric:shop_inflight_requests":                     ex,
		"server::Metrics.Order -references-> server::Metrics.orders":                            ex,
		"worker/jobs.py::JOBS -defines-> metric:shop_jobs_processed":                            ex,
		"worker/jobs.py::INFLIGHT -defines-> metric:shop_worker_inflight":                       ex,
		"deploy/rules.yaml::record:shop:requests:rate5m -defines-> metric:shop:requests:rate5m": ex,
		// Uses, derived series included.
		"deploy/rules.yaml::record:shop:requests:rate5m -references-> metric:shop_http_requests_total":                ex,
		"deploy/rules.yaml::alert:HighErrorRate -references-> metric:shop:requests:rate5m":                            ex,
		"deploy/rules.yaml::alert:SlowRequests -references-> metric:shop_request_seconds":                             ex,
		"deploy/prometheusrule.yaml::PrometheusRule/worker/alert:JobsStuck -references-> metric:shop_jobs_processed":  ex,
		"deploy/prometheusrule.yaml::PrometheusRule/worker/alert:JobsStuck -references-> metric:shop_worker_inflight": ex,
		"deploy/dashboards/shop.json::panels.1 -references-> metric:shop_http_requests_total":                         ex,
		"deploy/dashboards/shop.json::panels.3 -references-> metric:shop_queue_depth":                                 ex,
		"deploy/dashboards/shop.json::panels.4 -references-> metric:web_renders_total":                                ex,
		// OpenTelemetry instruments, under the Prometheus exporter's names.
		"server::conns -defines-> metric:shop_conns_total":                                   ex,
		"server::rpcDuration -defines-> metric:shop_rpc_duration_seconds":                    ex,
		"worker/otel_jobs.py::RETRIES -defines-> metric:shop_job_retries_total":              ex,
		"worker/otel_jobs.py::LAG -defines-> metric:shop_job_lag_milliseconds":               ex,
		"deploy/rules.yaml::alert:OTelSeries -references-> metric:shop_conns_total":          ex,
		"deploy/rules.yaml::alert:OTelSeries -references-> metric:shop_rpc_duration_seconds": ex,
		"deploy/rules.yaml::alert:OTelSeries -references-> metric:shop_job_retries_total":    ex,
		"deploy/rules.yaml::alert:OTelSeries -references-> metric:shop_job_lag_milliseconds": ex,
		"deploy/rules.yaml::alert:OTelSeries -references-> metric:web_clicks_total":          ex,
		// Tests naming a metric in a string, derived series included.
		"server::TestRequestsCounted -references-> metric:shop_http_requests_total":       ex,
		"server::TestRequestsCounted -references-> metric:shop_request_seconds":           ex,
		"worker/test_jobs.py::test_jobs_counted -references-> metric:shop_jobs_processed": ex,
	})
	g.NoEdges(t, "server::NewMetrics -defines-> metric:shop_orders_total", "server::NewMetrics -defines-> metric:shop_inflight_requests",
		"server::TestUnrelated -references-> metric:shop_http_requests_total", "server::TestUnrelated -references-> metric:shop_queue_depth")
	if _, ok := g.Nodes["metric:shop_not_otel"]; ok {
		t.Error("a same-named method outside OpenTelemetry defined a metric")
	}
	var tsDef bool
	for _, e := range g.Edges {
		if e.Dst == "metric:web_renders_total" && e.Kind == "defines" {
			tsDef = true
		}
	}
	if !tsDef {
		t.Error("prom-client definition not linked")
	}
}
