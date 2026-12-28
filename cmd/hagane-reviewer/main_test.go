package main

import (
	"strings"
	"testing"
)

// The binary carries the notices of what it links (make notices), and
// prints them; --help and workflow start without any settings.
func TestCommands(t *testing.T) {
	t.Parallel()
	var out, errs strings.Builder
	if code := run([]string{"notices"}, &out, &errs); code != 0 {
		t.Fatalf("notices: %d %s", code, errs.String())
	}
	for _, want := range []string{"Third-party software in Hagane's reviewer", "github.com/anthropics/anthropic-sdk-go/v2", "github.com/openai/openai-go/v3",
		"Apache License", "docs/licences-reviewer.csv"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("the notices lack %q; run make notices", want)
		}
	}
	out.Reset()
	if code := run([]string{"--help"}, &out, &errs); code != 0 || !strings.Contains(out.String(), "notices") {
		t.Fatalf("--help: %d %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"workflow", "-agent", "rev"}, &out, &errs); code != 0 || !strings.Contains(out.String(), "agent_task") {
		t.Fatalf("workflow: %d %q", code, out.String())
	}
}
