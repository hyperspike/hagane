package githubtest

import (
	"time"
)

// Advisory is one of a repo's security advisories. State is triage,
// draft, published or closed.
type Advisory struct {
	GHSA, Summary, Description, State, Severity string
	Author                                      Account
	At                                          time.Time
}

func (s *Server) advisories(x *Repo) []any {
	out := []any{}
	for _, a := range x.Advisories {
		var pub any
		if a.State == "published" {
			pub = a.At.Add(time.Hour)
		}
		out = append(out, map[string]any{"ghsa_id": a.GHSA, "cve_id": nil, "html_url": s.URL + "/" + x.FullName + "/security/advisories/" + a.GHSA,
			"summary": a.Summary, "description": a.Description, "severity": a.Severity, "state": a.State, "author": s.account(a.Author),
			"created_at": a.At, "updated_at": a.At, "published_at": pub, "closed_at": nil, "withdrawn_at": nil,
			"cwes": []any{}, "credits": []any{},
			"vulnerabilities": []any{map[string]any{"package": map[string]any{"ecosystem": "go", "name": "example.com/" + x.FullName},
				"vulnerable_version_range": "< 1.2.0", "patched_versions": "1.2.0"}}})
	}
	return out
}
