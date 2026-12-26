package server

import "testing"

func TestParseSuggestion(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]*string{
		"Try:\n```suggestion\nfoo()\nbar()\n```\nThanks.": ptrTo("foo()\nbar()\n"),
		"```suggestion\n```":                              ptrTo(""),
		"````suggestion\n```\nx\n````":                    ptrTo("```\nx\n"),
		"```go\nfoo()\n```":                               nil,
		"```suggestion\nunclosed":                         nil,
		"no fence":                                        nil,
	} {
		got, ok := parseSuggestion(body)
		if (want == nil) == ok || (ok && got != *want) {
			t.Errorf("%q: %q %v", body, got, ok)
		}
	}
}

func TestApplyPatches(t *testing.T) {
	t.Parallel()
	src := "a\nb\nc\nd\n"
	got, err := applyPatches(src, []patch{{start: 2, end: 3, with: "B\nC\nC2\n"}, {start: 4, end: 4, with: ""}})
	if err != nil || got != "a\nB\nC\nC2\n" {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := applyPatches("x\ny", []patch{{start: 2, end: 2, with: "Y\n"}}); err != nil || got != "x\nY" {
		t.Errorf("no final newline: %q, %v", got, err)
	}
	if _, err := applyPatches(src, []patch{{start: 1, end: 2, with: "z\n"}, {start: 2, end: 2, with: "q\n"}}); err == nil {
		t.Error("overlap allowed")
	}
	if _, err := applyPatches(src, []patch{{start: 9, end: 9, with: "z\n"}}); err == nil {
		t.Error("outside the file allowed")
	}
}

func ptrTo[T any](v T) *T { return &v }
