package extract

import (
	"regexp"
	"strings"
)

// Client requests, shared by the language extractors: each builds a URL
// as written, with "*" for every computed part, and RequestPath turns it
// into the path a Ref.Route carries.

var baseURLName = regexp.MustCompile(`(?i)(?:^|[.\s])(?:app[_]?sub[_]?url|base[_]?(?:url|path|uri)?|api[_]?(?:url|base|root|prefix)?|origin|host|root[_]?url|url[_]?prefix|prefix)$`)

// IsBaseURL reports whether an expression's text names a base URL
// (appSubUrl, baseURL, API_BASE, settings.API_URL, origin, prefix) rather
// than path segments. A leading one is dropped from a request URL.
func IsBaseURL(expr string) bool { return baseURLName.MatchString(strings.TrimSpace(expr)) }

// RequestPath normalises a request URL written with "*" for computed
// parts, or returns "" when it is not a usable path.
//
//   - A scheme and host, the query and the fragment are dropped.
//   - A computed start (`${repoLink}/issues`) becomes "**", which matches
//     any number of leading route segments. The caller drops a leading
//     base URL first (IsBaseURL).
//   - A segment partly computed ("v*.json"), and an OpenAPI path
//     parameter ("{id}", as openapi-fetch writes paths), is "*".
//   - A request with no literal segment could be anything, so it is "".
func RequestPath(s string) string {
	literalRoot := s == "/"
	if i := strings.Index(s, "://"); i >= 0 {
		rest := s[i+3:]
		j := strings.IndexByte(rest, '/')
		if j < 0 {
			return ""
		}
		s = rest[j:]
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if strings.HasPrefix(s, "*") {
		rest := strings.TrimLeft(s, "*")
		if !strings.HasPrefix(rest, "/") || rest == "/" {
			return ""
		}
		s = "**" + rest
	}
	if !strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "**/") {
		return ""
	}
	segs := strings.Split(s, "/")
	literal := false
	for i, seg := range segs {
		switch {
		case i == 0 && seg == "**", seg == "":
		case strings.Contains(seg, "*"), strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}"):
			segs[i] = "*"
		default:
			literal = true
		}
	}
	if !literal && !literalRoot {
		return ""
	}
	return strings.Join(segs, "/")
}
