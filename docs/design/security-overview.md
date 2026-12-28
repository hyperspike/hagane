# Security overview: vulnerabilities across an org (roadmap, "A security overview across an org")

The org and enterprise security pages (00174) show behaviour findings and freezes. This adds what GitHub's security overview shows: every repo's vulnerability alerts in one place, counted, over time, and filterable.

## What an alert is

Hagane already finds three kinds, each per repo and branch, in two other services:

| Kind | Source | Read with | Who reads it |
|---|---|---|---|
| `dependency` | OSV advisories matching the branch's dependency versions, with how far the code reaches them (`pinned`, `imported`, `reachable`) | `Graph.Advisories` (codeboard, matched when read, ~60 ms a repo) | `repo.findings.read` |
| `code` | SARIF findings of category `security` | `Graph.Findings` | `repo.findings.read` |
| `secret` | gitdb's secret scanning findings that got into the repo | `gitSecrets.SecretFindings` (gitdb, per repo) | `repo.secretalerts.read` |

The overview reads each repo's **default branch**.

## Decisions taken

1. **A copy in Hagane's database, kept by a sweep.** Counting an org live would be a graph read and a gitdb call per repo per page view. Instead `security_alerts` (00356) holds each repo's alerts, and the sweep (`RunVulnerabilities`, every minute, a batch of 20 repos at a time under a lease) reads a repo's sources when it is due:
   - after a push (secrets), a graph build of its default branch (a trigger on `graph_builds`), a SARIF upload to its default branch, or a secret finding closed through the API (`hagane_vuln_dirty`);
   - otherwise every six hours, which picks up the daily advisory import;
   - after a failure, in 15 minutes. A source that fails or has no graph leaves that kind's rows as they were.
   An alert seen again is updated; one no longer listed is `fixed` (only when the source's list was complete: under 500 and not truncated). The overview then is one SQL aggregate, however many repos the org has. No Valkey cache: the table is the cache.
2. **States.** `open`, `fixed`, `dismissed`. Secret scanning's own states map onto them: open and bypassed are open; resolved and revoked are fixed; false_positive and used_in_tests are dismissed; blocked is no alert (it never got in). Dependency and code alerts are open or fixed: dismissing one isn't built.
3. **Severity.** One scale, `critical`, `high`, `medium`, `low`, `unknown`:
   - an advisory's own label (OSV's `MODERATE` is medium); none is unknown. No CVSS score is computed from the vectors;
   - SARIF `error` high, `warning` medium, `note` low;
   - a credential or gitdb token critical, a generic secret high, personal data and export markings medium.
4. **Who sees what.** The database decides (`hagane_vuln_scope`), with the request's own permissions (`hagane_request_repos_perms`, so token permissions and SSO narrowing apply):
   - **org overview** (`x-permission: org.read`, as the org activity feed): a repo's code and dependency alerts for those holding `repo.findings.read` on it, its secrets for `repo.secretalerts.read`. Org owners hold both on every repo already.
   - **`org.vulnerabilities.read`** (new; org owners, scope `org:security`) sees every repo of the org. There is no built-in security manager role: this is the permission a custom org role gives one.
   - **enterprise overview**: only `enterprise.vulnerabilities.read` (new; enterprise owners, scope `enterprise:security`), which sees every repo in the enterprise.
   - Agents are refused (`x-agent: deny`): findings are evidence reviews rely on.
   - The tables have RLS and no policies; only SECURITY DEFINER functions reach them.
5. **The API.** `GET /orgs/{org}/security/vulnerabilities` and `…/summary`, and the same under `/enterprises/{enterprise}`. Filters: `kind`, `severity`, `state` (default `open`, or `all`), `reachable` (dependency alerts only), `min_age_days`, `max_age_days`, `repo` (a name; `org/name` on the enterprise's, which also takes `org`). The list is cursor-paged (`cursor`, `limit`) worst first, then newest first. The summary counts by severity and kind, the reachable ones, the ten repos with the most, the trend, and how fresh the sweep's reads are (`synced_at`, `unread_repos`).
6. **Trends come from the alerts' lifetimes, not a snapshot table.** An alert keeps `first_seen_at` and `closed_at`, and a closed one stays for 400 days, so the number open at the end of any day is a count over the rows. That needs no daily job and respects every filter and permission. What it can't show: days before the sweep first read a repo (an alert is first seen then, except secrets, which carry gitdb's own time), and a gap while a fixed alert was gone before it came back (it is reopened in place).
7. **The sweep never asks for dependency code.** It reads the graph with no caller, so a match whose reachability needs a dependency Hagane hasn't fetched stays at the level it reached, as an anonymous read of the advisories page does; a person's read of that page asks, audited, and the next sweep sees more. Nothing the sweep does is audited: it only reads.
8. **Code scanning is category `security` only.** Correctness and style findings stay on the branch's findings page. A suppressed finding isn't listed, so it reads as fixed.
9. **The page.** The org's Security page (settings) gets a Vulnerabilities tab, the default, for every member; the behaviour findings, people and rules move to a Behaviour tab for `org.security.read` holders. The enterprise's the same, each tab for its permission.

## A seam for repository advisories

Published repository advisories (being built separately) would be a fourth kind, `advisory`, which `security_alerts.kind` already allows. A source is a `VulnSource` (`Kind`, `Alerts(ctx, repo) ([]VulnAlert, complete, err)`), added with `Server.AddVulnSource`; the sweep reads it with the others. Showing them needs `advisory` in the API's `VulnerabilityKind` and the page's kind filter, and a decision on who sees them (published ones are public, so probably anyone who reads the repo, unlike the others).

## Not built

- Dismissing or reopening dependency and code alerts, and assigning them.
- Other branches than the default; alerts on archived repos are kept and shown.
- Notifications or webhooks for new alerts.
- A CVSS score where the advisory gives no label.
- Org export of alerts: they are derived, and come back from their sources.

## Where it lives

- `internal/store/migrations/00356_vulnerability_overview.sql`: the tables and functions.
- `internal/server/vulnerability_sweep.go`: the sweep and its three sources.
- `internal/server/vulnerabilities.go`: the four reads.
- `web/src/components/security/SecurityVulnerabilities.vue`: the tab.
