package rules

import (
	"reflect"
	"testing"
)

func TestPatternMatcher(t *testing.T) {
	for _, c := range []struct {
		p    PatternParams
		s    string
		pass bool
	}{
		{PatternParams{Operator: StartsWith, Pattern: "JIRA-"}, "JIRA-1 fix", true},
		{PatternParams{Operator: StartsWith, Pattern: "JIRA-"}, "fix JIRA-1", false},
		{PatternParams{Operator: EndsWith, Pattern: "@acme.com"}, "a@acme.com", true},
		{PatternParams{Operator: Contains, Pattern: "WIP", Negate: true}, "WIP: later", false},
		{PatternParams{Operator: Contains, Pattern: "WIP", Negate: true}, "done", true},
		{PatternParams{Operator: Regex, Pattern: `^[A-Z]+-\d+ `}, "ABC-12 x", true},
		{PatternParams{Operator: Regex, Pattern: `^[A-Z]+-\d+ `}, "abc-12 x", false},
		{PatternParams{Operator: Regex, Pattern: `(`}, "anything", false}, // fails closed
	} {
		if got := c.p.Matcher()(c.s); got != c.pass {
			t.Errorf("%+v on %q: %v", c.p, c.s, got)
		}
	}
	for _, p := range []PatternParams{{Operator: "glob", Pattern: "x"}, {Operator: Regex, Pattern: "("}, {Operator: Contains}} {
		if p.Check() == "" {
			t.Errorf("%+v passed its check", p)
		}
	}
	if d := (PatternParams{Operator: StartsWith, Pattern: "JIRA-", Negate: true}).Describe(); d != `must not start with "JIRA-"` {
		t.Errorf("describe: %s", d)
	}
}

func TestFileParams(t *testing.T) {
	for in, want := range map[string]string{"EXE": ".exe", ".Tar.GZ": ".tar.gz", "*.dll": ".dll"} {
		if got, ok := Extension(in); !ok || got != want {
			t.Errorf("extension %q: %q %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", ".", "a/b", "*"} {
		if _, ok := Extension(bad); ok {
			t.Errorf("extension %q passed", bad)
		}
	}
	f := FileParams{Paths: []string{"secrets/**", "*.pem"}, Extensions: []string{".exe", ".tar.gz"}}
	for path, want := range map[string]string{"secrets/a/b": "secrets/**", "key.pem": "*.pem", "dir/key.pem": "", "src/a.go": ""} {
		if got := f.PathRestricted(path); got != want {
			t.Errorf("path %s: %q", path, got)
		}
	}
	for path, want := range map[string]string{"bin/Tool.EXE": ".exe", "x.tar.gz": ".tar.gz", ".exe": "", "exe": "", "a.gz": ""} {
		if got := f.ExtensionRestricted(path); got != want {
			t.Errorf("extension of %s: %q", path, got)
		}
	}
}

// TestPushRulesStored: each push rule keeps its own parameters through
// EncodeRules and ParseRules.
func TestPushRulesStored(t *testing.T) {
	types := []string{MaxFileSize, FilePathRestriction, FileExtensionRestriction, MaxFilePathLength, CommitMessagePattern, CommitterEmailPattern}
	ps := Params{
		Files: &FileParams{MaxFileSize: 5, Paths: []string{"a/**"}, Extensions: []string{".exe"}, MaxPathLength: 200},
		Patterns: map[string]PatternParams{
			CommitMessagePattern:  {Name: "ticket", Operator: Regex, Pattern: "^T-"},
			CommitterEmailPattern: {Operator: EndsWith, Pattern: "@acme.com", Negate: true},
		},
	}
	gotTypes, got := ParseRules(EncodeRules(types, ps))
	if !reflect.DeepEqual(gotTypes, types) || !reflect.DeepEqual(got.Files, ps.Files) || !reflect.DeepEqual(got.Patterns, ps.Patterns) {
		t.Fatalf("stored as %v %+v %+v", gotTypes, got.Files, got.Patterns)
	}
	// One rule stores only its own field.
	_, one := ParseRules(EncodeRules([]string{MaxFileSize}, ps))
	if !reflect.DeepEqual(one.Files, &FileParams{MaxFileSize: 5}) {
		t.Fatalf("max_file_size alone: %+v", one.Files)
	}
}
