package extract

import (
	"io/fs"
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// Tests that assert on a metric name their metric in a string: Go's
// testutil.CollectAndCompare text, a scraped "/metrics" body checked for
// `codeboard_http_requests_total{code="2xx"}`, Python's
// REGISTRY.get_sample_value("x_total"). Such a test `references` the
// metric, so graph_affected on a metric or an alert on it lists the tests
// that check it first, ahead of tests that only run the code that records
// it. Only names some definition in the corpus gives, inside a string
// literal of a test case, count. Short or underscore-free names ("up",
// "requests") are too common in strings to tell. See
// docs/decisions/extraction-coverage.md.

// minTestMetricLen is the shortest metric name matched in test strings.
const minTestMetricLen = 8

var (
	// stringLit matches double-quoted, single-quoted and backquoted
	// literals; the first two stay on one line.
	stringLit  = regexp.MustCompile("\"(?:[^\"\\\\\\n]|\\\\.)*\"|'(?:[^'\\\\\\n]|\\\\.)*'|`[^`]*`")
	metricWord = regexp.MustCompile(`[a-zA-Z_:][a-zA-Z0-9_:]*`)
)

// testMetricLinks adds `references` edges from test cases to the defined
// metrics their string literals name, directly or as a derived series
// (`_total`, `_bucket` and the rest).
func (l *linker) testMetricLinks(defined map[string]bool) {
	if l.fsys == nil {
		return
	}
	for fi := range l.files {
		f := &l.files[fi]
		if f.Path == MetricPath || !hasTestNode(f) {
			continue
		}
		b, err := fs.ReadFile(l.fsys, f.Path)
		if err != nil || len(b) > maxMetricSource {
			continue
		}
		src := string(b)
		for _, lit := range stringLit.FindAllStringIndex(src, -1) {
			body := src[lit[0]+1 : lit[1]-1]
			for _, w := range metricWord.FindAllStringIndex(body, -1) {
				name := testMetricName(body[w[0]:w[1]], defined)
				if name == "" {
					continue
				}
				line := strings.Count(src[:lit[0]+1+w[0]], "\n") + 1
				if test := testAt(f, line); test != "" {
					l.edge(Ref{Src: test, Kind: "references", Line: line}, MetricKey(name), codegraph.ProvenanceExtracted, linkCertain)
				}
			}
		}
	}
}

// testMetricName is the defined metric w names, itself or through a
// derived series' suffix, else "".
func testMetricName(w string, defined map[string]bool) string {
	if len(w) < minTestMetricLen || !strings.ContainsAny(w, "_:") {
		return ""
	}
	if defined[w] {
		return w
	}
	for _, sfx := range metricSuffixes {
		if base, ok := strings.CutSuffix(w, sfx); ok && defined[base] && len(base) >= minTestMetricLen {
			return base
		}
	}
	return ""
}

func hasTestNode(f *codegraph.File) bool {
	for _, n := range f.Nodes {
		if isTestNode(n) {
			return true
		}
	}
	return false
}

// testAt is the narrowest test node of f spanning line, else "".
func testAt(f *codegraph.File, line int) string {
	best, span := "", -1
	for _, n := range f.Nodes {
		if !isTestNode(n) || n.StartLine > line || max(n.EndLine, n.StartLine) < line {
			continue
		}
		if s := max(n.EndLine, n.StartLine) - n.StartLine; span < 0 || s < span {
			best, span = n.Key, s
		}
	}
	return best
}
