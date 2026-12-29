# Gitea, Forgejo, GitLab and GitHub: feature gaps (2026-12-29)

This compares Hagane with four forges in both directions: what they lack that Hagane can win on, and what they have that Hagane lacks. It replaces the comparison of 2026-12-24 (brought up to date 2026-12-25), which is in this file's git history.

What is left to build, and in what order, is in the [roadmap](../roadmap.md).

**Compared:**
- Gitea 29.0.0 (2026-12-28), and Gitea Enterprise where it differs;
- Forgejo 17.0.5 (2026-12-23); v18.0 is due 2027-01-14, with no feature list yet;
- GitLab 19.7 (2026-12-17), self-managed, every tier; 19.8 is due 2027-01-21;
- GitHub.com as of 2026-12-21, and GitHub Enterprise Server 3.23.0 (2026-12-15), the latest; there is no 3.24 yet;
- Hagane `main` at 1ca913bf (migrations up to 00621).

**Method:**
- **Hagane:** every row was looked for in the spec, migrations, server, SPA and commands of `main`, and in gitdb's and forge-operator's checkouts. The code was read, not run. Where something was tried for real, the roadmap says so.
- **GitLab and GitHub:** release posts, changelogs and docs, read 2026-12-29. Links are given for what changed in 2026.
- **Gitea and Forgejo:** release posts, docs and Gitea's own [comparison page](https://docs.gitea.com/installation/comparison), read 2026-12-29. Codeberg refused automated requests, so Forgejo's issue tracker wasn't searched: its "Request" and "Open PR" cells are carried over unchecked.

**How far to trust it:**
- A ✓ for GitLab or GitHub often means a paid tier. GitLab's tier is shown as F (Free), P (Premium) or U (Ultimate) where it matters. GitHub's security features are sold as Secret Protection and Code Security, or together as Advanced Security (GHAS). "GE" marks a Gitea Enterprise feature.
- "pre" means preview or beta; "exp." means an experiment.
- "–" means not found, not known to be absent.
- About a third of the other forges' cells were checked against a source this time. The rest agree with their docs but come from general knowledge. Check a cell before quoting it to a customer.

**Key:** ✓ has it · ◐ partly · – not found.

## Main points

1. **Hagane now has nearly everything the four forges have in daily use.** Since 2026-12-25 it gained the wiki, pull and push mirrors, follows, notebooks, contributor graphs, time tracking, iterations, org labels, issue transfer, edit history, named approval rules, a pipeline graph, workflow linting, a deployments API, workflow lockfiles, npm, PyPI and Maven, a dependency proxy, signed attestations, private vulnerability reports, licence compliance, a security overview, admin impersonation, abuse reports, storage quotas, a health page, backup and restore, Slack, Jira and a CLI (`hags`).
   - What is still missing is mostly things only one or two of them have: snippets, Pages, discussions, a service desk, a web IDE, review apps and feature flags, AGit, SHA-256 repos, installable apps, an OAuth2 provider, local accounts, translations, and scanners of its own.
2. **Gitea 29 (2026-12-28) closed several of Gitea's gaps at once.** It added a merge queue, OIDC tokens for Actions, runner groups, review suggestions, immutable releases and the OAuth2 device flow. Gitea 28 added an audit log (off by default), bot accounts and admin impersonation. Gitea removed its federation work in 29, and `gt` replaced `tea` as its CLI.
3. **December's theme at GitHub was evidence and agents.**
   - [Pull request artifacts](https://blog.github.com/changelog/2026-12-15-pull-request-artifacts-public-preview/) (preview) and issue artifacts (GA 2026-12-10) let people, apps and agents attach evidence to work.
   - [Copilot Automations](https://blog.github.com/changelog/2026-12-15-copilot-automations-easier-sharing-and-new-tools/) start agents on a label, on ready-for-review or on a schedule.
   - Copilot code review's [secret, dependency and licence scans](https://blog.github.com/changelog/2026-12-15-copilot-code-review-max-adaptive-security-scans-and-holiday-discount/) are GA, off by default.
   - GitHub Apps can [trust Actions OIDC tokens](https://blog.github.com/changelog/2026-12-18-github-apps-now-trust-actions-workflows-as-credentials/) in place of a stored key (preview).
4. **GitLab 19.7 sells compliance and AI governance.** It adds a PCI DSS compliance framework template (U), a Security Review Flow on merge requests (U, beta), and imports Claude Code's activity into AI Governance (P, beta). Hagane's agent controls (models, hidden files, secrets, trust boundary) are built into the API, not reported beside it; that is still the difference to sell.
5. **Agent governance is still Hagane's strongest lead**, but both large forges now ship more agent features: scheduled agents, AI security review, and AI usage metrics. Hagane's agent tasks have no schedule trigger of their own (a scheduled workflow that makes tasks covers it, decided 2026-12-29), and its reviewer agent does no security scan.

## What they lack

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Audit log written in the same transaction, hash-chained and anchored | ◐ 28.0: off by default, 30 days, JSONL export; also GE | – | ◐ streams (U), not chained | ◐ streams, not chained | ✓ (00018, 00020, 00023), with an Iceberg lake in the customer's bucket (00521) |
| Crypto-shred of one person's audit trail, refused under legal hold | – | – | – | – | ✓ (00520), two-person with passkeys |
| Per-operation agent policy in the API's own spec | – | – | pre: per MCP tool (19.6) | ◐ enterprise agent controls | ✓ `x-agent` and `x-agent-taint` on every operation |
| Agents act with their human's grants intersected | – | – | – | – | ✓ (00019) |
| An agent that read untrusted content and private data can't write it elsewhere without approval | – | – | – | – | ✓ (00183, 00189) |
| Agents' model allowlists, hidden files and chosen secrets, enforced by the forge | – | – | ◐ AI Governance reports (P, beta) | ◐ enterprise agent controls | ✓ (00450, 00460, 00541–00542, 00600) |
| Outside agents with their own identity (workload authorization grants) | – | – | – | – | ✓ (00187, 00188, 00191, 00192); never tried against a real issuer |
| Review tiers from the code graph | – | – | – | – | ✓ |
| Advisories that say whether vulnerable code is reachable, with VEX | ◐ dependency scanning (GE), no reachability | – | ✓ static reachability, Python, JS/TS, Java (U, limited) | ◐ Dependabot, [2026-10-28](https://blog.github.com/news-insights/company-news/github-universe-2026-evolving-every-layer-of-the-stack/) | ✓ code graph, and VEX |
| Enterprise, org and repo rulesets, most restrictive wins | ◐ org branch protection inherited (GE) | – | ◐ group protections (P), policies (U) | ✓ (Enterprise) | ✓ (00017) |
| Confidential issues and comments | Request, 188 👍 | Request (unchecked) | ✓ | – (private vulnerability reports only) | ✓ (00104, 00193) |
| Secret scanning with push protection | – | Request (unchecked) | ✓ (U) | ✓ Secret Protection | ✓ (00116) |
| SCIM | – | – (an outside fork has it) | ✓ (P) | ✓ (Enterprise) | ✓ (00009) |
| Behaviour signals: findings from how credentials are used, freezes, custom rules and Sigma, works-council mode | – | – | – | – | ✓ (00151, 00159, 00174, 00182) |
| Clone and fetch auditing, sent to SIEMs as OCSF | – | – | ◐ audit events (U) | ◐ git events in the audit log | ✓ (00139, 00144) |
| Emergency override of rules: a reason, a time limit, audited | – | – | – | ◐ bypass lists, no time limit | ✓ (00167) |
| Full export of an org in a documented format, importable back | – | – | ◐ project and group export | ◐ migration archives | ✓ (00232–00242, 00264, 00277) |
| Customers' own keys (AWS, GCP, Azure KMS, OpenBao) | – | – | not checked | not checked | ✓ (00530–00531); GCP and Azure only against fakes |
| Chat between people on work, with agents taking part | – | – | ◐ Duo Chat, and Duo in Slack (P) | ◐ Copilot Chat; Noodles in technical preview | ✓ threads, channels, direct messages, agents in them (00169–00231) |
| Tools made for Gitea work unchanged | ✓ | ✓ | – | – | ✓ (00123) |

**No longer leads:**
- Merge queue: Gitea 29, GitLab merge trains (P) and GitHub all have one.
- Stacked pull requests: GitHub GA, and GitLab's are in the UI since 19.1.
- Conflict resolution in the browser: GitLab and GitHub have it.
- Nested teams: GitHub has them, and GitLab has subgroups.
- Admin impersonation, audited: Gitea 28, GitLab and GHES have it.
- OIDC tokens for Actions: Gitea 29, Forgejo 15, GitLab and GitHub have them.

## What Hagane lacks, and what it has caught up on

Each table lists every row the last comparison had, plus rows added this time. A row where Hagane has a ✓ is kept, so the table still compares all five.

### Repositories and code

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Repo templates | ✓ | ✓ | ✓ | ✓ | ✓ files of the default branch, no history (00133) |
| Stars, follows | ✓ | ✓ | ✓ | ✓ | ✓ (00134, 00268); follows are private, no counts |
| Mermaid and maths in Markdown | ✓ | ✓ | ✓ | ✓ | ✓ |
| CSV and notebook rendering | ✓ notebooks since 1.27 | ✓ (notebooks unchecked) | ✓ | ✓ | ✓ (00269) |
| Language stats, contributor and commit graphs | ✓ | ✓ | ✓ | ✓ | ✓ contributor graphs (00269) |
| Pull mirrors | ✓ | ✓ | ✓ (P) | – | ✓ (00271); remotes tried only as fakes |
| Push mirrors | ✓ | ✓ | ✓ | – | ✓ up to 10 a repo (00271) |
| Wiki | ✓ with directories in 29 | ✓ | ✓ (group wikis P) | ✓ | ✓ `<repo>.wiki` in gitdb, edited in the browser (00270) |
| Push rules: file size, paths, commit message pattern | – | – | ✓ (P) | ✓ push rulesets | ✓ ruleset rules |
| Code search across repos, with regular expressions | ✓ code search API in 29 | not checked | ✓ exact code search, Zoekt (P, GA 19.5) | ✓ | ✓ Bleve, `/pattern/` queries ([search](../design/search.md)) |
| Immutable releases | ✓ 29 | – | ◐ protected tags | ✓ | – |
| AGit (`refs/for/`) | ✓ | ✓ maintainers too, v17 | – | – | – (needs gitdb) |
| Snippets, gists | – | – | ✓ | ✓ | – |
| Pages | – | – | ✓ | ✓ | – |
| Web IDE, cloud dev environments | – | – | ✓ Web IDE; Workspaces (P) | ✓ github.dev, Codespaces | – (a one-file editor) |
| SHA-256 repos | ✓ | ✓ | exp. since 2024 | pre [2026-12-03](https://github.blog/changelog/2026-12-03-sha-256-git-repositories-are-now-in-public-preview/) | – gitdb stores SHA-1 repos only, and its plan leaves SHA-256 out of v1 |
| Federation (ForgeFed) | – removed in 29 | ◐ federated stars | – | – | – |

### Issues and planning

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Issue dependencies | ✓ | ✓ | ✓ (P) | ✓ | ✓ blocks and related (00140) |
| Sub-issues, parent and child | – | – | ✓ tasks (F), epics (P) | ✓ | ✓ (00140) |
| Issue types | – | – | ✓ custom types (P, GA 19.1) | ✓ | ✓ per org and user (00141) |
| Custom fields | – | – | ✓ (P) | ✓ (GA 2026-07-02) | ✓ (00141); projects have their own (00156) |
| Project boards | ◐ (Gitea's own rating); automated workflows in 29 | ✓ | ✓ work item boards (P, 19.7) | ✓ Projects; repo boards in preview | ✓ table, board and roadmap views (00156), linked to repos (00173), live (00238) |
| Iterations, roadmaps | – | – | ✓ (P) | ◐ an iteration field in Projects | ✓ org cadences that iteration fields follow (00272) |
| Time tracking | ✓ | ✓ | ✓ (F) | – | ✓ `/estimate`, `/spend`, milestone totals (00273) |
| Body edit history | ✓ | ✓ | ✓ | ✓ | ✓ issues and comments (00265); not review comments |
| Pinned issues, saved replies, bulk edit | ✓ some | ✓ some | ✓ | ✓ | ✓ (00265) |
| Org-wide labels | ✓ | ✓ | ✓ group labels | – | ✓ shared and live (00266) |
| Issue transfer | – | – | ✓ | ✓ | ✓ within an enterprise; the old number redirects (00267) |
| Artifacts attached to issues and pull requests, by people, apps or agents | – | – | – | ✓ issues (GA 2026-12-10); pre: pull requests (2026-12-15) | ◐ attachments, check runs, reports and attestations; no general artifact |
| Discussions | – | – | – | ✓ | – |
| Service desk: issues by email | – | – | ✓ (F; not under active development, moving into work items) | – | – (email goes out only) |
| Incident management | – | – | ✓ (F; not under active development) | – | – |

### Pull requests and review

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Check runs with annotations | – | – | ◐ report widgets | ✓ | ✓ (00150), in the diff too |
| Test and coverage reports | – | – | ✓ | pre: coverage on PRs (2026-05), a coverage gate (2026-06) and a repo view (2026-12-04); Team and Enterprise Cloud, not GHES | ✓ (00166): JUnit, Cobertura, LCOV, Go; changed lines on a PR |
| Named approval rules, each with its own approvers | ◐ a code-owner rule (28.0) | – | ✓ (P) | ◐ required reviewer rule (GA 2026-02-17) | ✓ repo and org rules, a bar on pushers' approvals (00280, 00471) |
| External status checks | ✓ commit statuses | ✓ commit statuses | ✓ (U) | ✓ | ✓ commit statuses and check runs as required checks |
| Review suggestions and multi-line comments | ✓ 29 | ◐ multi-line, v16 | ✓ | ✓ | ✓ suggested changes and ranges (00042) |
| AI review built in | – | – | ✓ Duo Code Review Flow; Security Review Flow (U, beta) | ✓ Copilot code review, with secret, dependency and licence scans | ✓ `hagane-reviewer`, a task per pull request (00470, 00543); no security scans; tried only against fakes |

### Actions and CI/CD

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Runner autoscaling | ◐ Kubernetes autoscaling (GE); runner groups in 29 | ◐ ephemeral runners (v15), no scaler | ✓ | ✓ ARC | ◐ Hagane's side built (00292, 00472, 00473, 00550, 00551); forge-operator's scale set unmerged |
| Live log streaming | ✓ | ✓ | ✓ | ✓ | ✓ |
| Pipeline graph | ✓ 1.27 | – (unchecked) | ✓ | ✓ | ✓ jobs drawn by `needs` |
| Lint a workflow before pushing it | – (unchecked) | ✓ `forgejo-runner validate` | ✓ | – | ✓ `lintWorkflow`, the web editor, `hags workflow lint` |
| Step or job summaries | ✓ 1.27 | ✓ v17 | – | ✓ | ✓ ([daily use](../design/daily-use.md) §1.6) |
| Concurrency groups | ✓ 1.26 | ◐ run prioritisation (v16) | ✓ resource groups | ✓ | ✓ (00063) |
| Deployments API for outside tools | – (ignores `environment`) | – | ✓ | ✓ | ✓ GitHub's deployments and statuses (00284); no delete |
| Protected environments with approvals, wait timers, protection rules | – | – | ✓ (P) | ✓ (private repos above Team) | ✓ (00125, 00284) |
| Triggers on create, delete, label, fork and checks | ◐ some; `merge_group` in 29 | ◐ label changes as issue and PR types only | n/a | ✓ | ✓ all five (00288) |
| Workflow lockfiles | – | – | – | ✓ (GA 2026-10-28) | ✓ GitHub's `actions.lock`, and a ruleset rule (00330) |
| Secret scanning of CI logs | – | – | – | ✓ Secret Protection (GA [2026-12-08](https://blog.github.com/changelog/2026-12-08-secret-scanning-alerts-for-github-actions-workflow-logs/)) | ◐ secrets masked in logs; no scan of what isn't a known secret |
| Apps that trust CI's OIDC tokens, no stored key | – | ◐ Authorized Integrations, JWT (v16) | ✓ ID tokens | pre [2026-12-18](https://blog.github.com/changelog/2026-12-18-github-apps-now-trust-actions-workflows-as-credentials/) | ✓ Actions OIDC (00060) to outside clouds; ◐ WAG for agents |
| Review apps, feature flags | – | – | ✓ (F; some flag features P) | – | – |

### Packages

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Formats beyond OCI | ✓ 24, plus a private Terraform module registry in 29 | ✓ 23 | ✓ 13 | ✓ npm, Maven, NuGet, RubyGems | ◐ npm, PyPI and Maven (00334, 00335); Maven and Gradle clients untried |
| Retention and cleanup rules | ✓ | ✓ | ✓ | ◐ | ✓ off until set, org defaults (00228, 00229) |
| Dependency proxy, pull-through cache | – | – | ✓ | pre: package firewall, PyPI since [2026-12-14](https://blog.github.com/changelog/2026-12-14-package-firewall-now-supports-pypi-packages/) | ✓ OCI, npm, PyPI and Maven upstreams (00332, 00333, 00336) |
| Signed attestations | – | – | ◐ | ✓ | ✓ SLSA provenance Hagane signs (00331) |
| Malicious package detection | – | – | – | ✓ Dependabot; beyond npm in GHES 3.23 | – |

### Security

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| SBOM export | – | – | ✓ CycloneDX (U) | ✓ | ✓ CycloneDX and SPDX, with VEX |
| Scanners of its own (SAST, containers) | ◐ dependency scanning (GE) | – | ✓ (U) | ✓ CodeQL, AI scans, weekly AI scans (pre) | – (SARIF upload only; not planned) |
| Licence compliance | – | – | ✓ (U) | ✓ (GA 2026-10-16) | ✓ policies, the merge box, a ruleset rule (00348) |
| Dependency-update pull requests | – | – | pre: auto-remediation | ✓ Dependabot, with cooldown | – (Renovate through `/compat/gitea`, by decision) |
| Private vulnerability reports, repo advisories | – | – | ◐ confidential issues | ✓ | ✓ (00340); no temporary private fork |
| Security overview across an org | – | – | ✓ (U) | ✓ | ✓ (00356); alerts can't be dismissed yet |
| Security policies: scan execution, approval, pipeline execution | – | – | ✓ (U) | ◐ rulesets | ◐ rulesets, licence and lockfile rules |
| Compliance frameworks and a compliance centre | – | – | ✓ (P; PCI DSS template U, 19.7) | – | – |

### Identity and access

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| OAuth2 provider for other apps | ✓, device flow in 29 | ✓ | ✓ | ✓ | ◐ the device flow for `hags` only; authorization code declared in the spec, no handler |
| Installable apps, like GitHub Apps | – | – | – | ✓ | – (bots and WAG agents) |
| Custom roles | – | – | ✓ (U); admin roles 18.3 | ✓ (Enterprise Cloud) | ✓ over a permission catalogue (00016) |
| Org policy on token lifetime and approval | ◐ expiring tokens in 29 | ◐ repo-scoped tokens (v15) | ✓ | ✓ | ✓ (00145, 00146, 00246) |
| SSH certificates | ✓ | ✓ | ✓ | ✓ (Enterprise) | ✓ (00179) |
| SAML: encrypted assertions, IdP-initiated, single logout | ✓ SAML (GE) | n/a | ✓ | ✓ | ✓ (00178) |
| Admin impersonation | ✓ 28.0 | ◐ `sudo` in the API | ✓ | ✓ GHES: an hour, with a reason, audited | ✓ read-only by default, passkey and step-up (00500) |
| User blocking, abuse reports | ◐ blocking (abuse reports not found) | ✓ moderation since v13 | ✓ | ✓ | ✓ (00185, 00501) |
| Bot or service accounts | ✓ 28.0 | not checked | ✓ | ✓ apps | ✓ bots and agents as principals |
| Local accounts, 2FA, passkeys | ✓; mandatory 2FA (GE) | ✓ | ✓ | ✓ | ◐ passkeys only as admins' second factor (00540); no local accounts |
| LDAP | ✓ | ✓ | ✓ | ✓ (GHES) | – (the IdP's job, by design) |

### Integrations

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| A CLI for users | ✓ `gt` (`tea` archived 2026-11) | ◐ `forgejo-cli`, outside the project | ✓ `glab` | ✓ `gh` | ✓ `hags` (D13), with browser sign-in (device flow), completion and packages |
| GraphQL API | – | – | ✓ | ✓ | – (never, by decision) |
| Slack and chat notifications | ✓ | ✓ | ✓; Duo in Slack (P, GA 19.7) | ✓ | ✓ webhooks and a Slack app (00274, 00275); fakes only |
| Jira and other trackers | ◐ external tracker links | ◐ | ✓ | ✓ | ✓ autolinks and Jira's development panel (00274, 00276); fakes only |
| Migrating from Bitbucket | ✓ Cloud and Data Center (29) | ✓ Data Center (v17) | ✓ | ✓ | – (GitHub, GitLab, Gitea and Forgejo only) |

### Running it

| Feature | Gitea | Forgejo | GitLab | GitHub | Hagane |
|---|---|---|---|---|---|
| Prometheus metrics for the server | ✓ | ✓ | ✓ | ✓ (GHES) | ✓ (00132), with tracing and example alerts |
| Rate limits per principal | ◐ | ◐ | ✓ | ✓ | ✓ shared in Valkey (00137) |
| One backup and restore procedure | ✓ `dump` | ✓ guide in v17 | ✓ | ✓ backup service (GA not confirmed) | ✓ hourly cuts across four databases, `hagane restore`, drills (00200, 00210, 00211) |
| Maintenance mode, upgrades without downtime | ◐ maintenance mode (1.26) | – | ✓ zero-downtime upgrades and pre-upgrade checks (F, 19.7) | ◐ GHES maintenance mode | ✓ read-only mode, windows, `hagane upgrade check` (00243–00245); online upgrade proven on minikube |
| Translations | ✓ | ✓ | ✓ | – | ◐ the plumbing (D14); English only |
| Storage quotas per org | – (repo limits only) | ✓ quota groups | ✓ | ◐ (not confirmed) | ✓ one limit over every kind (00510); git sizes wait on gitdb |
| Admin health and stats page | ✓ | ✓ | ✓ | ✓ | ✓ Enterprise settings › Health (00511) |
| Read replicas in other regions | – | – | ✓ Geo (P) | ✓ (GHES replicas) | ◐ gitdb replicates with a quorum |
| DORA and value-stream metrics | ◐ DevOps dashboards (GE) | – | ✓ (U) | ◐ Copilot and Actions metrics | – |
| Licence keys that work offline; air-gapped install | n/a | n/a | ✓ | ✓ GHES | ✓ (00239, `HAGANE_AIRGAPPED`); read-only on expiry not wired yet |

## How the market moved in 2026

**GitHub** ([2026 changelog](https://blog.github.com/changelog/2026/), [GHES 3.23 notes](https://docs.github.com/en/enterprise-server@3.23/admin/release-notes)):

- **Agents and AI**
  - The coding agent became the [Copilot cloud agent](https://github.blog/changelog/2026-04-01-research-plan-and-code-with-copilot-cloud-agent), no longer only for pull requests, and it [signs its commits](https://github.blog/changelog/2026-04-03-copilot-cloud-agent-signs-its-commits/).
  - Agentic workflows went GA (2026-10-28), and Copilot code review gained Max and Adaptive tiers, GA with security scans on 2026-12-15.
  - Agentic autofix of code scanning alerts went [GA on 2026-10-15](https://github.blog/changelog/2026-10-15-agentic-autofix-for-code-scanning-alerts-general-availability/), and alerts can be [assigned to it by REST](https://blog.github.com/changelog/2026-12-16-assign-code-scanning-alerts-to-agentic-autofix-with-github-rest-api/) since 2026-12-16.
  - Copilot Automations start agents on a label, on ready-for-review or on a schedule (2026-12-15).
  - [GitHub Noodles](https://blog.github.com/changelog/2026-12-15-github-noodles-in-technical-preview/), a workspace humans and agents share, is in technical preview by invitation.
- **Planning**
  - Issue fields, multi-select fields and the hierarchy view in Projects all went GA, and Projects filters take AND and OR (GHES 3.23).
  - "Relates to" links, issue statuses and repo boards are in preview; statuses [sync with a project's Status field](https://blog.github.com/changelog/2026-12-10-issue-statuses-and-repository-boards-public-preview-improvements-public-preview/) since 2026-12-10.
  - Issue artifacts went GA (2026-12-10), and the [focused issue timeline](https://blog.github.com/changelog/2026-12-21-issue-timeline-preview-on-by-default-and-draft-issue-status/) is on by default, with a draft status.
- **Pull requests**
  - Stacked PRs and an [async merge API](https://github.blog/changelog/2026-10-01-github-async-merge-api-generally-available) went GA.
  - Pull request artifacts and the [PR overview page](https://blog.github.com/changelog/2026-12-17-pull-request-overview-page-improvements-public-preview/) are in preview.
  - Code coverage on PRs, a coverage gate and a [repository coverage view](https://blog.github.com/changelog/2026-12-04-repository-code-coverage-view-is-now-in-public-preview/) are in preview, for Team and Enterprise Cloud.
- **Actions**
  - Workflow lockfiles and workflow execution protections went GA.
  - OIDC gained [immutable subject claims](https://github.blog/changelog/2026-04-23-immutable-subject-claims-for-github-actions-oidc-tokens/), and GitHub Apps can trust Actions' OIDC tokens (preview, 2026-12-18).
  - The cache is read-only for untrusted triggers, and `pull_request_target` is [blocked by default](https://github.blog/changelog/2026-12-02-github-actions-will-block-pull-request-target-by-default-in-affected-public-repo/) in affected public repos.
  - Secret scanning covers workflow logs (GA 2026-12-08).
- **Security:** weekly [scheduled AI scans](https://blog.github.com/changelog/2026-12-16-code-scanning-automatic-triggers-for-full-repo-ai-scans-public-preview/) and alerts for [weak cryptography](https://blog.github.com/changelog/2026-12-18-ai-scan-support-for-cryptographic-strength-and-pqc-migration-alerts-public-previ/) are in preview; GHES 3.23 adds air-gapped AI secret detection (preview), malicious package detection beyond npm, and Dependabot cooldown.
- **Identity**
  - [Enterprise-defined custom org roles](https://github.blog/changelog/2026-02-23-enterprise-defined-custom-organization-roles-are-generally-available/), enterprise teams and enterprise-wide app installations all went GA.
  - New apps must use expiring user tokens, and `gh` [issues expiring tokens](https://blog.github.com/changelog/2026-12-16-github-cli-expiring-tokens-by-default-for-new-logins-ga/) by default.
  - New limits on users, teams and orgs on github.com start 2027-01-05.
- **Retired:** GitHub Models (2026-07-30) and Classroom.

**GitLab** ([19.x releases](https://docs.gitlab.com/releases/19/), [19.7](https://docs.gitlab.com/releases/19/gitlab-19-7-released/)):

- **Agents and AI**
  - The Duo Agent Platform has been GA since 18.8, with self-hosted models.
  - Custom agents and flows are GA, and the [MCP server is GA](https://docs.gitlab.com/releases/19/gitlab-19-5-released/) (19.5).
  - MCP tools are governed per tool (beta), and MCP calls are audited.
  - 19.7: Duo in Slack (P, GA), the Security Review Flow on merge requests (U, beta), and Claude Code's activity in AI Governance (P, beta). 19.8 is announced with background tool rules for the Developer Flow.
- **Planning:** work items replaced separate issues and epics, with custom types (GA 19.1), fields and statuses (P). 19.7 adds work item boards and epic status (P). OKRs are still behind a flag.
- **Code review:** Rapid Diffs, merge train enforcement (19.3), stacked merge requests in the UI (19.1), and Duo approving or requesting changes (beta).
- **Platform**
  - A native secrets manager went GA (19.5, P), and exact code search with Zoekt went GA (19.5, P).
  - Fine-grained tokens went GA (19.2), and passkeys arrived (18.10).
  - Post-quantum SSH keys arrived in 19.7, with fallback values for CI/CD inputs, Packhorse Edge for faster CI clones (P, beta), and zero-downtime upgrades with database checks before an upgrade (self-managed).
- **Security and compliance:** dependency scanning by SBOM (19.0, U), SARIF from other tools (19.1, U), a new secret scanning engine (19.7, U), custom roles that grant vulnerability permissions (19.7, U), and a PCI DSS framework template (19.7, U).
- **Removed in 19.0:** the OAuth password grant, Slack slash commands on self-managed, bundled Mattermost, and coverage-guided fuzzing. PostgreSQL 17 is now the minimum.

**Gitea** ([releases](https://github.com/go-gitea/gitea/releases), [blog](https://blog.gitea.com/)):

- 1.26 (2026-04-18): [concurrency groups, re-running failed jobs, private reusable workflows, maintenance mode, a Terraform state registry](https://blog.gitea.com/release-of-1.26.0/).
- 1.27 (2026-07-12): [a workflow graph, job summaries, owner-level and global workflows, notebooks, multiple projects per issue, an OpenAPI 3 spec](https://blog.gitea.com/release-of-1.27.0/).
- 28.0 (2026-09-30, the "1." prefix dropped): [an audit log off by default, bot accounts, admin impersonation, a code-owner approval rule, run retention](https://blog.gitea.com/release-of-28.0.0/).
- 29.0 (2026-12-28): [a merge queue, review suggestions, per-commit review, runner groups, OIDC for Actions, immutable releases, the OAuth2 device flow, post-quantum SSH keys, Bitbucket migration](https://blog.gitea.com/release-of-29.0.0/). Removed: federation, OpenID 2.0, go-git and dumb HTTP.
- [`gt` 1.0.0](https://blog.gitea.com/release-of-gitea-cli-1.0.0/) replaced `tea` (2026-11-02). Gitea Enterprise ($19 a user a month, [pricing](https://about.gitea.com/pricing/)) adds SAML, Kubernetes runner autoscaling, inherited org branch protection, dependency scanning, an IP allowlist and DevOps dashboards.

**Forgejo** ([releases](https://forgejo.org/releases/)):

- [v14](https://forgejo.org/2026-01-release-v14-0) (2026-01-15): a new web editor, and trust for pull requests' workflows.
- [v15 LTS](https://forgejo.org/2026-04-release-v15-0) (2026-04-16): repo-scoped tokens, OIDC for Actions, ephemeral runners.
- [v16](https://forgejo.org/2026-07-release-v16-0/) (2026-07-16): watch settings, multi-line review comments, Authorized Integrations for outside CI.
- [v17](https://forgejo.org/2026-10-release-v17-0/) (2026-10-15): workflow-job webhooks, job summaries, AGit for maintainers, org invitations, Bitbucket Data Center migration.

**What it means for Hagane:**
1. Agents running work is table stakes, and now so are agents on a schedule and AI security review. What's left to win on is governance that is part of the API rather than added beside it, and audit that can be proven.
2. Gitea 29 took away the merge queue and OIDC as differences from Gitea. Against Gitea and Forgejo, Hagane wins on the enterprise and agent rows, not on daily use, where they are now level.
3. Evidence attached to work (GitHub's artifacts) and compliance frameworks (GitLab's) are where buyers will compare next. Hagane has the pieces (check runs, reports, attestations, an audit log that can be proven) but no single place that shows them as evidence.

## Positioning

Lead with what nobody else has:
- agents as principals, whose grants intersect their human's, with a policy on every operation, a trust boundary, and model, file and secret controls the forge enforces;
- an audit log that can be proven: same transaction, hash chain, anchors, a lake in the customer's bucket, and crypto-shred under legal hold;
- review tiers and reachable advisories from the code graph;
- the way out: a full org export in a documented format, and restores that are drilled;
- what GitLab sells in Ultimate and GitHub in Enterprise and Advanced Security (rulesets across orgs, SCIM, push protection, confidential issues, licence compliance, a security overview, audit streams, customers' own keys), all in one self-hosted product.

Stop leading with the merge queue, stacked pull requests and Actions OIDC: they are expected now.

## Open questions

None from this comparison. Answered 2026-12-29 (Dan):
1. **Evidence on work:** a new artifact type, to answer GitHub's issue and pull request artifacts, rather than a view over check runs, reports and attestations.
2. **Agents on a schedule:** no new trigger. An `on: schedule` workflow that makes agent tasks covers what Copilot Automations' schedule does.
3. **Compliance frameworks:** wanted. The rulesets carry most of the rules; a framework bundles them with a report.
4. **Bitbucket imports:** not planned.

Answered earlier:
- Workflow lockfiles use GitHub's format (decided 2026-12-27, built 00330).
- Planning came before agent tasks; REST and MCP, no GraphQL; Renovate for dependency updates (2026-12-24).
- Nested groups: teams nest, orgs don't (2026-12-23). The cost is GitLab's subgroups.
- Confidential issues: a flag on the issue, as in GitLab ([design](../design/confidential-issues.md)).
- Webhook formats: both GitHub's and Gitea's were built (00098).
- The inventory still follows only Forgejo; this document covers all four forges.
