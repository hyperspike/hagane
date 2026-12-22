package extract

import (
	"regexp"
	"strings"
)

var (
	regoDataRe   = regexp.MustCompile(`^data(?:\.[A-Za-z_][A-Za-z0-9_]*){2,}$`)
	regoAPIRe    = regexp.MustCompile(`^/v1/data((?:/[A-Za-z_][A-Za-z0-9_]*){2,})/?$`)
	cedarActRe   = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_]*::)*Action::"[^"\\]+"$`)
	maxRegoParts = 12
)

// PolicyRefs are the refs a string literal in code makes to a policy: a
// Rego rule by its full path ("data.authz.allow", or the REST API's
// "/v1/data/authz/allow") or a Cedar action by its UID
// (`Action::"view"`). Each is inferred: the string is only a name.
func PolicyRefs(src, s string, line int) []Ref {
	switch {
	case regoDataRe.MatchString(s) || regoAPIRe.MatchString(s):
		if m := regoAPIRe.FindStringSubmatch(s); m != nil {
			s = "data" + strings.ReplaceAll(m[1], "/", ".")
		}
		parts := strings.Split(s, ".")
		if len(parts) > maxRegoParts {
			return nil
		}
		// The rule is some prefix of the path; the rest selects into it.
		var out []Ref
		for j := len(parts); j >= 3; j-- {
			out = append(out, Ref{Src: src, Kind: "references", Line: line, Qualified: strings.Join(parts[:j], "."),
				NodeKind: "rule|function", Inferred: true, Nearest: true})
		}
		return out
	case cedarActRe.MatchString(s):
		return []Ref{{Src: src, Kind: "references", Line: line, Qualified: s, NodeKind: "action", Inferred: true,
			Nearest: true}}
	}
	return nil
}
