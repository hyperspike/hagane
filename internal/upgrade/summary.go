package upgrade

import (
	"encoding/json"
	"unicode/utf8"
)

// SummaryMax is what Kubernetes keeps of a container's termination
// message: forge-operator reads the check's summary from there, so it
// needs no access to pod logs.
const SummaryMax = 4096

// Summary is the report cut down to fit max bytes of JSON: the release and
// the plan, and the results that didn't pass, blocks first, without their
// items, each detail at most 300 bytes. Results that don't fit are counted
// in omitted; the plan is always there.
type Summary struct {
	Release string   `json:"release"`
	Plan    Plan     `json:"plan"`
	Results []Result `json:"results"`
	Omitted int      `json:"omitted,omitempty"`
}

// Summarize is r's Summary, as JSON of at most max bytes.
func (r Report) Summarize(max int) []byte {
	var blocks, warns []Result
	for _, x := range r.Results {
		x.Items, x.Detail = nil, truncate(x.Detail, 300)
		switch x.Status {
		case Block:
			blocks = append(blocks, x)
		case Warn:
			warns = append(warns, x)
		}
	}
	s := Summary{Release: r.Release, Plan: r.Plan, Results: append(blocks, warns...)}
	if s.Results == nil {
		s.Results = []Result{}
	}
	for {
		b, err := json.Marshal(s)
		if err != nil {
			panic(err) // plain strings and slices
		}
		if len(b) <= max || len(s.Results) == 0 {
			return b
		}
		s.Results = s.Results[:len(s.Results)-1]
		s.Omitted++
	}
}

// truncate cuts s to at most n bytes, on a rune boundary, marking the cut.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
