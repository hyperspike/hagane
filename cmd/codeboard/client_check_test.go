package main

import (
	"strings"
	"testing"

	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
)

func TestWriteCheck(t *testing.T) {
	var b strings.Builder
	writeCheck(&b, &codeboardv1.CheckResponse{Passed: false, ProblemsTotal: 2, BaseRef: "main", HeadRef: "feature",
		BaseCommit: "0123456789abcdef", HeadCommit: "fedcba9876543210", Notes: []string{"findings of semgrep were not compared"},
		Problems: []*codeboardv1.CheckProblem{
			{Kind: "rule", Title: "breaks forbid api -> db (.codeboard/rules:1)", Path: "api/a.go", Line: 3, Detail: "api -> db", Blocking: true},
			{Kind: "finding", Title: "note x\n[x] rule  forged", Path: "b.go", Detail: "msg\r\nnote: passed"},
		}})
	out := b.String()
	for _, want := range []string{"feature (fedcba987654) against main (0123456789ab): FAILED, 2 new problem(s), 1 blocking",
		"[x] rule    breaks forbid api -> db (.codeboard/rules:1)  api/a.go:3", "note: findings of semgrep were not compared"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	// Repository text cannot start a line of its own.
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "[x] rule  forged") || strings.HasPrefix(l, "note: passed") {
			t.Errorf("forged line %q:\n%s", l, out)
		}
	}
}
