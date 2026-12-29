# Compliance frameworks (design, 2026-12-29)

*Proposed 2026-12-29. Dan said on 2026-12-29 that compliance frameworks are wanted ([forge gaps](../research/forge-gaps.md#open-questions)), and answered its questions the same day ([Decided](#decided-dan-2026-12-29)): orgs define frameworks too; templates are reviewed by someone with compliance training before they ship; there is an auditor role. Migrations claimed: 00720–00729.*

An enterprise that must meet SOC 2, ISO 27001, PCI DSS, DORA or its own policy has to show two things to an auditor: that the controls are in place on the repos in scope, and that nothing got around them during the period. Today a Hagane admin can do the first by reading rulesets and settings one by one, and the second by searching the audit log. A compliance framework names the controls once, applies them to a set of repos, keeps checking them, records every break, and hands the auditor a report they can verify.

## What GitLab and GitHub have (read 2026-12-29)

**GitLab** ([compliance frameworks](https://docs.gitlab.com/user/compliance/compliance_frameworks/), [compliance center](https://docs.gitlab.com/user/compliance/compliance_center/)):
- **What a framework is:** a label with a name, a colour and a description, made on a top-level group and put on up to 20 projects each (P). In Ultimate it also has requirements of up to five controls each, from about 80 built-in checks and per-project external controls that report back by HMAC-signed callback.
- **How it's checked:** on a change, and otherwise every 12 hours. A control's status is `pending`, `pass`, `fail` or `not_applicable`.
- **It blocks nothing.** Enforcement is a separate security or pipeline execution policy whose `policy_scope` names the framework. So the same rule is often configured twice: once as the control, once as the policy.
- **Violations** come from audit events, but only for about five controls: approval counts, author and committer approval, and an agent's unprompted delete.
- **Reports:**
  - a status report per project, framework and control;
  - a violations report with statuses and comments;
  - a projects report;
  - a chain-of-custody CSV covering a month of commits, capped at 1,024 commits a project.

  Every export is emailed, capped at 15 MB, and ignores the filters.
- **Templates:** 22, Ultimate, since 19.1. They include SOC 2, ISO 27001:2022, PCI DSS v4.0.1 (13 requirements, 22 controls, 19.7), DORA, NIS 2, NIST 800-53 and NIST SP 800-218. There is no HIPAA template. Frameworks import and export as JSON. There's no REST API for them, only GraphQL.

**GitHub** has no framework object. The nearest is custom properties with org and enterprise rulesets that target repos by property. Evaluate mode and Rule Insights show what a ruleset would have refused. Its "compliance" pages are GitHub's own SOC and ISO reports to download.

## Where Hagane starts

What a framework needs, Hagane mostly has:
- **Rulesets** at the enterprise, org and repo, where the most restrictive wins (00017). They have an evaluate mode whose would-be refusals are audited as `ruleset.evaluated`, and they can target repos by enterprise-owned custom properties (00026).
- **Rules that compliance asks for:**
  - pull requests with approvals and the last-push rule;
  - required status checks and required workflows;
  - signatures, linear history, and no force-push or deletion;
  - push rules;
  - workflow lockfiles (00330) and licence compliance (00348);
  - review tiers;
  - required evidence ([evidence](evidence.md) A4).
- **Named approval rules** (00280, 00471), the **emergency override** with a reason and a time limit (00167), and secret push protection, which is always on, with audited bypasses (00116).
- **An audit log that can be proven:** written in the same transaction, hash-chained, anchored (00018, 00020), streamed, in an Iceberg lake (00521), with `hagane audit verify`.
- **Agent controls:** model allowlists, hidden files, chosen secrets, the trust boundary, and `x-agent` on every operation.
- **State to check:**
  - token policy (00145);
  - private vulnerability reporting (00340);
  - the security overview's alerts (00356);
  - behaviour findings (00159);
  - backup cuts and their RPO (00200);
  - customers' own keys (00530);
  - audit retention (`audit_retention_days`, 00020).
- **Signing:** the attestations key (00331).

## Decisions

1. **A framework is the enforcement, not a label beside it.** Its rule controls are rules, and Hagane enforces them on every repo the framework is applied to. The rule is configured once, so no policy has to repeat what the control says, and the control can't pass while the rule is missing.
2. **The enterprise's and each org's.** Enterprise owners with `enterprise.compliance.write` define frameworks for any repo in the enterprise. An org's owners with `org.compliance.write` define their own, for the org's repos only, as GitLab's top-level groups do; that suits an enterprise whose orgs answer to different regulators.
   - An org's framework adds to the enterprise's, never takes from it. Its rulesets are org rulesets, and every layer still applies, so an org framework can't weaken an enterprise one on the same repo.
   - The enterprise sees every org's frameworks, statuses and violations. An org sees its own and the enterprise's frameworks that apply to its repos, read-only.
   - An enterprise framework can be **required** for an org, so that org can't remove it from any of its repos.
3. **Applied to repos, by the enterprise or by an org's owners.**
   - The enterprise applies its frameworks to repos by name, by custom property or by org. Org owners with `org.compliance.apply` apply the org's frameworks, and the enterprise's frameworks it allows them to, to their own repos.
   - A framework may be **default** for an org or the enterprise, so new and imported repos there get it.
   - A repo can have at most 20 frameworks.
   - Removing a framework from a repo needs the same permission as applying it, plus a passkey (`x-passkey: required`, [passkeys](passkey-admin-approval.md)). It is audited, and the framework's owners are told.
   - A framework can be **locked**, so only whoever defined it, the enterprise or the org, can remove it.
   - Applying shows on the repo's settings and as a badge on its home page. A repo's admins can see which frameworks they're under and can't take the repo out of one.
4. **Requirements, then controls.** A framework has requirements: a name, a description, and an outside reference such as "PCI DSS 6.4.2" or "SOC 2 CC8.1". Each requirement has up to ten controls. A requirement passes when every control that applies passes, and is "not applicable" when none apply.
5. **Five kinds of control:**

   | Kind | What it is | How it's checked |
   |---|---|---|
   | `rule` | A ruleset rule with its parameters, on refs the control names (by default the default branch) | Enforced by the framework's own ruleset (decision 6). Passes while enforced and not bypassed in the window; a bypass is a violation |
   | `setting` | A fact about the repo, its org or the enterprise, from the built-in list below | When its source changes, and hourly |
   | `measure` | A count over the window, against a limit: e.g. critical alerts older than 30 days, or emergency overrides | When its source changes, and hourly |
   | `external` | An outside system's verdict on a repo | A bot reports `pass`, `fail` or `not_applicable` with a link; a verdict expires after a set time (24 h by default) and the control goes back to `pending` |
   | `attestation` | A process control no system can check, such as "access reviewed this quarter" | A member of the framework's attesting team marks it met, with a note and evidence, for a period (90 days by default) |

6. **Each framework has its own ruleset.** The framework's rule controls become one ruleset per target (branches, tags) that the framework owns (`rulesets.framework_id`). It applies to exactly the repos the framework is applied to, and can be changed only through the framework. Every layer of rulesets still applies, so a repo or org ruleset can add to it but never weaken it. This is the rules engine as it is, not a second one beside it.
7. **Trying a framework before enforcing it.** A framework's enforcement is `evaluate` or `active`, and it is passed to its rulesets. In evaluate mode nothing is refused, and every would-be refusal is a violation. That is how an enterprise finds out what PCI DSS would break before it does.
8. **Checked from events, not every 12 hours.**
   - A worker run by the leader follows the outbox (00035) and the audit log, and works out again the controls whose sources changed: a ruleset, a setting, a repo's visibility, an alert, a finding, a backup cut.
   - An hourly sweep catches what time alone changes: expiring verdicts, attestations, age limits.
   - A status records when it changed, why, and the audit entry that caused it.
9. **Violations come from the audit log, for every kind of control.** A violation is an audit entry that breaks a control on a repo in scope:
   - a ruleset bypass;
   - a would-be refusal in evaluate mode;
   - an emergency override;
   - a push-protection bypass;
   - a merge that met a rule only through a bypass;
   - a change that turned a control from pass to fail, which also names who made the change;
   - an agent's action that needed an approval it didn't get.

   Each violation keeps the entry's sequence number and hash, so `hagane audit verify` proves it happened as reported.
   - A violation is `open`, `in_review`, `resolved` or `dismissed`, with notes.
   - Dismissing one needs a reason and a passkey, and is audited.
   - The framework's owning team is told in the inbox, and the event goes to the audit streams.
10. **History is kept for the audit window.** Control statuses, their changes and violations are kept for the enterprise's `audit_retention_days`, or 13 months where that isn't set. This is the window Dan chose for evidence ([evidence](evidence.md) decision 13). A legal hold keeps them past it.
11. **Reports anyone in scope can verify.**
    - **Status:** framework × repo × requirement × control, now or as of any date in the window.
    - **Violations:** filtered by framework, repo, control, status and period.
    - **Chain of custody:** for every change that reached a protected branch of a repo in scope during a period:
      - the commits, with authors, committers and whether their signatures verified;
      - the pull request, its approvals and the head each was given on;
      - its checks, its required evidence, and the provenance of its pushes;
      - who merged it and the merge commit;
      - any push that skipped a pull request, through a bypass.

      There's no one-month or 1,024-commit cap: it's written by a job, in parts, like the org export.

    Each report comes as JSON or CSV, through the API or the SPA, honours its filters, and is never emailed.
12. **The auditor's package.** For a framework and a period, a job writes one archive:
    - the framework as it stood over the period;
    - the status history;
    - the violations;
    - the chain of custody;
    - the audit log's entries for the repos in scope, with the anchors that prove them;
    - optionally, the required evidence's bodies.

    Hagane signs the archive's manifest with the attestations key, and `hags compliance verify` checks it offline: the signature, the hashes, and the audit chain against its anchors. An auditor needs no account. There is also an **auditor** role, for an outside auditor who wants to look for themselves (decided 2026-12-29):
    - enterprise owners grant it, or an org's owners for their org, to a person, for one or more frameworks and a period of at most 90 days, with a passkey;
    - it is read-only: the frameworks' statuses, violations, reports and packages, the audit log of the repos in scope, and those repos' metadata, pull requests and reviews; not code, issues' bodies, secrets or settings;
    - it is listed on the people page with its end date, expires on its own, can be revoked at any time, and every read under it is audited, so the auditor's own work is on the record;
    - an auditor who isn't in the IdP gets a guest account in the enterprise through SCIM or an invitation, and loses it when the role ends.
13. **Templates are starting points, not certification.** Hagane ships templates for SOC 2, ISO 27001:2022, PCI DSS v4.0.1, NIST SP 800-218 (SSDF), DORA and NIS 2, and one of its own, **Agent governance**.
    - Each maps a standard's requirements to the controls Hagane can check, and lists the rest as attestation controls, so the gap is visible rather than hidden.
    - Making a framework from a template copies it, so it can be edited and doesn't change when the template does.
    - Each template says which version of the standard it follows, and that it doesn't make anyone compliant.
    - Someone with compliance training reviews each template before it ships, and signs off on its mapping (decided 2026-12-29). The reviewer is someone at Hyperspike or on a design partner's compliance team, not an outside firm. A template that hasn't been reviewed doesn't ship, and each records who reviewed it and when.
    - Templates cite clauses by number and summarise them in Hagane's own words. They never quote a standard's text, which its publisher owns.
14. **JSON in and out.** A framework exports as JSON (GitLab's shape where they share one: `name`, `description`, `color`, `requirements[].controls[]`), imports the same way, and goes into the org export. An import that names a control Hagane doesn't have is refused with a list of those controls, never half-applied.
15. **Agents:**
    - Defining, applying, removing, attesting and dismissing are all `x-agent: deny`. An agent can't vouch for compliance.
    - Reading statuses and violations is `x-agent: allow` with `x-agent-taint: none`, so a reviewer agent can say "this pull request would break PCI DSS 6.4.2" in its review.
    - External verdicts come from bots, not agents.
16. **REST and MCP, as everything else.** There is no GraphQL: GitLab has only GraphQL for this.

## The built-in controls

`setting` and `measure` controls Hagane checks itself, with GitLab's nearest control where there is one.

| Control | Level | GitLab's nearest |
|---|---|---|
| `repo_visibility_not_public`, `repo_visibility_not_internal` | repo | `project_visibility_not_public`, `_internal` |
| `codeowners_present` (parses, and names only people and teams that exist) | repo | "CODEOWNERS file exists" (doesn't check syntax) |
| `private_vulnerability_reporting_enabled` | repo | – |
| `review_tier_rule_present` | repo | – |
| `no_open_critical_alerts_older_than` (days, from the security overview) | repo | `vulnerabilities_slo_days_over_threshold` |
| `no_unresolved_critical_findings` (behaviour signals) | org | – |
| `token_max_lifetime_at_most` (days) | org, enterprise | – |
| `token_approval_required` | org | – |
| `agent_models_allowlisted` | org | `mcp_server_catalog_approved` (closest) |
| `agent_secrets_none_or_listed` | org | – |
| `agent_hidden_files_set` (when the repo has a property saying it holds secrets) | repo | – |
| `sso_required` (always true: Hagane signs people in only through the IdP) | enterprise | `auth_sso_enabled` |
| `audit_streaming_healthy` (a stream delivering, no gap over an hour) | enterprise | `duo_agentic_flow_audit_events_streaming` (for agents only) |
| `audit_anchored` (anchors current, chain verifies) | enterprise | – |
| `audit_retention_at_least`, `evidence_retention_at_least` (days, months) | enterprise | – |
| `backup_rpo_at_most` (seconds, from the backup cuts) | enterprise | – |
| `customer_keys_in_use` | enterprise | – |
| `emergency_overrides_at_most`, `push_protection_bypasses_at_most`, `ruleset_bypasses_at_most` (in the window) | repo | – |
| `members_more_than_admins`, `at_least_two_admins` | repo, org | `more_members_than_admins`, `ensure_2_admins_per_repo` |
| `inactive_members_at_most` (days since last seen) | org | `review_and_remove_inactive_users` |

The `rule` controls are the rule types themselves (`pull_request` with `required_approving_review_count`, `require_code_owner_review`, `require_last_push_approval` and so on; `required_status_checks`, `required_workflows`, `required_signatures`, `required_linear_history`, `non_fast_forward`, `deletion`, `agents`, `workflow_lockfile`, `licence_compliance`, `required_evidence`, and the push rules), so any rule that exists can be a control, and new rules become controls with no work here.

## API

| Operations | Paths | Permission |
|---|---|---|
| list, create, get, update, delete frameworks; export and import | `/enterprises/{e}/compliance/frameworks[/{id}]`, `/orgs/{org}/compliance/frameworks[/{id}]`, `…/export`, `…/import` | `enterprise.compliance.write` or `org.compliance.write`; reads `enterprise.compliance.read` or `org.compliance.read` |
| auditors: grant, list, revoke | `/enterprises/{e}/compliance/auditors[/{id}]`, `/orgs/{org}/compliance/auditors[/{id}]` | `enterprise.compliance.write` or `org.compliance.write`; granting needs a passkey |
| templates | `/compliance/templates[/{id}]` | signed in |
| apply and remove, by repo, property or org; set defaults | `/enterprises/{e}/compliance/frameworks/{id}/repos`, `/orgs/{org}/compliance/frameworks/{id}/repos` | `enterprise.compliance.write`, or `org.compliance.apply` for the org's repos; removing needs a passkey |
| a repo's frameworks and statuses | `/repos/{owner}/{repo}/compliance` | `repo.metadata.read` |
| statuses, as of a date | `/enterprises/{e}/compliance/status`, `/orgs/{org}/compliance/status` | `enterprise.compliance.read`, `org.compliance.read` |
| violations; update one's status | `…/compliance/violations[/{id}]` | read as above; update `enterprise.compliance.write` or `org.compliance.triage`; dismissing needs a passkey |
| external verdicts | `PUT /repos/{owner}/{repo}/compliance/controls/{control}/verdict` | the control's named bots only |
| attestations | `POST …/compliance/controls/{control}/attestations` | the control's attesting team |
| reports and packages | `POST …/compliance/reports` (`status`, `violations`, `custody`, `package`), then `GET …/reports/{id}` | read as above |

There are new permissions in the catalogue: `enterprise.compliance.read`, `enterprise.compliance.write`, `org.compliance.read`, `org.compliance.write`, `org.compliance.apply` and `org.compliance.triage`, and a built-in `auditor` role made of the reads decision 12 lists. Enterprise owners get them all, and org owners get the org ones. An external verdict needs no HMAC scheme: a bot's token is the credential, and only the bots the control names are listened to.

## Tables (00720)

- `compliance_frameworks`: enterprise, org (null for the enterprise's), required for orgs, name, description, colour, enforcement, locked, template and its version, attesting team, owning team, timestamps, soft delete.
- `compliance_requirements`: framework, position, name, description, reference.
- `compliance_controls`: requirement, kind, `control` (the rule type or built-in id), `params` (jsonb), refs, external bots and expiry, attestation period.
- `compliance_applications`: framework, repo, how it was applied (by repo, property, org or default), by whom and when. A view gives each repo its frameworks.
- `compliance_defaults`: framework and the org or enterprise it is default for.
- `compliance_status`: framework, repo, control, status, since, reason, the audit seq behind it.
- `compliance_status_history`: append-only, kept for the window.
- `compliance_violations`: framework, repo, control, audit seq and hash, status, notes, who triaged.
- `compliance_verdicts` and `compliance_attestations`.
- `compliance_auditors`: the person, the enterprise or org, the frameworks, the period, who granted it, revoked.
- `rulesets.framework_id`.

## Slices

| Slice | What | Migration |
|---|---|---|
| **F1** | Frameworks, requirements and controls; applying and defaults; the framework's own rulesets in evaluate or active mode; `setting` and `measure` controls with the event-driven worker; statuses and their history; the API, permissions, audit; JSON in and out; the org export | 00720 |
| **F2** | Violations from the audit log, with triage; `external` and `attestation` controls; inbox notices, audit-stream events and webhooks | 00721 |
| **F3** | The SPA: Enterprise settings › Compliance (frameworks, templates, applying) and the compliance centre (status, violations, repos, reports); the repo's badge and settings | 00722 |
| **F4** | Reports: status as of a date, violations, chain of custody; the signed auditor's package and `hags compliance verify`; the auditor role, with its audited reads and guest accounts | 00723 |
| **F5** | The templates: SOC 2, ISO 27001:2022, PCI DSS v4.0.1, NIST SP 800-218, DORA, NIS 2, and Agent governance; each ships only after a compliance reviewer signs off | – |

F1 needs nothing new. Using `required_evidence` as a control needs [evidence](evidence.md) A4, which is built (00653); the reviewer agent's findings are `Agent review`.

## Not doing

- **Pipeline execution policies** that inject jobs into every repo's CI: required workflows (00067) already run pinned workflows from another repo on every push and pull request, and they are a `rule` control.
- **Scanners:** Hagane has none. A framework that needs SAST uses `required_workflows` to run one and `required_status_checks` to need it to pass, or an `external` control for a scanner Hagane doesn't run.
- **Certifying anything.** A template is a mapping, and Hagane says so.

## Decided (Dan, 2026-12-29)

1. **Orgs define frameworks too**, for their own repos, adding to the enterprise's and never weakening them (decision 2).
2. **Templates are reviewed** by someone with compliance training before they ship, and cite clause numbers in Hagane's own words, never the standard's text (decision 13). The reviewer is someone at Hyperspike or on a design partner's compliance team.
3. **There is an auditor role**: time-limited, read-only, every read audited (decision 12).

## Open questions

None. The last one, who reviews the templates, was answered 2026-12-29: Hyperspike or a design partner.
