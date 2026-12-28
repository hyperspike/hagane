package upgrade

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestSummarize: blocks come before warnings, passes and items are left
// out, and a long report is cut to fit, counting what was dropped.
func TestSummarize(t *testing.T) {
	t.Parallel()
	r := Report{Release: "0.42.0", Plan: Blocked, Results: []Result{
		{Check: "config", Status: Pass, Detail: "ok"},
		{Check: "postgres: hagane", Status: Warn, Detail: "a long transaction", Items: []string{"pid 7"}},
		{Check: "backups", Status: Block, Detail: strings.Repeat("é", 400)},
	}}
	var s Summary
	if err := json.Unmarshal(r.Summarize(SummaryMax), &s); err != nil {
		t.Fatal(err)
	}
	if s.Plan != Blocked || len(s.Results) != 2 || s.Results[0].Check != "backups" || s.Results[1].Items != nil || s.Omitted != 0 {
		t.Fatalf("%+v", s)
	}
	if d := s.Results[0].Detail; len(d) > 300 || !strings.HasSuffix(d, "…") || !strings.HasPrefix(d, "é") {
		t.Errorf("detail not cut on a rune: %d bytes", len(d))
	}

	for i := 0; i < 100; i++ {
		r.Results = append(r.Results, Result{Check: "schema: x", Status: Warn, Detail: strings.Repeat("x", 200)})
	}
	b := r.Summarize(SummaryMax)
	if len(b) > SummaryMax {
		t.Fatalf("%d bytes", len(b))
	}
	if err := json.Unmarshal(b, &s); err != nil || s.Omitted == 0 || s.Results[0].Check != "backups" {
		t.Fatalf("%v %+v", err, s.Omitted)
	}
	if b := (Report{Release: "x", Plan: Online}).Summarize(SummaryMax); !strings.Contains(string(b), `"results":[]`) {
		t.Errorf("empty: %s", b)
	}
}
