# Gitea, Forgejo, GitLab and GitHub: feature gaps (2026-12-24, brought up to date 2026-12-25)

This compares Hagane with four forges in both directions: what they lack that Hagane can win on, and what they have that Hagane lacks. It replaces the Gitea and Forgejo comparison of 2026-12-22.

What is left to build, and in what order, is in the [roadmap](../roadmap.md).

**Compared:**
- Gitea 28.5.0, plus what has merged for the unreleased 29.0.0;
- Forgejo 17.0.4;
- GitLab 19.7 (2026-12-17), self-managed, every tier;
- GitHub.com as of December 2026, and GitHub Enterprise Server 3.23 (2026-12-15);
- Hagane `main` at 95a1a3ed (migrations up to 00127), with what has closed since marked up to c713a48c (00186).

**Method:**
- **Hagane:** the spec, migrations, server and SPA were read for each feature. The code was not run.
- **GitLab and GitHub:** 2026 release posts, changelogs and docs. Links are given for what changed in 2026.
- **Gitea and Forgejo:** carried over from the comparison of 2026-12-22 and their docs. Not checked again.

**How far to trust it:**
- A ✓ for GitLab or GitHub often means a paid tier. GitLab's tier is shown as P (Premium) or U (Ultimate) where it matters; on GitHub, security features mostly need GitHub Advanced Security.
- "pre" means preview or beta.
- "–" means not found, not known to be absent.
- Cells for features that didn't change in 2026 come from general knowledge of those products. Check them before quoting one to a customer.

**Key:** ✓ has it · ◐ partly · – not found.

## Main points

1. **GitHub caught up on two of the stories Hagane led with.**
   - Stacked pull requests [went GA on 2026-10-06](https://github.blog/changelog/2026-10-06-stacked-pull-requests-generally-available) on every plan, and a stack lands through the merge queue as one group.
   - [Agentic workflows went GA on 2026-10-28](https://github.blog/changelog/2026-10-28-github-agentic-workflows-generally-available/).
   - With merge trains in GitLab and a merge queue in Gitea 29, none of these sets Hagane apart any more.
2. **Planning was the biggest daily-use gap, and most of it is now closed.**
   - GitHub has sub-issues, dependencies, issue types, [issue fields (GA 2026-07-02)](https://github.blog/changelog/2026-07-02-issue-fields-are-now-generally-available) and Projects.
   - GitLab has [work items](https://docs.gitlab.com/user/work_items/) with custom types, fields and statuses (P).
   - Gitea and Forgejo have boards, dependencies and time tracking.
   - Hagane had labels, milestones and templates only. Since then it has sub-issues, blocks and related issues (00140), issue types and custom fields (00141), and projects with table, board and roadmap views, linked to repos (00156, 00173). Time tracking and iterations as a planning cadence are still missing.
3. **Both large forges sell agent governance, which is Hagane's idea.**
   - GitHub has had [allow, approve or block per agent operation](https://github.blog/changelog/2026-09-09-enterprise-managed-permissions-for-github-copilot-agent-operations) since 2026-09.
   - GitLab has [allow, ask or deny per MCP tool](https://docs.gitlab.com/releases/19/gitlab-19-6-released/) (19.6, beta), and audits MCP calls.
   - Hagane declares `x-agent` on every operation in the spec, and agents act with the intersection of their own grants and their human's. That is still the strongest version. Both rivals also run agents, through GitHub's cloud agent and GitLab's Duo flows; Hagane now has agent tasks too (00152–00162): an issue, a run on Actions, a branch and a pull request as one resource, with enforced budgets.
4. **Security scanning is a paid tier everywhere.** GitLab puts it in Ultimate and GitHub in Advanced Security.
   - Hagane has push protection, OSV advisories with reachability, and SARIF upload.
   - It now exports SBOMs (CycloneDX and SPDX), but has no scanners of its own, no licence compliance and no private vulnerability reports.
5. **The cheap gaps noticed in a first hour of use are closed.**
   - Templates (00133), stars (00134), CSV tables, language statistics, maths, Mermaid, live logs and a metrics endpoint (00132) were added since.
   - Follows, notebooks and contributor graphs are still missing.

## What they lack

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Audit log written in the same transaction, hash-chained and anchored | ◐ v28: off by default, written after the commit | – | ◐ streams (U), not chained | ◐ streams, not chained | ✓ (00018, 00020, 00023) |
| Per-operation agent policy in the API's own spec | – | – | pre: per MCP tool (19.6) | ◐ enterprise agent controls | ✓ `x-agent` on every operation |
| Agents act with their human's grants intersected | – | – | – | – | ✓ (00019) |
| Review tiers from the code graph | – | – | – | – | ✓ |
| Enterprise, org and repo rulesets, most restrictive wins | Paid edition | – | ◐ group protections (P), policies (U) | ✓ (Enterprise) | ✓ (00017) |
| Confidential issues | Request, 188 👍 | Request | ✓ | – (private vulnerability reports only) | ✓ (00104) |
| Secret scanning with push protection | – | Request | ✓ (U) | ✓ (Advanced Security) | ✓ (00116) |
| SCIM | – | Open PR | ✓ (P) | ✓ (Enterprise) | ✓ (00009) |
| Advisories that say whether vulnerable code is reachable | – | – | not checked | ◐ Dependabot, [2026-10-28](https://blog.github.com/news-insights/company-news/github-universe-2026-evolving-every-layer-of-the-stack/) | ✓ (code graph) |
| Tools made for Gitea work unchanged | ✓ | ✓ | – | – | ✓ (00123) |
| Behaviour signals: findings from how credentials are used, freezing one, custom rules and Sigma, works-council mode | – | – | – | – | ✓ (00151, 00159, 00174, 00182) |
| An agent that read untrusted content and private data can't write it elsewhere without its human's approval | – | – | – | – | ✓ (00183), marked per operation by `x-agent-taint` |
| Chat on issues and pull requests, with agents taking part | – | – | ◐ Duo Chat, not between people | ◐ Copilot Chat, not between people | ◐ threads on work, channels and direct messages (00169, 00184, 00185); agents join with CH5 |

**No longer leads:**
- Merge queue: Gitea 29, GitLab merge trains (P) and GitHub all have one.
- Stacked pull requests: GitHub GA, and GitLab's are CLI-first and an experiment.
- Conflict resolution in the browser: GitLab and GitHub have it.
- Nested teams: GitHub has them, and GitLab has subgroups.

## What Hagane lacks

### Repositories and code

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Repo templates | ✓ | ✓ | ✓ | ✓ | ✓ files of the default branch, no history (00133) |
| Stars, follows | ✓ | ✓ | ✓ | ✓ | ◐ stars (00134); no follows |
| Mermaid and maths in Markdown | ✓ | ✓ | ✓ | ✓ | ✓ maths as MathML from the server; Mermaid in a sandboxed frame |
| CSV and notebook rendering | ✓ | ✓ | ✓ | ✓ | ◐ CSV and TSV; no notebooks |
| Language stats, contributor and commit graphs | ✓ | ✓ | ✓ | ✓ | ◐ language stats; no graphs |
| Pull mirrors | ✓ | ✓ | ✓ (P) | – | – (imports fetch through gitdb) |
| Push mirrors | ✓ | ✓ | ✓ | – | – |
| Wiki | ✓ | ✓ | ✓ (group wikis P) | ✓ | – |
| Push rules: file size, paths, commit message pattern | – | – | ✓ (P) | ✓ push rulesets, path exceptions [2026-08-25](https://blog.github.com/changelog/2026/) | ✓ ruleset rules, on every commit that reaches the ref |
| AGit (`refs/for/`) | ✓ | ✓ | – | – | – |
| Snippets, gists | – | – | ✓ | ✓ | – |
| Pages | – | – | ✓ | ✓ | – |
| Web IDE | – | – | ✓ | ✓ | – (one-file editor) |
| SHA-256 repos | ✓ | ✓ | not checked | pre [2026-12-03](https://github.blog/changelog/2026-12-03-sha-256-git-repositories-are-now-in-public-preview/) | not checked in gitdb |

### Issues and planning

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Issue dependencies | ✓ | ✓ | ✓ (P) | ✓ | ✓ blocks and related (00140) |
| Sub-issues, parent and child | – | – | ✓ tasks and epics (P) | ✓ | ✓ (00140) |
| Issue types | – | – | ✓ custom types (P, 19.0) | ✓ | ✓ per org and user (00141) |
| Custom fields | – | – | ✓ (P) | ✓ (GA 2026-07-02) | ✓ (00141); projects have their own (00156) |
| Project boards | ✓ | ✓ | ✓ | ✓ Projects, and repo boards in preview | ✓ projects with table, board and roadmap views (00156), linked to repos (00173) |
| Iterations, roadmaps | – | – | ✓ (P) | ◐ an iteration field in Projects | ◐ iteration fields and a roadmap view in projects |
| Time tracking | ✓ | ✓ | ✓ | – | – |
| Body edit history | ✓ | ✓ | ✓ | ✓ | ◐ an edit time only |
| Org-wide labels | ✓ | ✓ | ✓ group labels | – | – |
| Issue transfer | – | – | ✓ | ✓ | – |
| Discussions | – | – | – | ✓ | – |
| Service desk: issues by email | – | – | ✓ (tickets are work items in 19.6) | – | – (email goes out only) |

Hagane also lacks pinned issues, saved replies and bulk edit. Each is in at least two of the four.

### Pull requests and review

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Check runs with annotations | – | – | ◐ report widgets | ✓ | ✓ (00150), in the diff too |
| Test and coverage reports | – | – | ✓ | pre: coverage on PRs (2026-05) | ✓ (00166): JUnit, Cobertura, LCOV, Go; changed lines on a PR |
| Named approval rules, each with its own approvers | – | – | ✓ (P) | ◐ required reviewer rule (GA 2026-02-17) | ◐ counts, CODEOWNERS and review tiers |
| AI review built in | – | – | ✓ Duo Code Review Flow | ✓ Copilot code review | ◐ an MCP prompt; agents can review through the API, and agent tasks can run one, but none ships |

### Actions and CI/CD

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Runner autoscaling | ◐ | ◐ | ✓ | ✓ ARC | – (waits for the forge-operator driver) |
| Live log streaming | ✓ | ✓ | ✓ | ✓ | ✓ NDJSON stream, woken by NOTIFY |
| Pipeline graph | – | – | ✓ | ✓ | ◐ `needs` shown as text |
| Lint a workflow before pushing it | – | – | ✓ | – | ◐ parse errors shown after the push |
| Deployments API for outside tools | – | – | ✓ | ✓ | ◐ read-only, and only jobs' deployments |
| Triggers on create, delete, label, fork and checks | ✓ some | ✓ some | n/a | ✓ | ✓ all five (17 events, 00288) |
| Workflow lockfiles | – | – | – | ✓ (GA 2026-10-28) | – |
| Review apps, feature flags | – | – | ✓ | – | – |

### Packages

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Formats beyond OCI | ✓ about 25 | ✓ 25 | ✓ 13 | ✓ npm, Maven, NuGet, RubyGems | – (OCI and Helm on OCI) |
| Retention and cleanup rules | ✓ | ✓ | ✓ | ◐ | – (R3) |
| Dependency proxy, pull-through cache | – | – | ✓ | pre: package firewall | – |
| Signed attestations | – | – | ◐ | ✓ | ◐ provenance, unsigned (00126) |

### Security

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| SBOM export | – | – | ✓ CycloneDX (U) | ✓ | ✓ CycloneDX and SPDX, from the code graph |
| Scanners of its own (SAST, containers) | – | – | ✓ (U) | ✓ CodeQL, AI scans | – (SARIF upload only) |
| Licence compliance | – | – | ✓ (U) | ✓ (GA 2026-10-16) | – |
| Dependency-update pull requests | – | – | pre: auto-remediation | ✓ Dependabot | – (Renovate through `/compat/gitea`) |
| Private vulnerability reports, repo advisories | – | – | ◐ confidential issues | ✓ | – |
| Security overview across an org | – | – | ✓ (U) | ✓ | – (the org and enterprise security pages show behaviour findings, not vulnerabilities) |

### Identity and access

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| OAuth2 provider for other apps | ✓ | ✓ | ✓ | ✓ | ◐ declared in the spec, no handler |
| Org policy on token lifetime and approval | – | – | ✓ | ✓ | ✓ lifetime and scopes (00145), approvals (00146) |
| SSH certificates | ✓ | ✓ | ✓ | ✓ (Enterprise) | ✓ (00179); per enterprise, limited to orgs |
| SAML: encrypted assertions, IdP-initiated, single logout | n/a | n/a | ✓ | ✓ | ✓ (00178); IdP-initiated is opt-in per provider |
| Admin impersonation | ◐ `sudo` in the API | ◐ `sudo` | ✓ | – | – |
| User blocking, abuse reports | ✓ | ✓ | ✓ | ✓ | ◐ blocking in direct messages (00185); no abuse reports |
| Local accounts, 2FA, passkeys | ✓ | ✓ | ✓ | ✓ | – (the IdP's job, by design) |
| LDAP | ✓ | ✓ | ✓ | ✓ (GHES) | – (the IdP's job, by design) |
| Installable apps, like GitHub Apps | – | – | – | ✓ | – |

### Integrations

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| A CLI for users | ✓ `tea` | ◐ unofficial | ✓ `glab` | ✓ `gh` | – (admin commands only) |
| GraphQL API | – | – | ✓ | ✓ | – |
| Slack and chat notifications | ✓ | ✓ | ✓ | ✓ | – |
| Jira and other trackers | ◐ external tracker links | ◐ | ✓ | ✓ | – |

### Running it

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Prometheus metrics for the server | ✓ | ✓ | ✓ | ✓ (GHES) | ✓ since this was written (00132), with tracing and example alerts |
| Rate limits per principal | ◐ | ◐ | ✓ | ✓ | ✓ shared in Valkey, with enterprise budgets (00137) |
| One backup and restore procedure | ✓ `dump` | ✓ | ✓ | ✓ backup service (GA in 3.20) | – (gitdb backs up its own part) |
| Translations | ✓ | ✓ | ✓ | – | – |
| Storage quotas per org | – | ✓ | ✓ | ◐ | ◐ LFS, cache and packages only |
| Admin health and stats page | ✓ | ✓ | ✓ | ✓ | – (settings pages only) |
| Read replicas in other regions | – | – | ✓ Geo (P) | ✓ (GHES replicas) | ◐ gitdb replicates with a quorum |

## How the market moved in 2026

**GitHub** ([2026 changelog](https://blog.github.com/changelog/2026/), [GHES 3.23 notes](https://docs.github.com/en/enterprise-server@3.23/admin/release-notes)):

- **Agents and AI**
  - The coding agent became the [Copilot cloud agent](https://github.blog/changelog/2026-04-01-research-plan-and-code-with-copilot-cloud-agent), no longer only for pull requests, and it [signs its commits](https://github.blog/changelog/2026-04-03-copilot-cloud-agent-signs-its-commits/).
  - Agentic workflows went GA, and Copilot code review gained a Max tier.
  - Agentic autofix of code scanning alerts went [GA on 2026-10-15](https://github.blog/changelog/2026-10-15-agentic-autofix-for-code-scanning-alerts-general-availability/).
  - Dependabot alerts can be assigned to agents.
- **Planning**
  - Issue fields, multi-select fields and the hierarchy view in Projects all went GA.
  - "Relates to" links, issue statuses and repo boards are in preview.
- **Pull requests**
  - Stacked PRs and an [async merge API](https://github.blog/changelog/2026-10-01-github-async-merge-api-generally-available) went GA.
  - New since 2026: limits on PRs from outside contributors, archiving of closed PRs, and code coverage in preview.
- **Actions**
  - Workflow lockfiles and workflow execution protections went GA.
  - OIDC gained [immutable subject claims](https://github.blog/changelog/2026-04-23-immutable-subject-claims-for-github-actions-oidc-tokens/).
  - The cache is read-only for untrusted triggers.
  - `pull_request_target` is [blocked by default](https://github.blog/changelog/2026-12-02-github-actions-will-block-pull-request-target-by-default-in-affected-public-repo/) in affected public repos.
- **Identity**
  - [Enterprise-defined custom org roles](https://github.blog/changelog/2026-02-23-enterprise-defined-custom-organization-roles-are-generally-available/), enterprise teams and enterprise-wide app installations all went GA.
  - New apps must use expiring user tokens.
- **Retired:** GitHub Models (2026-07-30) and Classroom.

**GitLab** ([19.x releases](https://docs.gitlab.com/releases/19/)):

- **Agents and AI**
  - The Duo Agent Platform has been GA since 18.8, with self-hosted models.
  - Custom agents and flows are GA, and the [MCP server is GA](https://docs.gitlab.com/releases/19/gitlab-19-5-released/) (19.5).
  - MCP tools are governed per tool (beta), and MCP calls are audited.
- **Planning:** work items replaced separate issues and epics, with custom types, fields and statuses (P). OKRs are still behind a flag.
- **Code review:** Rapid Diffs, merge train enforcement (19.3), stacked merge requests in the UI (19.1), and Duo approving or requesting changes (beta).
- **Platform**
  - A native secrets manager went GA (19.5, P).
  - Fine-grained tokens went GA (19.2), and passkeys arrived (18.10).
  - Post-quantum SSH keys arrived in 19.7.
- **Security:** dependency scanning by SBOM (19.0, U), a new secret scanning engine (19.7, U), and SARIF from other tools (19.1, U).
- **Removed in 19.0:** the OAuth password grant, Slack slash commands on self-managed, bundled Mattermost, and coverage-guided fuzzing. PostgreSQL 17 is now the minimum.

**What it means for Hagane:**
1. Agents running work is table stakes now. What's left to win on is governance that is part of the API rather than added beside it, and audit that can be proven.
2. Issue types, fields, relationships and boards are expected by anyone coming from GitHub or GitLab, and the importers will meet that data.
3. Workflow lockfiles, immutable OIDC subjects and read-only caches for untrusted triggers are where Actions security went in 2026. Hagane has the trusted-workflow policy and its own cache, but no lockfiles.

## Positioning

Lead with what nobody else has:
- agents as principals, whose grants intersect their human's, with a policy on every operation;
- an audit log that can be proven: same transaction, hash chain, anchors;
- review tiers from the code graph;
- what GitLab sells in Ultimate and GitHub in Enterprise and Advanced Security (rulesets across orgs, SCIM, push protection, confidential issues, audit streams), all in one self-hosted product.

Stop leading with the merge queue and stacked pull requests: they are expected now.

## Open questions

1. Workflow lockfiles: copy GitHub's format, or pin actions through the trusted-workflow policy?

Answered 2026-12-24: planning comes before agent tasks; REST and MCP, no GraphQL; Renovate for dependency updates.

Earlier questions, and how they were answered:
- Nested groups: teams nest, orgs don't (decided 2026-12-23). The cost is GitLab's subgroups.
- Confidential issues: a flag on the issue, as in GitLab ([design](../design/confidential-issues.md)).
- Webhook formats: both GitHub's and Gitea's were built (00098).
- Should the inventory follow Gitea as well as Forgejo? This document now covers four forges; the inventory still follows only Forgejo.
