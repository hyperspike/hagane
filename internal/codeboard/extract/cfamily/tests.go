package cfamily

import (
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
)

// Tests in C and C++:
//
//   - GoogleTest: TEST, TEST_F, TEST_P, TYPED_TEST and TYPED_TEST_P define
//     functions named by their arguments (function in cfamily.go). They
//     are tests of framework "gtest" with test_id Suite.Name, what
//     --gtest_filter selects.
//   - Catch2 (and doctest): TEST_CASE("name", "[tags]"), SCENARIO and
//     TEST_CASE_METHOD(Fixture, "name") do not parse as declarations, so
//     they are found in the source and become `test` nodes over their
//     braces, test_id the name. Their calls stay the file's.

var gtestMacros = map[string]bool{"TEST": true, "TEST_F": true, "TEST_P": true, "TYPED_TEST": true, "TYPED_TEST_P": true}

// gtestAttrs marks d, defined by macro with params "(Suite, Name)".
func gtestAttrs(d *resolve.Def, macro, params string) {
	if !gtestMacros[macro] {
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimSpace(params), "()"), ",")
	if len(parts) < 2 {
		return
	}
	suite, name := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	if !identRe.MatchString(suite) || !identRe.MatchString(name) {
		return
	}
	d.Attrs = map[string]any{"test_kind": "test", "test_framework": "gtest", "test_id": suite + "." + name}
}

var catchCase = regexp.MustCompile(`(?m)^[ \t]*(TEST_CASE|SCENARIO|TEST_CASE_METHOD)[ \t]*\(\s*(?:[A-Za-z_]\w*\s*,\s*)?"((?:[^"\\\n]|\\.)*)"[^\n{]*\{`)

// catchTests declares Catch2 and doctest test cases.
func (f *file) catchTests(src []byte) {
	if !strings.Contains(string(src), "TEST_CASE") && !strings.Contains(string(src), "SCENARIO") {
		return
	}
	text := string(src)
	for _, m := range catchCase.FindAllStringSubmatchIndex(text, -1) {
		title := text[m[4]:m[5]]
		if strings.TrimSpace(title) == "" {
			continue
		}
		open := m[1] - 1
		end := matchBrace(text, open)
		if end < 0 {
			continue
		}
		start := 1 + strings.Count(text[:m[0]], "\n")
		key := f.rel + "::" + title
		if _, dup := f.byKey[key]; dup {
			continue
		}
		d := &resolve.Def{Key: key, Kind: "test", Name: title, Qualified: title,
			StartLine: start, EndLine: 1 + strings.Count(text[:end], "\n"), SpanStart: m[0], SpanEnd: end + 1,
			Signature: strings.TrimSpace(text[m[0]:open])}
		d.Attrs = map[string]any{"test_kind": "test", "test_framework": "catch2", "test_id": title}
		f.byKey[key] = d
		f.r.mod.Defs = append(f.r.mod.Defs, d)
	}
}

// matchBrace is the index of the brace closing the one at open, skipping
// strings, characters and comments, or -1.
func matchBrace(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch c := s[i]; c {
		case '"', '\'':
			for i++; i < len(s) && s[i] != c; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '/':
			if i+1 < len(s) && s[i+1] == '/' {
				for i < len(s) && s[i] != '\n' {
					i++
				}
			} else if i+1 < len(s) && s[i+1] == '*' {
				if j := strings.Index(s[i+2:], "*/"); j >= 0 {
					i += j + 3
				}
			}
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}
