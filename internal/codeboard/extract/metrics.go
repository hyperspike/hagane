package extract

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Metrics are shared nodes, like environment variables: code that
// defines a metric (a Prometheus client's counter, gauge, histogram or
// summary) `defines` it, and the alerting and recording rules and
// dashboards whose PromQL selects it `reference` it. Every metric some
// definition names gets a node in one synthetic file, MetricPath; uses of
// metrics nothing in the corpus defines (an exporter's) are no edge. See
// docs/decisions/extraction-coverage.md.
const (
	MetricPath   = ".codeboard/metrics"
	MetricKind   = "metric"
	metricPrefix = "metric:"
	maxMetricLen = 255
)

var metricName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)

// MetricKey is the node key of a metric.
func MetricKey(name string) string { return metricPrefix + name }

// MetricName reports whether s is a valid Prometheus metric name.
func MetricName(s string) bool { return len(s) <= maxMetricLen && metricName.MatchString(s) }

// MetricFQName joins a namespace, subsystem and name as the Prometheus
// clients do: the non-empty parts, with underscores.
func MetricFQName(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "_")
}

// metricSuffixes are the series names a client derives from one metric.
var metricSuffixes = []string{"_bucket", "_sum", "_count", "_total", "_created", "_info"}

// metricLinks resolves metric refs: definitions first, making the nodes,
// then uses, to a defined metric or, through a derived series' suffix,
// its base.
func (l *linker) metricLinks(refs []Ref) {
	defined := map[string]bool{}
	for _, r := range refs {
		if r.Metric != "" && r.Kind == "defines" && MetricName(r.Metric) {
			defined[r.Metric] = true
		}
	}
	if len(defined) == 0 {
		return
	}
	names := make([]string, 0, len(defined))
	for n := range defined {
		names = append(names, n)
	}
	slices.Sort(names)
	mf := codegraph.File{Path: MetricPath}
	for _, n := range names {
		mf.Nodes = append(mf.Nodes, codegraph.Node{Key: MetricKey(n), Kind: MetricKind, Name: n, QualifiedName: n})
	}
	l.files = append(l.files, mf)
	for _, n := range mf.Nodes {
		l.keyFile[n.Key] = len(l.files) - 1
	}
	for _, r := range refs {
		if _, ok := l.keyFile[r.Src]; r.Metric == "" || !ok || r.Kind == "" {
			continue
		}
		name := r.Metric
		if !defined[name] && r.Kind != "defines" {
			for _, sfx := range metricSuffixes {
				if base, ok := strings.CutSuffix(name, sfx); ok && defined[base] {
					name = base
					break
				}
			}
		}
		if defined[name] {
			l.edge(r, MetricKey(name), codegraph.ProvenanceExtracted, linkCertain)
		}
	}
	l.testMetricLinks(defined)
}

// PromQLMetrics are the metric names a PromQL expression selects: bare
// selectors and {__name__="..."}, not functions, aggregations, keywords,
// label names, strings, durations or template variables.
func PromQLMetrics(expr string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(n string) {
		if MetricName(n) && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	isIdent := func(c byte, first bool) bool {
		return c == '_' || c == ':' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || !first && c >= '0' && c <= '9'
	}
	skipSpace := func(i int) int {
		for i < len(expr) && (expr[i] == ' ' || expr[i] == '\t' || expr[i] == '\n' || expr[i] == '\r') {
			i++
		}
		return i
	}
	// closeOf is the index after the bracket group opening at i.
	closeOf := func(i int, open, close byte) int {
		depth := 0
		for j := i; j < len(expr); j++ {
			switch expr[j] {
			case '"', '\'', '`':
				q := expr[j]
				for j++; j < len(expr) && expr[j] != q; j++ {
					if expr[j] == '\\' {
						j++
					}
				}
			case open:
				depth++
			case close:
				depth--
				if depth == 0 {
					return j + 1
				}
			}
		}
		return len(expr)
	}
	for i := 0; i < len(expr); {
		c := expr[i]
		switch {
		case c == '"' || c == '\'' || c == '`':
			j := i + 1
			for j < len(expr) && expr[j] != c {
				if expr[j] == '\\' {
					j++
				}
				j++
			}
			i = j + 1
		case c == '{':
			end := closeOf(i, '{', '}')
			if m := nameMatcher.FindStringSubmatch(expr[i:end]); m != nil {
				add(m[1])
			}
			i = end
		case c == '[':
			i = closeOf(i, '[', ']')
		case c == '$':
			i++
			for i < len(expr) && (isIdent(expr[i], false) || expr[i] == '{') {
				i++
			}
		case c >= '0' && c <= '9' || c == '.':
			for i < len(expr) && (isIdent(expr[i], false) || expr[i] == '.') {
				i++
			}
		case isIdent(c, true):
			j := i
			for j < len(expr) && isIdent(expr[j], false) {
				j++
			}
			word := expr[i:j]
			k := skipSpace(j)
			switch {
			case promLabelLists[strings.ToLower(word)]:
				// by (job), on (instance): label names, not metrics.
				if k < len(expr) && expr[k] == '(' {
					j = closeOf(k, '(', ')')
				}
			case k < len(expr) && expr[k] == '(':
				// a function or aggregation
			case promAggregation.MatchString(expr[k:]):
				// sum by (job) (...): an aggregation with its clause first
			case promKeywords[strings.ToLower(word)]:
			case i > 0 && (expr[i-1] == '.' || expr[i-1] == '$'):
			default:
				add(word)
			}
			i = j
		default:
			i++
		}
	}
	return out
}

var (
	promAggregation = regexp.MustCompile(`^(?i)(?:by|without)\s*\(`)
	nameMatcher     = regexp.MustCompile(`__name__\s*=\s*"([a-zA-Z_:][a-zA-Z0-9_:]*)"`)
	promLabelLists  = map[string]bool{"by": true, "without": true, "on": true, "ignoring": true, "group_left": true, "group_right": true}
	promKeywords    = map[string]bool{"and": true, "or": true, "unless": true, "bool": true, "offset": true, "inf": true, "nan": true, "atan2": true}
	pyMetricRe      = regexp.MustCompile(`\b(Counter|Gauge|Histogram|Summary|Info|Enum)\(\s*(?:name\s*=\s*)?["']([a-zA-Z_:][a-zA-Z0-9_:]*)["']`)
	pyNamespaceRe   = regexp.MustCompile(`\bnamespace\s*=\s*["']([a-zA-Z_:][a-zA-Z0-9_:]*)["']`)
	pySubsystemRe   = regexp.MustCompile(`\bsubsystem\s*=\s*["']([a-zA-Z_:][a-zA-Z0-9_:]*)["']`)
	jsMetricRe      = regexp.MustCompile("new\\s+(?:[A-Za-z_$][\\w$]*\\.)?(?:Counter|Gauge|Histogram|Summary)\\s*(?:<[^>()]*>)?\\(\\s*\\{[^}]*?\\bname\\s*:\\s*[\"'`]([a-zA-Z_:][a-zA-Z0-9_:]*)[\"'`]")
	pyClientImport  = regexp.MustCompile(`(?m)^\s*(?:from|import)\s+prometheus_client\b`)
	jsClientImport  = regexp.MustCompile(`["']prom-client["']`)
	// OpenTelemetry meters (OTelMetricName): meter.create_counter("a.b",
	// unit="s") in Python, meter.createCounter('a.b', { unit: 's' }) in
	// JavaScript, in files importing the API.
	pyOTelImport    = regexp.MustCompile(`(?m)^\s*(?:from|import)\s+opentelemetry\b`)
	jsOTelImport    = regexp.MustCompile(`["']@opentelemetry/api["']`)
	pyOTelRe        = regexp.MustCompile(`\.create_(counter|up_down_counter|histogram|gauge|observable_counter|observable_up_down_counter|observable_gauge)\(\s*(?:name\s*=\s*)?["']([^"'\s]+)["']`)
	jsOTelRe        = regexp.MustCompile("\\.create(Counter|UpDownCounter|Histogram|Gauge|ObservableCounter|ObservableUpDownCounter|ObservableGauge)\\(\\s*[\"'`]([^\"'`\\s]+)[\"'`]")
	pyUnitRe        = regexp.MustCompile(`\bunit\s*=\s*["']([^"']*)["']`)
	jsUnitRe        = regexp.MustCompile("\\bunit\\s*:\\s*[\"'`]([^\"'`]*)[\"'`]")
	maxMetricSource = 2 << 20
)

// metricPass finds the metrics Python (prometheus_client, OpenTelemetry)
// and JavaScript or TypeScript (prom-client, OpenTelemetry) code defines. Go's are found by the Go
// extractor, which sees import paths.
func metricPass(opts Options, files []codegraph.File) []Ref {
	fsys := FSOf(opts)
	var refs []Ref
	for i := range files {
		f := &files[i]
		py := strings.HasSuffix(f.Path, ".py")
		js := false
		switch {
		case py:
		case strings.HasSuffix(f.Path, ".ts"), strings.HasSuffix(f.Path, ".js"), strings.HasSuffix(f.Path, ".mjs"),
			strings.HasSuffix(f.Path, ".cjs"), strings.HasSuffix(f.Path, ".mts"), strings.HasSuffix(f.Path, ".cts"):
			js = true
		default:
			continue
		}
		b, err := fs.ReadFile(fsys, f.Path)
		if err != nil || len(b) > maxMetricSource {
			continue
		}
		src := string(b)
		lineAt := func(off int) int { return strings.Count(src[:off], "\n") + 1 }
		switch {
		case py && pyClientImport.MatchString(src):
			for _, m := range pyMetricRe.FindAllStringSubmatchIndex(src, -1) {
				call := src[m[0]:min(len(src), m[1]+600)]
				if end := strings.Index(call, ")\n"); end > 0 {
					call = call[:end]
				}
				ns, sub := "", ""
				if x := pyNamespaceRe.FindStringSubmatch(call); x != nil {
					ns = x[1]
				}
				if x := pySubsystemRe.FindStringSubmatch(call); x != nil {
					sub = x[1]
				}
				name := MetricFQName(ns, sub, src[m[4]:m[5]])
				line := lineAt(m[0])
				refs = append(refs, Ref{Src: innermostAt(f, line), Kind: "defines", Line: line, Metric: name})
			}
		case js && jsClientImport.MatchString(src):
			for _, m := range jsMetricRe.FindAllStringSubmatchIndex(src, -1) {
				line := lineAt(m[0])
				refs = append(refs, Ref{Src: innermostAt(f, line), Kind: "defines", Line: line, Metric: src[m[2]:m[3]]})
			}
		}
		otel, unit := pyOTelRe, pyUnitRe
		if js {
			otel, unit = jsOTelRe, jsUnitRe
		}
		if (py && pyOTelImport.MatchString(src)) || (js && jsOTelImport.MatchString(src)) {
			for _, m := range otel.FindAllStringSubmatchIndex(src, -1) {
				kind := strings.ToLower(src[m[2]:m[3]])
				counter := strings.HasSuffix(kind, "counter") && !strings.Contains(kind, "down")
				u := ""
				if x := unit.FindStringSubmatch(callArgs(src, m[1])); x != nil {
					u = x[1]
				}
				if name := OTelMetricName("", src[m[4]:m[5]], u, counter); name != "" {
					line := lineAt(m[0])
					refs = append(refs, Ref{Src: innermostAt(f, line), Kind: "defines", Line: line, Metric: name})
				}
			}
		}
	}
	return refs
}

// callArgs is the rest of the call whose arguments start before off: up to
// its closing parenthesis, at most 600 bytes.
func callArgs(src string, off int) string {
	depth := 1
	end := min(len(src), off+600)
	for i := off; i < end; i++ {
		switch src[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return src[off:i]
			}
		}
	}
	return src[off:end]
}
