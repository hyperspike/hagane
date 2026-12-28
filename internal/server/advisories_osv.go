package server

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// An advisory as an OSV record (https://ossf.github.io/osv-schema/), the
// format the code graph's advisories are read from (internal/codeboard/
// advisory), so that any OSV scanner reads a published one.

// osvEcosystems are OSV's names for GitHub's; other has none.
var osvEcosystems = map[api.AdvisoryEcosystem]string{
	api.EcosystemActions: "GitHub Actions", api.EcosystemComposer: "Packagist", api.EcosystemErlang: "Hex", api.EcosystemGo: "Go",
	api.EcosystemMaven: "Maven", api.EcosystemNpm: "npm", api.EcosystemNuget: "NuGet", api.EcosystemPip: "PyPI", api.EcosystemPub: "Pub",
	api.EcosystemRubygems: "RubyGems", api.EcosystemRust: "crates.io", api.EcosystemSwift: "SwiftURL",
}

// versionRange reads a vulnerable_version_range: "= v", or an optional
// ">= v" with an optional "< v" or "<= v", comma-separated; "" is every
// version. It gives OSV's events, or the one version an "=" names.
func versionRange(r string) (events []map[string]string, exact string, err error) {
	bad := errors.New(`A version range is "= 1.2.0", or ">= 1.0.0", "< 1.2.3" or "<= 1.2.2", or a lower and an upper bound separated by a comma.`)
	var lower, upper, upperOp string
	if strings.TrimSpace(r) != "" {
		for _, part := range strings.Split(r, ",") {
			part = strings.TrimSpace(part)
			op := ""
			for _, o := range []string{">=", "<=", "<", "="} {
				if strings.HasPrefix(part, o) {
					op = o
					break
				}
			}
			v := strings.TrimSpace(strings.TrimPrefix(part, op))
			if op == "" || v == "" || strings.ContainsAny(v, " \t<>=,") || len(v) > 100 {
				return nil, "", bad
			}
			switch op {
			case "=":
				if exact != "" || lower != "" || upper != "" {
					return nil, "", bad
				}
				exact = v
			case ">=":
				if lower != "" || exact != "" {
					return nil, "", bad
				}
				lower = v
			default:
				if upper != "" || exact != "" {
					return nil, "", bad
				}
				upper, upperOp = v, op
			}
		}
	}
	if exact != "" {
		return nil, exact, nil
	}
	if lower == "" {
		lower = "0"
	}
	events = []map[string]string{{"introduced": lower}}
	switch upperOp {
	case "<":
		events = append(events, map[string]string{"fixed": upper})
	case "<=":
		events = append(events, map[string]string{"last_affected": upper})
	}
	return events, "", nil
}

// osvSeverity is GHSA's word for a severity, as OSV's database_specific
// has it.
var osvSeverity = map[string]string{"critical": "CRITICAL", "high": "HIGH", "medium": "MODERATE", "low": "LOW"}

func osvTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// osvRecord is a as an OSV 1.6 record; url is its page.
func osvRecord(a db.SecurityAdvisory, url string) (map[string]any, error) {
	var vs []api.AdvisoryVulnerability
	if err := json.Unmarshal(a.Vulnerabilities, &vs); err != nil {
		return nil, err
	}
	affected := []map[string]any{}
	for _, v := range vs {
		eco, ok := osvEcosystems[v.Package.Ecosystem]
		if !ok {
			continue
		}
		events, exact, err := versionRange(v.VulnerableVersionRange)
		if err != nil {
			return nil, err
		}
		af := map[string]any{"package": map[string]string{"ecosystem": eco, "name": v.Package.Name}}
		if exact != "" {
			af["versions"] = []string{exact}
		} else {
			af["ranges"] = []map[string]any{{"type": "ECOSYSTEM", "events": events}}
		}
		if len(v.VulnerableFunctions) > 0 {
			af["ecosystem_specific"] = map[string]any{"vulnerable_functions": v.VulnerableFunctions}
		}
		affected = append(affected, af)
	}
	rec := map[string]any{
		"schema_version": "1.6.0",
		"id":             a.GhsaID,
		"modified":       osvTime(a.UpdatedAt),
		"summary":        a.Summary,
		"details":        a.Description,
		"affected":       affected,
		"references":     []map[string]string{{"type": "ADVISORY", "url": url}},
	}
	if a.PublishedAt != nil {
		rec["published"] = osvTime(*a.PublishedAt)
	}
	if a.State == "closed" {
		// Withdrawn: what a closed one is to a scanner that saw it.
		rec["withdrawn"] = osvTime(*a.ClosedAt)
	}
	if a.CvssVector != nil {
		typ := "CVSS_V3"
		rec["severity"] = []map[string]string{{"type": typ, "score": *a.CvssVector}}
	}
	spec := map[string]any{"cwe_ids": a.CweIds}
	if a.Severity != nil {
		spec["severity"] = osvSeverity[*a.Severity]
	}
	rec["database_specific"] = spec
	return rec, nil
}
