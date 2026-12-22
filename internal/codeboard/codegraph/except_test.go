package codegraph

import (
	"strings"
	"testing"
)

func TestForbidExcept(t *testing.T) {
	g := ModuleGraph{Edges: []ModuleEdge{
		{From: "internal/client", To: "internal/shim", File: "internal/client/d.go", Line: 1},
		{From: "internal/shim", To: "std:go:os/exec", File: "internal/shim/s.go", Line: 2},
		{From: "internal/mirror", To: "std:go:os/exec", File: "internal/mirror/m.go", Line: 3},
		{From: "internal/api", To: "internal/mirror", File: "internal/api/a.go", Line: 4},
		{From: "internal/report", To: "internal/shim", File: "internal/report/r.go", Line: 5},
	}}
	check := func(line string) RuleResult {
		t.Helper()
		r, _ := ParseRule(1, line)
		return CheckRules([]Rule{r}, g, nil, 0)[0]
	}
	res := check("forbid internal/** -> std:go:os/exec except internal/shim")
	var got []string
	for _, v := range res.Violations {
		got = append(got, v.From)
	}
	// Not the shim, nor client and report through it; mirror, and api
	// through mirror.
	if res.Status != RuleViolated || strings.Join(got, " ") != "internal/api internal/mirror" {
		t.Errorf("forbid except: %v %+v", got, res)
	}
	if res := check("forbid direct internal/** -> internal/shim except internal/client"); res.Total != 1 || res.Violations[0].From != "internal/report" {
		t.Errorf("forbid direct except: %+v", res)
	}
	// An excepted module that is a target is still reached.
	if res := check("forbid internal/client -> internal/shim except internal/shim"); res.Status != RuleViolated {
		t.Errorf("excepted target: %+v", res)
	}
	if res := check("forbid internal/** -> std:go:os/exec except internal/gone"); res.Status != RuleInvalid || !strings.Contains(res.Error, "internal/gone") {
		t.Errorf("an except pattern matching nothing: %+v", res)
	}
	for line, want := range map[string]string{
		"allow internal/shim <- internal/client except internal/x": "except applies to forbid only",
		"forbid a -> b except":                                     "except needs patterns",
		"forbid a -> b except c except d":                          "except needs patterns",
		"forbid a -> b except c/**x":                               "** must be a whole path segment",
	} {
		if r, _ := ParseRule(1, line); !strings.Contains(r.Error, want) {
			t.Errorf("%q: error %q, want %q", line, r.Error, want)
		}
	}
	a, _ := ParseRule(1, "forbid a -> b except c with tests")
	b, _ := ParseRule(1, "forbid a -> b with tests except c")
	if !a.WithTests || !b.WithTests || a.ID() != b.ID() || strings.Join(a.Except, " ") != "c" || a.ID() != "forbid a > b except c with tests" {
		t.Errorf("%+v / %+v", a, b)
	}
	// Adding except changes a rule's identity, so its violations are
	// checked afresh against a baseline.
	plain, _ := ParseRule(1, "forbid a -> b")
	if plain.ID() == a.ID() {
		t.Error("except is not in the ID")
	}
}
