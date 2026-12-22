// Package secrets detects common credential formats in text that is about
// to be stored as shared memory. It is a tripwire for accidents, not a
// guarantee: it cannot recognise every secret, and a determined writer can
// evade it. See docs/security/threat-model.md.
package secrets

import (
	"math"
	"regexp"
	"sort"
	"strings"
)

// Finding names a detected credential type and the field it was found in.
// It never includes the matched text, so findings are safe to log, audit
// and return to clients.
type Finding struct {
	Field string `json:"field"`
	Rule  string `json:"rule"`
}

type rule struct {
	name string
	re   *regexp.Regexp
	// hints are literals every match contains; the regexp runs only on
	// the lines holding one (lower-cased first when fold is set). That
	// keeps scanning whole files fast: a leading \b defeats the regexp
	// package's literal-prefix search.
	hints []string
	fold  bool
	// value is the capture group holding the credential (0: the match).
	value int
	// entropy, when > 0, is the minimum Shannon entropy (bits per
	// character) of the value, to skip placeholders like "changeme".
	entropy float64
	// code, when set, skips unquoted values that are code rather than a
	// literal (a call, a variable, a dotted name); quote is the capture
	// group of the optional opening quote.
	code  bool
	quote int
}

// Rules are deliberately specific: false positives block legitimate
// memories and blank out code, so generic "long random string" detection
// is limited to assignments that name a secret.
var rules = []rule{
	{name: "private_key", re: regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----`),
		hints: []string{"PRIVATE KEY"}},
	{name: "aws_access_key_id", re: regexp.MustCompile(`\b(?:AKIA|ASIA|ABIA|ACCA)[0-9A-Z]{16}\b`),
		hints: []string{"AKIA", "ASIA", "ABIA", "ACCA"}},
	{name: "aws_secret_access_key", re: regexp.MustCompile(`(?i)aws.{0,20}secret.{0,20}[:=]\s*["']?([A-Za-z0-9/+=]{40})\b`),
		hints: []string{"aws"}, fold: true, value: 1, entropy: 4.0},
	{name: "github_token", re: regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b|\bgithub_pat_[A-Za-z0-9_]{60,}\b`),
		hints: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}},
	{name: "gitlab_token", re: regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`), hints: []string{"glpat-"}},
	{name: "slack_token", re: regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}\b`), hints: []string{"xox"}},
	{name: "slack_webhook", re: regexp.MustCompile(`https://hooks\.slack\.com/services/T[A-Za-z0-9_]+/B[A-Za-z0-9_]+/[A-Za-z0-9_]+`),
		hints: []string{"hooks.slack.com"}},
	{name: "google_api_key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`), hints: []string{"AIza"}},
	{name: "stripe_secret_key", re: regexp.MustCompile(`\b(?:sk|rk)_live_[0-9A-Za-z]{20,}\b`), hints: []string{"_live_"}},
	{name: "openai_api_key", re: regexp.MustCompile(`\bsk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_-]{32,}\b`), hints: []string{"sk-"}},
	{name: "anthropic_api_key", re: regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{32,}\b`), hints: []string{"sk-ant-"}},
	{name: "npm_token", re: regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`), hints: []string{"npm_"}},
	{name: "codeboard_token", re: regexp.MustCompile(`\btm(?:pat|rt)_[A-Za-z0-9_-]{30,}\b`), hints: []string{"tmpat_", "tmrt_"}},
	{name: "jwt", re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{20,}\b`), hints: []string{"eyJ"}},
	{name: "url_credentials", re: regexp.MustCompile(`\b[a-z][a-z0-9+.-]{1,20}://[^\s/:@]{1,64}:([^\s/@]{6,})@[^\s/]+`),
		hints: []string{"://"}, value: 1, entropy: 2.5},
	// "secret" must start a word, so a reference to a secret by name
	// (existingSecret:, secretName:) is not taken for one.
	{name: "password_assignment", re: regexp.MustCompile(`(?i)(?:password|passwd|pwd|(?:^|[^a-z])secret|api[_-]?key|access[_-]?token|auth[_-]?token|client[_-]?secret)\s*[:=]\s*(["']?)([^\s"'<>]{12,})`),
		hints: []string{"password", "passwd", "pwd", "secret", "api", "token"}, fold: true, value: 2, entropy: 3.5, code: true, quote: 1},
}

// Scan checks named fields and returns one finding per (field, rule),
// sorted for stable output.
func Scan(fields map[string]string) []Finding {
	var out []Finding
	for field, text := range fields {
		if text == "" {
			continue
		}
		var lower string
		for _, r := range rules {
			if len(r.find(text, &lower, true)) > 0 {
				out = append(out, Finding{Field: field, Rule: r.name})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Field != out[j].Field {
			return out[i].Field < out[j].Field
		}
		return out[i].Rule < out[j].Rule
	})
	return out
}

// find returns the accepted matches of r in text, as submatch index
// slices, scanning only the lines that hold a hint. lower caches the
// lower-cased text across rules. With first, it stops at one.
func (r rule) find(text string, lower *string, first bool) [][]int {
	hay := text
	if r.fold {
		if *lower == "" {
			*lower = asciiLower(text)
		}
		hay = *lower
	}
	var out [][]int
	next := 0 // lines before next are done
	for i := 0; i < len(hay); {
		at := -1
		for _, h := range r.hints {
			if j := strings.Index(hay[i:], h); j >= 0 && (at < 0 || i+j < at) {
				at = i + j
			}
		}
		if at < 0 {
			break
		}
		// The hint's line and the next one (an assignment's value may
		// follow a line break).
		lo := max(strings.LastIndexByte(text[:at], '\n')+1, next)
		hi := len(text)
		if e := strings.IndexByte(text[at:], '\n'); e >= 0 {
			hi = at + e + 1
			if e2 := strings.IndexByte(text[hi:], '\n'); e2 >= 0 {
				hi += e2
			} else {
				hi = len(text)
			}
		}
		for _, m := range r.re.FindAllStringSubmatchIndex(text[lo:hi], -1) {
			for k := range m {
				if m[k] >= 0 {
					m[k] += lo
				}
			}
			if r.accept(text, m) && (len(out) == 0 || m[0] >= out[len(out)-1][1]) {
				out = append(out, m)
				if first {
					return out
				}
			}
		}
		next = hi
		i = max(at+1, hi)
	}
	return out
}

// asciiLower lower-cases ASCII letters only, so byte offsets in the result
// are offsets in text (strings.ToLower can change a character's length).
func asciiLower(text string) string {
	b := []byte(text)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// valueSpan is where the credential itself is in a match.
func (r rule) valueSpan(m []int) (int, int) {
	if r.value > 0 && 2*r.value+1 < len(m) && m[2*r.value] >= 0 {
		return m[2*r.value], m[2*r.value+1]
	}
	return m[0], m[1]
}

var (
	codeName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*$`)
	// envName is an environment variable's name (AWS_SECRET_ACCESS_KEY),
	// which code often holds in a quoted string.
	envName = regexp.MustCompile(`^[A-Z][A-Z]*(?:_[A-Z]+)+$`)
)

// accept applies the checks a regexp cannot: placeholders, entropy, and
// for assignments, values that are code.
func (r rule) accept(text string, m []int) bool {
	s, e := r.valueSpan(m)
	v := text[s:e]
	if placeholder(v) {
		return false
	}
	if r.code && envName.MatchString(v) {
		return false
	}
	if r.code && (r.quote == 0 || m[2*r.quote] == m[2*r.quote+1]) {
		// Trailing punctuation, and the backtick closing a Markdown code
		// span (`ClientSecret: opts.ClientSecret`), are not the value's.
		bare := strings.TrimRight(v, ",;).`")
		switch {
		case strings.ContainsAny(bare, "([{"), strings.ContainsAny(bare[:1], "$%@&*"):
			return false // a call, an index, a variable or a template
		case codeName.MatchString(bare) && !strings.ContainsAny(bare, "0123456789"):
			return false // an identifier or dotted name
		}
	}
	return r.entropy <= 0 || entropy(v) >= r.entropy
}

// placeholder recognises obvious examples so documentation about
// configuration ("password: <your-password>") is not rejected.
func placeholder(v string) bool {
	l := strings.ToLower(v)
	for _, p := range []string{"example", "placeholder", "changeme", "your", "xxxx", "****", "redacted", "${", "{{", "env(",
		"sample", "dummy", "fake", "password", "passwd"} {
		if strings.Contains(l, p) {
			return true
		}
	}
	return false
}

func entropy(s string) float64 {
	if s == "" {
		return 0
	}
	counts := map[rune]float64{}
	n := 0.0
	for _, c := range s {
		counts[c]++
		n++
	}
	h := 0.0
	for _, c := range counts {
		p := c / n
		h -= p * math.Log2(p)
	}
	return h
}
