package findings

import (
	"strings"
	"testing"
)

const sample = `{"version": "2.1.0", "runs": [{
  "tool": {"driver": {"name": "gosec", "version": "2.21.4", "rules": [
    {"id": "G304", "properties": {"tags": ["security", "CWE-22"]}, "shortDescription": {"text": "file inclusion"}},
    {"id": "G104", "defaultConfiguration": {"level": "warning"}},
    {"id": "S1000", "defaultConfiguration": {"level": "note"}}
  ]}},
  "originalUriBaseIds": {"SRCROOT": {"uri": "file:///work/repo/"}},
  "results": [
    {"ruleId": "G304", "level": "error", "message": {"text": "Potential file inclusion via variable"},
     "locations": [{"physicalLocation": {"artifactLocation": {"uri": "file:///work/repo/cmd/main.go"},
       "region": {"startLine": 12, "endLine": 12}}}],
     "partialFingerprints": {"primaryLocationLineHash": "abc", "a": "1"}},
    {"ruleIndex": 1, "message": {"text": "Errors unhandled"},
     "locations": [{"physicalLocation": {"artifactLocation": {"uri": "internal/x.go", "uriBaseId": "SRCROOT"},
       "region": {"startLine": 4}}}],
     "suppressions": [{"kind": "inSource", "status": "accepted"}]},
    {"ruleId": "S1000", "message": {"text": "style"},
     "locations": [{"physicalLocation": {"artifactLocation": {"uri": "a.go"}, "region": {"startLine": 1}}}]},
    {"ruleId": "G304", "message": {"text": "outside"},
     "locations": [{"physicalLocation": {"artifactLocation": {"uri": "file:///etc/passwd"}, "region": {"startLine": 1}}}]},
    {"ruleId": "G104", "message": {"text": "escapes"},
     "locations": [{"physicalLocation": {"artifactLocation": {"uri": "../other/x.go"}, "region": {"startLine": 1}}}]},
    {"ruleId": "G104", "message": {"text": "no location"}}
  ]}]}`

func TestParseSARIF(t *testing.T) {
	runs, err := ParseSARIF(strings.NewReader(sample), "/work/repo")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Tool != "gosec" || runs[0].Version != "2.21.4" {
		t.Fatalf("runs %+v", runs)
	}
	r := runs[0]
	// The two outside the repository and the one without a location are
	// skipped; the note is style, which the server may store.
	if len(r.Findings) != 3 || r.Skipped != 3 || r.Findings[2].Category != Style {
		t.Fatalf("findings %+v, skipped %d", r.Findings, r.Skipped)
	}
	f := r.Findings[0]
	if f.RuleID != "G304" || f.Path != "cmd/main.go" || f.StartLine != 12 || f.Level != LevelError || f.Category != Security ||
		f.Fingerprint != "a=1;primaryLocationLineHash=abc" || f.Suppressed {
		t.Errorf("first %+v", f)
	}
	g := r.Findings[1]
	if g.RuleID != "G104" || g.Path != "internal/x.go" || g.Level != LevelWarn || g.Category != Correctness || !g.Suppressed ||
		g.EndLine != 4 || g.Fingerprint != "" {
		t.Errorf("second %+v", g)
	}
	if _, err := ParseSARIF(strings.NewReader("{"), "/"); err == nil {
		t.Error("broken JSON parsed")
	}
}

func TestCleanFingerprint(t *testing.T) {
	locate := func(path string, line int) string {
		if path == "a.go" && line >= 10 && line <= 30 {
			return "a::F"
		}
		return ""
	}
	at := func(line int, msg string) Finding {
		return Finding{RuleID: "G104", Level: LevelWarn, Category: Correctness, Path: "./a.go", StartLine: line, Message: msg}
	}
	a, ok := clean("gosec", at(12, "Errors unhandled at line 12"), locate)
	if !ok || a.node != "a::F" || a.Path != "a.go" || len(a.fingerprint) != 32 {
		t.Fatalf("clean %+v %v", a, ok)
	}
	// Moved within the declaration, with the line number in its message:
	// the same finding.
	if b, _ := clean("gosec", at(20, "Errors unhandled at line 20"), locate); b.fingerprint != a.fingerprint {
		t.Error("a moved finding changed its fingerprint")
	}
	if c, _ := clean("gosec", at(40, "Errors unhandled at line 40"), locate); c.fingerprint == a.fingerprint {
		t.Error("a finding outside the declaration kept its fingerprint")
	}
	if d, _ := clean("semgrep", at(12, "Errors unhandled at line 12"), locate); d.fingerprint == a.fingerprint {
		t.Error("another tool's finding shares the fingerprint")
	}
	secret := at(12, "token ghp_"+strings.Repeat("a", 36)+"\nsecond line")
	if s, _ := clean("gosec", secret, locate); strings.Contains(s.Message, "ghp_") || strings.Contains(s.Message, "\n") {
		t.Errorf("message not redacted to one line: %q", s.Message)
	}
	for _, bad := range []Finding{
		{RuleID: "x", Level: LevelWarn, Category: Correctness, Path: "../a.go"},
		{RuleID: "x", Level: LevelWarn, Category: Correctness, Path: "/etc/passwd"},
		{RuleID: "", Level: LevelWarn, Category: Correctness, Path: "a.go"},
		{RuleID: "x", Level: "fatal", Category: Correctness, Path: "a.go"},
		{RuleID: "x", Level: LevelWarn, Category: "lint", Path: "a.go"},
	} {
		if _, ok := clean("gosec", bad, locate); ok {
			t.Errorf("accepted %+v", bad)
		}
	}
}
