package secrets

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// RedactionVersion changes whenever the rules, and so Redact's output,
// change; clients key their cache of redacted hashes by it.
//
// 2: a closing backtick or period no longer stops a value reading as code.
const RedactionVersion = 2

// Span is the byte range of a detected credential in a text. Like Finding,
// it never carries the matched text.
type Span struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Rule  string `json:"rule"`
}

// redactedMark starts every replacement. placeholder() treats it as an
// example, so redacted text scans clean.
const redactedMark = "[redacted]"

var privateKeyEnd = regexp.MustCompile(`-----END (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----`)

// Locate returns where text holds credentials, by the rules Scan uses,
// sorted and with overlaps merged (a merged span keeps the first rule).
// Rules that capture a value (an assignment, a URL's password) mark only
// the value, so the name stays readable. A private key is marked from its
// BEGIN line through its END line, or to the end of the text when the END
// line is missing.
func Locate(text string) []Span {
	var out []Span
	var lower string
	for _, r := range rules {
		for _, m := range r.find(text, &lower, false) {
			start, end := r.valueSpan(m)
			if r.name == "private_key" {
				if e := privateKeyEnd.FindStringIndex(text[m[1]:]); e != nil {
					end = m[1] + e[1]
				} else {
					end = len(text)
				}
			}
			out = append(out, Span{Start: start, End: end, Rule: r.name})
		}
	}
	slices.SortFunc(out, func(a, b Span) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(b.End, a.End), strings.Compare(a.Rule, b.Rule))
	})
	merged := out[:0]
	for _, s := range out {
		if n := len(merged); n > 0 && s.Start < merged[n-1].End {
			merged[n-1].End = max(merged[n-1].End, s.End)
			continue
		}
		merged = append(merged, s)
	}
	return merged
}

// Redact replaces every credential Locate finds with "[redacted]" padded
// with '*' to the same byte length, keeping newlines, so line numbers and
// byte offsets do not move. Each line of a span gets its own mark; a line
// segment shorter than the mark is filled with '*'. It returns the spans
// it replaced.
func Redact(text string) (string, []Span) {
	spans := Locate(text)
	if len(spans) == 0 {
		return text, nil
	}
	b := []byte(text)
	for _, s := range spans {
		for seg := s.Start; seg < s.End; {
			end := seg
			for end < s.End && b[end] != '\n' {
				end++
			}
			n := 0
			if end-seg >= len(redactedMark) {
				n = copy(b[seg:end], redactedMark)
			}
			for i := seg + n; i < end; i++ {
				b[i] = '*'
			}
			seg = end + 1 // past the newline
		}
	}
	return string(b), spans
}
