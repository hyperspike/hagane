package extract

import (
	"regexp"
	"strings"
)

// OpenTelemetry instruments reach Prometheus through an exporter (Go's
// go.opentelemetry.io/otel/exporters/prometheus, the collector's
// prometheus exporters), which renames them. OTelMetricName applies the
// default translation, so an instrument links to the dashboards and rules
// that query its series:
//
//   - characters outside [a-zA-Z0-9_:] become _, runs of _ collapse, and a
//     leading digit gets a _ in front: http.server.duration is
//     http_server_duration;
//   - the unit adds a suffix unless the name already ends with it: s is
//     _seconds, By _bytes, ms _milliseconds, 1 _ratio (not on counters),
//     By/s _bytes_per_second; annotations in braces ({request}) add nothing;
//   - counters (monotonic sums) end in _total;
//   - a namespace (the exporter's WithNamespace) is prepended with _.
//
// Histograms' _bucket, _sum and _count series resolve to the base name as
// for Prometheus clients.

// otelUnits maps UCUM units to the Prometheus unit words, and otelPer the
// units after a slash (By/s is bytes_per_second).
var otelUnits = map[string]string{
	"d": "days", "h": "hours", "min": "minutes", "s": "seconds", "ms": "milliseconds", "us": "microseconds",
	"ns": "nanoseconds", "By": "bytes", "KiBy": "kibibytes", "MiBy": "mebibytes", "GiBy": "gibibytes",
	"TiBy": "tibibytes", "KBy": "kilobytes", "MBy": "megabytes", "GBy": "gigabytes", "TBy": "terabytes",
	"m": "meters", "V": "volts", "A": "amperes", "J": "joules", "W": "watts", "g": "grams", "Cel": "celsius",
	"Hz": "hertz", "%": "percent",
}

var otelPer = map[string]string{"s": "second", "m": "minute", "h": "hour", "d": "day", "w": "week", "mo": "month", "y": "year"}

var (
	otelInvalid    = regexp.MustCompile(`[^a-zA-Z0-9_:]+`)
	otelUnderscore = regexp.MustCompile(`__+`)
	otelBraces     = regexp.MustCompile(`\{[^}]*\}`)
)

// OTelMetricName is the Prometheus name of an OpenTelemetry instrument, or
// "" when name cannot make one. counter is a monotonic sum.
func OTelMetricName(namespace, name, unit string, counter bool) string {
	clean := func(s string) string {
		s = otelUnderscore.ReplaceAllString(otelInvalid.ReplaceAllString(s, "_"), "_")
		return strings.Trim(s, "_")
	}
	n := clean(name)
	if n == "" {
		return ""
	}
	if suffix := otelUnitSuffix(unit, counter); suffix != "" && !strings.HasSuffix(n, "_"+suffix) {
		n += "_" + suffix
	}
	if counter && !strings.HasSuffix(n, "_total") {
		n += "_total"
	}
	if ns := clean(namespace); ns != "" {
		n = ns + "_" + n
	}
	if n[0] >= '0' && n[0] <= '9' {
		n = "_" + n
	}
	if !MetricName(n) {
		return ""
	}
	return n
}

func otelUnitSuffix(unit string, counter bool) string {
	u := strings.TrimSpace(otelBraces.ReplaceAllString(unit, ""))
	switch {
	case u == "":
		return ""
	case u == "1":
		if counter {
			return ""
		}
		return "ratio"
	}
	word := func(s string) string {
		if w, ok := otelUnits[s]; ok {
			return w
		}
		return otelUnderscore.ReplaceAllString(strings.Trim(otelInvalid.ReplaceAllString(s, "_"), "_"), "_")
	}
	if a, b, ok := strings.Cut(u, "/"); ok {
		if p, ok := otelPer[b]; ok {
			b = p
		}
		switch {
		case a == "" || a == "1":
			return "per_" + word(b)
		case b == "":
			return word(a)
		}
		return word(a) + "_per_" + word(b)
	}
	return word(u)
}
