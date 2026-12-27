package sbom

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// VEX (docs/design/sbom.md): the advisories that match a repo's
// dependencies, with what Hagane's reachability found, as CycloneDX 1.6
// (the BOM with its vulnerabilities) or OpenVEX 0.2.0.
//
// Only a reachable match is said to be exploitable (OpenVEX: affected).
// Every other match is in triage (under investigation): reachability reads
// only the dependency graphs Hagane has fetched, so "nothing reaches it"
// may be a gap in what was read, and a VEX that says not_affected makes
// the tools that read it hide the advisory. Its level and why go in the
// detail.

// Vuln is one advisory matching one version of a dependency.
type Vuln struct {
	// ID is the OSV id; Aliases its CVE and GHSA ids.
	ID      string
	Aliases []string
	Summary string
	// Severity is the advisory database's word (CRITICAL, HIGH, MODERATE,
	// LOW); Scores "CVSS_V3 <vector>" and the like.
	Severity string
	Scores   []string
	URL      string
	// Ecosystem, Name and Version are the dependency's.
	Ecosystem, Name, Version string
	// Fixed is the first fixed version, if known.
	Fixed string
	// Level is pinned, imported or reachable, and Why why it went no
	// further. Uses counts the uses that reach it.
	Level, Why string
	Uses       int
	Pending    bool
	Unparsed   bool
}

// Reachable is the level at which a match is said to be exploitable.
const Reachable = "reachable"

type cdxSource struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

type cdxVuln struct {
	BOMRef     string      `json:"bom-ref"`
	ID         string      `json:"id"`
	Source     cdxSource   `json:"source"`
	References []cdxRef    `json:"references,omitempty"`
	Ratings    []cdxRating `json:"ratings,omitempty"`
	Desc       string      `json:"description,omitempty"`
	Recommend  string      `json:"recommendation,omitempty"`
	Analysis   cdxAnalysis `json:"analysis"`
	Affects    []cdxAffect `json:"affects"`
}

type cdxRef struct {
	ID     string    `json:"id"`
	Source cdxSource `json:"source"`
}

type cdxRating struct {
	Source   *cdxSource `json:"source,omitempty"`
	Severity string     `json:"severity,omitempty"`
	Method   string     `json:"method,omitempty"`
	Vector   string     `json:"vector,omitempty"`
}

type cdxAnalysis struct {
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

type cdxAffect struct {
	Ref string `json:"ref"`
}

// sorted are the doc's vulns in a fixed order: by advisory, then by
// dependency version.
func (d *Doc) sorted() []Vuln {
	vs := slices.Clone(d.Vulns)
	slices.SortFunc(vs, func(a, b Vuln) int {
		return cmp.Or(strings.Compare(a.ID, b.ID), strings.Compare(PURL(a.Ecosystem, a.Name, a.Version), PURL(b.Ecosystem, b.Name, b.Version)))
	})
	return vs
}

// detail says what Hagane found, for a person reading the VEX.
func (v Vuln) detail() string {
	var b strings.Builder
	switch v.Level {
	case Reachable:
		fmt.Fprintf(&b, "Reachable: %d use(s) in the repository's code reach the vulnerable code.", v.Uses)
	case "imported":
		b.WriteString("Imported: the repository's code uses the dependency, and Hagane found no use reaching the vulnerable code.")
	default:
		b.WriteString("Pinned: a lockfile or manifest is at an affected version, and Hagane found no code that uses it.")
	}
	if v.Why != "" {
		b.WriteString(" " + strings.ToUpper(v.Why[:1]) + v.Why[1:] + ".")
	}
	if v.Pending {
		b.WriteString(" Some dependency code is still being fetched; ask again later.")
	}
	if v.Unparsed {
		b.WriteString(" The version could not be compared with the advisory's ranges, so it may not apply.")
	}
	return b.String()
}

// cvss is a score's CycloneDX method and vector.
func cvss(score string) (method, vector string, ok bool) {
	_, vector, _ = strings.Cut(score, " ")
	switch {
	case strings.HasPrefix(vector, "CVSS:4.0/"):
		return "CVSSv4", vector, true
	case strings.HasPrefix(vector, "CVSS:3.1/"):
		return "CVSSv31", vector, true
	case strings.HasPrefix(vector, "CVSS:3.0/"):
		return "CVSSv3", vector, true
	case strings.HasPrefix(score, "CVSS_V2 "):
		return "CVSSv2", vector, true
	}
	return "", "", false
}

// severity is the database's word in CycloneDX's.
func severity(s string) string {
	switch strings.ToUpper(s) {
	case "CRITICAL":
		return "critical"
	case "HIGH":
		return "high"
	case "MODERATE", "MEDIUM":
		return "medium"
	case "LOW":
		return "low"
	}
	return ""
}

func aliasSource(id string) cdxSource {
	switch {
	case strings.HasPrefix(id, "CVE-"):
		return cdxSource{Name: "NVD", URL: "https://nvd.nist.gov/vuln/detail/" + id}
	case strings.HasPrefix(id, "GHSA-"):
		return cdxSource{Name: "GitHub", URL: "https://github.com/advisories/" + id}
	}
	return cdxSource{Name: "OSV", URL: "https://osv.dev/vulnerability/" + id}
}

// CycloneDXVEX is the CycloneDX BOM with the advisories as its
// vulnerabilities, each affecting its dependency version's component.
func CycloneDXVEX(d Doc) ([]byte, error) {
	vulns := []cdxVuln{}
	for _, v := range d.sorted() {
		p := PURL(v.Ecosystem, v.Name, v.Version)
		x := cdxVuln{BOMRef: v.ID + "/" + p, ID: v.ID, Source: cdxSource{Name: "OSV", URL: v.URL}, Desc: v.Summary,
			Analysis: cdxAnalysis{State: "in_triage", Detail: v.detail()}, Affects: []cdxAffect{{Ref: p}}}
		if v.Level == Reachable {
			x.Analysis.State = "exploitable"
		}
		for _, a := range v.Aliases {
			x.References = append(x.References, cdxRef{ID: a, Source: aliasSource(a)})
		}
		if s := severity(v.Severity); s != "" {
			x.Ratings = append(x.Ratings, cdxRating{Source: &cdxSource{Name: "OSV"}, Severity: s})
		}
		for _, s := range v.Scores {
			if m, vec, ok := cvss(s); ok {
				x.Ratings = append(x.Ratings, cdxRating{Method: m, Vector: vec})
			}
		}
		if v.Fixed != "" {
			x.Recommend = "Upgrade " + v.Name + " to " + v.Fixed + " or later."
		}
		vulns = append(vulns, x)
	}
	return cycloneDX(d, "cyclonedx-vex", &vulns)
}

// OpenVEX is the advisories as an OpenVEX 0.2.0 document: one statement
// per advisory and dependency version, about the repo at its commit, with
// the dependency as the subcomponent.
func OpenVEX(d Doc) ([]byte, error) {
	type id struct {
		ID string `json:"@id"`
	}
	type product struct {
		ID   string `json:"@id"`
		Subs []id   `json:"subcomponents"`
	}
	type vuln struct {
		ID      string   `json:"@id,omitempty"`
		Name    string   `json:"name"`
		Desc    string   `json:"description,omitempty"`
		Aliases []string `json:"aliases,omitempty"`
	}
	type statement struct {
		Vuln     vuln      `json:"vulnerability"`
		Products []product `json:"products"`
		Status   string    `json:"status"`
		Notes    string    `json:"status_notes,omitempty"`
		Action   string    `json:"action_statement,omitempty"`
	}
	at := d.Created.UTC().Format(time.RFC3339)
	out := struct {
		Context    string      `json:"@context"`
		ID         string      `json:"@id"`
		Author     string      `json:"author"`
		Timestamp  string      `json:"timestamp"`
		Version    int         `json:"version"`
		Tooling    string      `json:"tooling"`
		Statements []statement `json:"statements"`
	}{Context: "https://openvex.dev/ns/v0.2.0", ID: "urn:uuid:" + d.serial("openvex").String(), Author: "Hagane", Timestamp: at,
		Version: 1, Tooling: "hagane " + d.Tool, Statements: []statement{}}
	self := d.URL + "@" + d.Commit
	for _, v := range d.sorted() {
		s := statement{Vuln: vuln{ID: v.URL, Name: v.ID, Desc: v.Summary, Aliases: v.Aliases},
			Products: []product{{ID: self, Subs: []id{{PURL(v.Ecosystem, v.Name, v.Version)}}}}, Status: "under_investigation", Notes: v.detail()}
		if v.Level == Reachable {
			s.Status, s.Action = "affected", "No fixed version is known."
			if v.Fixed != "" {
				s.Action = "Upgrade " + v.Name + " to " + v.Fixed + " or later."
			}
		}
		out.Statements = append(out.Statements, s)
	}
	return json.MarshalIndent(out, "", "  ")
}
