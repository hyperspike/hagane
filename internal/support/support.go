// Package support writes a support bundle (docs/design/shipping.md, §4):
// a .tar.gz of what a support engineer needs to see why a cell misbehaves,
// with secrets, and by default names, taken out. It sends nothing
// anywhere: the customer reads it and decides what to share.
package support

import (
	"archive/tar"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Bundle collects files, each redacted, then writes them with a manifest.
type Bundle struct {
	r     *Redactor
	files []file
}

type file struct {
	name, what string
	body       []byte
}

// New is an empty bundle redacting with r.
func New(r *Redactor) *Bundle { return &Bundle{r: r} }

// Add adds a text file, redacted; what says what it holds, for the manifest.
func (b *Bundle) Add(name, what, text string) {
	b.files = append(b.files, file{name, what, []byte(b.r.Redact(text))})
}

// AddJSON adds v as indented JSON, redacted.
func (b *Bundle) AddJSON(name, what string, v any) {
	j, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		j = []byte(fmt.Sprintf(`{"error": %q}`, err.Error()))
	}
	b.Add(name, what, string(j)+"\n")
}

// Write writes the bundle as a .tar.gz, under a folder named for at,
// with MANIFEST.txt first.
func (b *Bundle) Write(w io.Writer, at time.Time) error {
	dir := "hagane-support-" + at.UTC().Format("20060102T150405Z") + "/"
	var m strings.Builder
	fmt.Fprintf(&m, "Hagane support bundle, made %s.\n\n", at.UTC().Format(time.RFC3339))
	m.WriteString("Nothing in it was sent anywhere. Read it before you share it.\n")
	m.WriteString("It holds no issue, comment, file, commit message or audit entry.\n\n")
	for _, f := range b.files {
		fmt.Fprintf(&m, "%-24s %9d bytes  %s\n", f.name, len(f.body), f.what)
	}
	m.WriteString("\nRedacted:\n")
	m.WriteString(b.r.Report())
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	put := func(name string, body []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: dir + name, Mode: 0o644, Size: int64(len(body)), ModTime: at}); err != nil {
			return err
		}
		_, err := tw.Write(body)
		return err
	}
	if err := put("MANIFEST.txt", []byte(m.String())); err != nil {
		return err
	}
	for _, f := range b.files {
		if err := put(f.name, f.body); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// Redactor takes secrets, and unless asked to keep them, names, out of
// text, and counts what it took (decision 18).
type Redactor struct {
	names map[string]bool // logins and repo names to hide; nil keeps names
	salt  []byte
	count map[string]int
}

// NewRedactor redacts secrets, and the names given (logins, org and repo
// names) unless names is nil. Each name becomes name-<hash>, the same
// within one bundle and different in the next.
func NewRedactor(names []string) *Redactor {
	r := &Redactor{count: map[string]int{}, salt: make([]byte, 16)}
	_, _ = rand.Read(r.salt)
	if names != nil {
		r.names = map[string]bool{}
		for _, n := range names {
			// Short names are ordinary words too often to hide safely.
			if len(n) >= 4 {
				r.names[strings.ToLower(n)] = true
			}
		}
	}
	return r
}

var secrets = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"PEM blocks", regexp.MustCompile(`-----BEGIN [A-Z ]+-----[\s\S]*?-----END [A-Z ]+-----`)},
	{"Hagane tokens", regexp.MustCompile(`\bhag(?:ane)?_[a-z]{2,8}_[A-Za-z0-9_-]{16,}`)},
	{"JWTs", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)},
	{"bearer credentials", regexp.MustCompile(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{12,}`)},
	{"AWS keys", regexp.MustCompile(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`)},
	{"passwords in URLs", regexp.MustCompile(`([a-z][a-z0-9+.-]*://[^/\s:@]*):[^/\s@]+@`)},
	{"secret assignments", regexp.MustCompile(`(?i)\b([a-z0-9_]*(?:password|passwd|secret|token|api_key|apikey)[a-z0-9_]*)(["']?\s*[:=]\s*["']?)[^\s"',}&(][^\s"',}&]{3,}`)},
}

var word = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9._-]*`)

// Redact is text with its secrets and names replaced.
func (r *Redactor) Redact(text string) string {
	for _, s := range secrets {
		text = s.re.ReplaceAllStringFunc(text, func(m string) string {
			r.count[s.kind]++
			switch s.kind {
			case "passwords in URLs":
				return s.re.ReplaceAllString(m, "$1:REDACTED@")
			case "bearer credentials":
				return s.re.ReplaceAllString(m, "$1 REDACTED")
			case "secret assignments":
				return s.re.ReplaceAllString(m, "${1}${2}REDACTED")
			}
			return "REDACTED"
		})
	}
	if r.names == nil {
		return text
	}
	return word.ReplaceAllStringFunc(text, func(w string) string {
		if !r.names[strings.ToLower(w)] {
			return w
		}
		r.count["names"]++
		return r.Name(w)
	})
}

// Name is how name appears in this bundle.
func (r *Redactor) Name(name string) string {
	h := sha256.Sum256(append(append([]byte{}, r.salt...), strings.ToLower(name)...))
	return "name-" + hex.EncodeToString(h[:4])
}

// Report lists what was redacted, for the manifest.
func (r *Redactor) Report() string {
	var b strings.Builder
	for _, s := range secrets {
		fmt.Fprintf(&b, "  %-20s %d\n", s.kind, r.count[s.kind])
	}
	if r.names == nil {
		b.WriteString("  names                kept (--names)\n")
	} else {
		fmt.Fprintf(&b, "  %-20s %d (logins, org and repo names, as name-<hash>, the same throughout this bundle)\n", "names", r.count["names"])
	}
	return b.String()
}

// safeVars are the settings whose values can't be secret: shown as they
// are. Everything else shows only that it is set, but URLs, which show
// without their userinfo, query or fragment (decision 17).
var safeSuffixes = []string{"_INTERVAL", "_TIMEOUT", "_DAYS", "_AFTER", "_LISTEN", "_ADDR", "_QUOTA", "_MAX_OBJECT", "_PATH_STYLE",
	"_INSECURE", "_DIRECT", "_REPLICAS", "_SHARDS", "_BUILDERS", "_NODE", "_FETCH", "_ADVISORIES", "_ANALYSIS", "_TRACE_WORKERS",
	"_AIRGAPPED", "_READ_ONLY", "_RATE_LIMITS", "_AUTH_CACHE", "_SIGNALS", "_MODEL", "_GRACE", "_WINDOW"}

var secretWords = []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD", "DSN", "CREDENTIAL", "PRIVATE"}

// Config is the HAGANE_ settings of environ, one per line, sorted.
func Config(environ []string) string {
	var lines []string
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(k, "HAGANE_") {
			continue
		}
		lines = append(lines, k+"="+configValue(k, v))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n") + "\n"
}

func configValue(k, v string) string {
	if v == "" {
		return "(empty)"
	}
	for _, w := range secretWords {
		if strings.Contains(k, w) {
			return "(set)"
		}
	}
	if strings.HasSuffix(k, "_URL") || strings.HasSuffix(k, "_URLS") {
		var out []string
		for _, one := range strings.Split(v, ",") {
			u, err := url.Parse(strings.TrimSpace(one))
			if err != nil || u.Scheme == "" {
				out = append(out, "(set)")
				continue
			}
			u.User, u.RawQuery, u.Fragment, u.ForceQuery = nil, "", "", false
			if strings.HasPrefix(u.Scheme, "postgres") {
				u.Path = "/" + strings.TrimPrefix(u.Path, "/") // the database name is fine; the rest went with User
			}
			out = append(out, u.String())
		}
		return strings.Join(out, ",")
	}
	for _, s := range safeSuffixes {
		if strings.HasSuffix(k, s) {
			return v
		}
	}
	return "(set)"
}
