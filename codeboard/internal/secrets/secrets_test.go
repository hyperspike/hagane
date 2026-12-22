package secrets

import (
	"strings"
	"testing"
)

// Test values are assembled at run time so this file does not itself trip
// secret scanners.
func join(parts ...string) string {
	s := ""
	for _, p := range parts {
		s += p
	}
	return s
}

func TestScanDetects(t *testing.T) {
	cases := map[string]string{
		"private_key":         join("-----BEGIN ", "RSA PRIVATE KEY-----\nMIIE..."),
		"aws_access_key_id":   "key id " + join("AKIA", "Q3EGRZ7J4K2XMPLT"),
		"github_token":        "use " + join("ghp_", "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"),
		"slack_token":         join("xoxb-", "1234567890-abcdefghij"),
		"google_api_key":      join("AIza", "SyA1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q"),
		"stripe_secret_key":   join("sk_live_", "51Hc8aXbQ2wErTyUiOpAsDfGh"),
		"codeboard_token":     join("tmpat_", "Zm9vYmFyYmF6cXV4cXV1eHF1dXhxdXV4cXV1eA"),
		"jwt":                 join("eyJhbGciOiJFUzI1NiJ9", ".", "eyJzdWIiOiIxMjM0NTY3ODkwIn0", ".", "c2lnbmF0dXJlLXNpZ25hdHVyZS1zaWduYXR1cmU"),
		"url_credentials":     join("postgres://app:", "Qz8!vR2#mK9pL4xT", "@db.internal:5432/app"),
		"password_assignment": join("DB_PASSWORD=", "h7Gq2LmZ9xVb4Rt1Nc8K"),
	}
	for rule, text := range cases {
		got := Scan(map[string]string{"content": text})
		found := false
		for _, f := range got {
			if f.Rule == rule && f.Field == "content" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: not detected in %q (got %v)", rule, text, got)
		}
	}
}

func TestScanIgnoresOrdinaryText(t *testing.T) {
	for _, text := range []string{
		"We chose PostgreSQL for payments-api because we need ACID transactions.",
		"Set password: <your-password> in the deployment secret, never in code.",
		"password = changeme_in_production_please",
		"The api_key setting is read from CODEBOARD_API_KEY_FILE.",
		"See https://github.com/acme/payments/pull/42 for the discussion.",
		"Token rotation runs every 90 days; tokens start with tmpat_.",
		"Use postgres://user@localhost/db for local development.",
	} {
		if got := Scan(map[string]string{"content": text}); len(got) > 0 {
			t.Errorf("false positive on %q: %v", text, got)
		}
	}
}

func TestLocateAndRedact(t *testing.T) {
	pw := join("h7Gq2LmZ9", "xVb4Rt1Nc8K")
	key := join("-----BEGIN ", "RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\nq9z8\n-----END RSA ", "PRIVATE KEY-----")
	tok := join("ghp_", "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8")
	text := "const DB_PASSWORD = \"" + pw + "\"\n" +
		"// a comment\n" +
		key + "\n" +
		"client(" + tok + ")\n" +
		"password = changeme_in_production_please\n"
	spans := Locate(text)
	rules := []string{}
	for _, s := range spans {
		rules = append(rules, s.Rule)
	}
	if len(spans) != 3 || rules[0] != "password_assignment" || rules[1] != "private_key" || rules[2] != "github_token" {
		t.Fatalf("spans %+v", spans)
	}
	// An assignment marks only its value.
	if got := text[spans[0].Start:spans[0].End]; got != pw {
		t.Errorf("assignment span %q", got)
	}
	// A key runs from BEGIN through END.
	if got := text[spans[1].Start:spans[1].End]; got != key {
		t.Errorf("key span %q", got)
	}
	red, _ := Redact(text)
	if len(red) != len(text) || strings.Count(red, "\n") != strings.Count(text, "\n") {
		t.Fatalf("redaction moved text:\n%s", red)
	}
	for _, secret := range []string{pw, tok, "MIIEowIBAAKCAQEA"} {
		if strings.Contains(red, secret) {
			t.Errorf("%q survived redaction", secret)
		}
	}
	if !strings.Contains(red, "const DB_PASSWORD = \"[redacted]**********\"") || !strings.Contains(red, "client([redacted]") ||
		!strings.Contains(red, "password = changeme_in_production_please") {
		t.Errorf("redacted text:\n%s", red)
	}
	// Each line of the key keeps its length; short lines are stars.
	if !strings.Contains(red, "\n[redacted]******\n****\n") {
		t.Errorf("key lines:\n%s", red)
	}
	// Redacted text scans clean, so the server's second scan agrees.
	if f := Scan(map[string]string{"file": red}); len(f) > 0 {
		t.Errorf("redacted text still scans: %v", f)
	}
	if out, spans := Redact("nothing here"); out != "nothing here" || spans != nil {
		t.Errorf("clean text: %q %v", out, spans)
	}
	// A key without an END line is redacted to the end.
	trunc := join("-----BEGIN ", "OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n")
	if red, _ := Redact("x\n" + trunc); strings.Contains(red, "b3BlbnNz") {
		t.Errorf("truncated key: %q", red)
	}
}

// Every detection case redacts to text that scans clean.
func TestRedactAllRules(t *testing.T) {
	for rule, text := range map[string]string{
		"aws_secret_access_key": "aws_secret_access_key = " + join("wJalrXUtnFEMI/K7MDENG/", "bPxRfiCYzEXAMPLEKEY1"),
		"url_credentials":       join("postgres://app:", "Qz8!vR2#mK9pL4xT", "@db.internal:5432/app"),
		"jwt":                   join("eyJhbGciOiJFUzI1NiJ9", ".", "eyJzdWIiOiIxMjM0NTY3ODkwIn0", ".", "c2lnbmF0dXJlLXNpZ25hdHVyZS1zaWduYXR1cmU"),
		"slack_webhook":         join("https://hooks.slack.com/services/", "T0001/B0002/abcdefghijklmnop"),
		"openai_api_key":        join("sk-proj-", "abcdefghijklmnopqrstuvwxyzABCDEF0123"),
	} {
		red, spans := Redact(text)
		if f := Scan(map[string]string{"x": red}); len(f) > 0 || len(red) != len(text) {
			t.Errorf("%s: %q still scans %v (spans %v)", rule, red, f, spans)
		}
	}
}

// Code that handles credentials is not a credential: assignments whose
// value is a call, a variable or a name are left alone, and so are names
// of secrets. Literals still count.
func TestScanCodeIsNotACredential(t *testing.T) {
	pw := join("h7Gq2LmZ9", "xVb4Rt1Nc8K")
	for _, text := range []string{
		"password = fallback_getpass(stream)",
		"ClientSecret: opts.ClientSecret,",
		"repoOpts.Repo.Password = cli.PromptPassword(repoOpts.Repo.Username)",
		"CurrentPassword: currentPassword,",
		`--data-urlencode "password=$KC_ADMIN_PASSWORD"`,
		"existingSecret: codeboard-idp-keycloak",
		"secretName: codeboard-signing-keys",
		"tls_password=tls_password_from_env",
		"access_token = self.session_token_cache[key]",
		"AccessKeyId: " + join("AKIA", "IOSFODNN7EXAMPLE"),
		"https://username:password@proxy.com",
		`AccessToken: "SampleAccessTokenValue"`,
		`ENV_VAR_AUTH_TOKEN = 'AWS_BEARER_TOKEN_BEDROCK'`,
		// Code quoted in Markdown: the closing backtick is not the value's.
		"`ClientSecret: opts.ClientSecret`",
		"set `password = fallback_getpass(stream)`, then",
		"`access_token = self.session_token_cache[key]`.",
	} {
		if got := Scan(map[string]string{"x": text}); len(got) > 0 {
			t.Errorf("false positive on %q: %v", text, got)
		}
	}
	for _, text := range []string{
		`const DB_PASSWORD = "` + pw + `"`,
		"DB_SECRET=" + pw,
		"secret: " + pw,
		`client_secret = '` + pw + `'`,
		"apiKey: " + pw,
		"access_token = abc123def456ghi789jkl",
		// A literal in a Markdown code span is still a literal.
		"`secret: " + pw + "`",
		"`DB_PASSWORD=" + pw + "`,",
	} {
		if got := Scan(map[string]string{"x": text}); len(got) == 0 {
			t.Errorf("missed %q", text)
		}
	}
}

// Offsets stay right after non-ASCII text, whose lower case can change
// length.
func TestLocateAfterNonASCII(t *testing.T) {
	pw := join("h7Gq2LmZ9", "xVb4Rt1Nc8K")
	text := "// İstanbul ÅÆØ ẞ\nPASSWORD = \"" + pw + "\"\n"
	spans := Locate(text)
	if len(spans) != 1 || text[spans[0].Start:spans[0].End] != pw {
		t.Fatalf("spans %+v", spans)
	}
}
