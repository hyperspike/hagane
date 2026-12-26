package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
)

// A repository's security advisories (docs/design/importers.md §7). Those
// not yet published (private vulnerability reports in triage, drafts, and
// closed ones) are seen only by the repo's admins and security managers,
// and the App's repository_advisories permission; they come as
// confidential issues. Published ones are public there, and come as
// public issues. GitHub gives no comments of theirs.

// AdvisoryPrefix starts an advisory's id as an issue.
const AdvisoryPrefix = "ghsa:"

type advisory struct {
	GHSA        string     `json:"ghsa_id"`
	CVE         *string    `json:"cve_id"`
	URL         string     `json:"html_url"`
	Summary     string     `json:"summary"`
	Description string     `json:"description"`
	Severity    *string    `json:"severity"`
	State       string     `json:"state"` // triage, draft, published, closed
	Author      *account   `json:"author"`
	Created     time.Time  `json:"created_at"`
	Updated     time.Time  `json:"updated_at"`
	Published   *time.Time `json:"published_at"`
	Closed      *time.Time `json:"closed_at"`
	Withdrawn   *time.Time `json:"withdrawn_at"`
	CWEs        []struct {
		ID   string `json:"cwe_id"`
		Name string `json:"name"`
	} `json:"cwes"`
	Vulnerabilities []struct {
		Package struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
		Vulnerable string `json:"vulnerable_version_range"`
		Patched    string `json:"patched_versions"`
	} `json:"vulnerabilities"`
	Credits []struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"credits"`
}

// Confidential says whether only some may read it there.
func (a advisory) confidential() bool { return a.State != "published" }

func (a advisory) neutral() importer.Issue {
	i := importer.Issue{ID: AdvisoryPrefix + a.GHSA, Confidential: a.confidential(), Title: a.GHSA + ": " + a.Summary,
		Body: a.body(), Created: a.Created, Updated: a.Updated, Labels: []string{}, Assignees: []Account{}}
	if a.Author != nil {
		i.Author = a.Author.neutral()
	}
	switch {
	case a.State == "published":
		i.Closed, i.Reason, i.ClosedAt = true, "completed", a.Published
	case a.State == "closed":
		i.Closed, i.Reason, i.ClosedAt = true, "not_planned", a.Closed
	}
	return i
}

// body is the description, with what GitHub keeps beside it below.
func (a advisory) body() string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(a.Description))
	b.WriteString("\n\n---\n\n")
	kind := map[string]string{"triage": "A private vulnerability report, in triage", "draft": "A draft security advisory",
		"published": "A published security advisory", "closed": "A security advisory closed without being published"}[a.State]
	if kind == "" {
		kind = "A security advisory"
	}
	fmt.Fprintf(&b, "%s on GitHub: [%s](%s).", kind, a.GHSA, a.URL)
	if a.Withdrawn != nil {
		fmt.Fprintf(&b, " Withdrawn %s.", a.Withdrawn.Format(time.DateOnly))
	}
	b.WriteString("\n")
	if a.Severity != nil && *a.Severity != "" {
		fmt.Fprintf(&b, "\n- **Severity:** %s", *a.Severity)
	}
	if a.CVE != nil && *a.CVE != "" {
		fmt.Fprintf(&b, "\n- **CVE:** %s", *a.CVE)
	}
	for _, w := range a.CWEs {
		fmt.Fprintf(&b, "\n- **%s:** %s", w.ID, w.Name)
	}
	for _, v := range a.Vulnerabilities {
		fmt.Fprintf(&b, "\n- **%s %s:** affected %s", v.Package.Ecosystem, v.Package.Name, orNone(v.Vulnerable))
		if v.Patched != "" {
			fmt.Fprintf(&b, ", patched in %s", v.Patched)
		}
	}
	for _, c := range a.Credits {
		fmt.Fprintf(&b, "\n- **Credit:** @%s (%s)", c.Login, strings.ReplaceAll(c.Type, "_", " "))
	}
	return strings.TrimRight(b.String(), "\n")
}

func orNone(s string) string {
	if s == "" {
		return "(not said)"
	}
	return s
}

// Advisories lists a repo's security advisories, as issues with no number.
// Without the permission to read them, there are none, and readable is
// false.
func (c *Client) Advisories(ctx context.Context, owner, name string) (is []importer.Issue, readable bool, err error) {
	as, err := all[advisory](ctx, c, repoPath(owner, name)+"/security-advisories?per_page=100&sort=created&direction=asc", 5000)
	if s := Status(err); s == http.StatusForbidden || s == http.StatusNotFound {
		return nil, false, nil
	}
	out, err := neutral(as, err)
	return out, true, err
}
