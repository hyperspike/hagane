package client

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

const sampleRecord = "# Decision: queue retries with backoff\n\n" +
	"Status: accepted, 2026-01-02. Builds on `jobs.md`.\n\n" +
	"An intro paragraph.\n\n" +
	"## Context\n\nJobs failed in bursts.\n\nA second paragraph.\n\n" +
	"## Decision\n\nRetry with exponential backoff.\n\n### Limits\n\nAt most 5 attempts.\n\n" +
	"```sh\n## not a heading\n```\n\n" +
	"## Alternatives considered\n\nNo retries.\n"

func TestParseDecisionRecord(t *testing.T) {
	r := ParseDecisionRecord("docs/decisions/retries.md", sampleRecord)
	if r.Title != "queue retries with backoff" {
		t.Errorf("title = %q", r.Title)
	}
	if r.Status != "Status: accepted, 2026-01-02. Builds on `jobs.md`." {
		t.Errorf("status = %q", r.Status)
	}
	for _, want := range []string{"Status: accepted", "## Decision", "Retry with exponential backoff.", "### Limits",
		"At most 5 attempts.", "## not a heading", "Imported from `docs/decisions/retries.md`."} {
		if !strings.Contains(r.Content, want) {
			t.Errorf("content lacks %q:\n%s", want, r.Content)
		}
	}
	for _, not := range []string{"Alternatives", "No retries", "Jobs failed", "intro paragraph"} {
		if strings.Contains(r.Content, not) {
			t.Errorf("content has %q:\n%s", not, r.Content)
		}
	}
	if r.Rationale != "Jobs failed in bursts.\n\nA second paragraph." {
		t.Errorf("rationale = %q", r.Rationale)
	}
	if r.SupersededBy != "" {
		t.Errorf("superseded by %q", r.SupersededBy)
	}
}

func TestParseDecisionRecordWithoutDecisionSection(t *testing.T) {
	r := ParseDecisionRecord("docs/adr/0001-use-go.md", "Status: proposed\n\nWe use Go.\n\nFor everything.\n\n## Consequences\n\nFast builds.\n")
	if r.Title != "0001-use-go" {
		t.Errorf("title = %q", r.Title)
	}
	if !strings.HasPrefix(r.Content, "Status: proposed\n\nWe use Go.\n\nFor everything.\n\nImported from") {
		t.Errorf("content = %q", r.Content)
	}
	if r.Rationale != "" {
		t.Errorf("rationale = %q", r.Rationale)
	}
}

func TestParseDecisionRecordSupersededBy(t *testing.T) {
	for status, want := range map[string]string{
		"Status: superseded by [the new one](new.md), 2026-02-01.": "docs/decisions/new.md",
		"Status: Superseded by `other.md`.":                        "docs/decisions/other.md",
		"Status: superseded by ../adr/0002-x.md":                   "docs/adr/0002-x.md",
		"Status: superseded by [root](/docs/y.md#section)":         "docs/y.md",
		"Status: superseded by the new design":                     "",
		"Status: superseded by https://example.com/x.md":           "",
		"Status: superseded by ../../../../etc.md":                 "",
		"Status: accepted, see new.md":                             "",
	} {
		r := ParseDecisionRecord("docs/decisions/old.md", "# Old\n\n"+status+"\n\n## Decision\n\nX.\n")
		if r.SupersededBy != want {
			t.Errorf("%q: superseded by %q, want %q", status, r.SupersededBy, want)
		}
	}
}

func TestParseDecisionRecordCutsLongSections(t *testing.T) {
	var b strings.Builder
	b.WriteString("# " + strings.Repeat("T", 300) + "\n\n## Decision\n\n")
	for range 3000 {
		b.WriteString("A paragraph of the decision that goes on a while.\n\n")
	}
	b.WriteString("## Context\n\n")
	for range 1500 {
		b.WriteString("Context paragraph é.\n\n")
	}
	r := ParseDecisionRecord("docs/decisions/long.md", b.String())
	if n := utf8.RuneCountInString(r.Title); n != recordTitleMax {
		t.Errorf("title has %d characters", n)
	}
	if n := utf8.RuneCountInString(r.Content); n > recordContentMax {
		t.Errorf("content has %d characters", n)
	}
	if !strings.Contains(r.Content, "(Cut here; the rest is in `docs/decisions/long.md`.)") ||
		!strings.HasSuffix(r.Content, "Imported from `docs/decisions/long.md`.") {
		t.Errorf("content does not say it was cut:\n%s", r.Content[len(r.Content)-300:])
	}
	if strings.Contains(r.Content, "while.\n\nA paragraph of the decision that goes on a whi\n") {
		t.Error("cut inside a paragraph")
	}
	if n := utf8.RuneCountInString(r.Rationale); n > recordRationaleMax {
		t.Errorf("rationale has %d characters", n)
	}
}

// Every record in this repository maps to fields the server accepts.
func TestParseRepositoryRecords(t *testing.T) {
	files, _ := filepath.Glob("../../docs/decisions/*.md")
	if len(files) == 0 {
		t.Skip("no records")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		p := "docs/decisions/" + filepath.Base(f)
		r := ParseDecisionRecord(p, string(b))
		if r.Title == "" || utf8.RuneCountInString(r.Title) > recordTitleMax || strings.HasPrefix(r.Title, "Decision:") {
			t.Errorf("%s: title %q", p, r.Title)
		}
		if utf8.RuneCountInString(r.Content) > recordContentMax || utf8.RuneCountInString(r.Rationale) > recordRationaleMax {
			t.Errorf("%s: too long", p)
		}
		if strings.TrimSpace(strings.TrimSuffix(r.Content, "Imported from `"+p+"`.")) == "" {
			t.Errorf("%s: nothing imported", p)
		}
	}
}

func TestMatchGlob(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"docs/decisions/*.md", "docs/decisions/rls.md", true},
		{"docs/decisions/*.md", "docs/decisions/sub/rls.md", false},
		{"docs/adr/**/*.md", "docs/adr/0001.md", true},
		{"docs/adr/**/*.md", "docs/adr/a/b/0001.md", true},
		{"docs/adr/**/*.md", "docs/other/0001.md", false},
		{"**/ADR-*.md", "x/y/ADR-1.md", true},
	} {
		if got := matchGlob(c.pattern, c.name); got != c.want {
			t.Errorf("matchGlob(%q, %q) = %v", c.pattern, c.name, got)
		}
	}
}

func TestParseDecisionPatterns(t *testing.T) {
	for v, want := range map[string][]string{
		`off`: nil,
		`on`:  DefaultDecisionPatterns,
		`["docs/decisions/*.md", "docs/adr/**/*.md"]`: {"docs/decisions/*.md", "docs/adr/**/*.md"},
		`rfcs/*.md, /etc/*.md, a\b.md`:                {"rfcs/*.md"},
	} {
		if got := parseDecisionPatterns(v); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", v, got, want)
		}
	}
}
