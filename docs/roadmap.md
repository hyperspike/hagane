# Gaps and roadmap (2026-12-25, brought up to date 2026-12-29)

What Hagane still lacks, and a proposed order for building it. It draws on three sources:
- what Gitea, Forgejo, GitLab and GitHub have ([gaps](research/forge-gaps.md));
- what enterprises ask for ([gap analysis](research/enterprise.md));
- what our own designs left for later.

**Method.** Each item was looked for in the spec, migrations, server and SPA of `main` at 95a1a3ed (migrations up to 00127); the states were brought up to date at c713a48c (00186) on 2026-12-25, and again at 1ca913bf (00621) on 2026-12-29. "Missing" means nothing was found there. The code was read, not run. The order and sizes are proposals, not decisions.

**Size** compares the items with work already done:
- **S** is one slice, like LFS over SSH;
- **M** is a few slices, like collaboration;
- **L** is a stage of its own, like Actions.

## In what order

| # | Item | Why here | Size | State |
|---|---|---|---|---|
| **Now** | | | | |
| 1 | Try what only tests have covered ([below](#built-but-not-tried-for-real)) | Faults here would hit the first users, and it's cheap | S | Not started |
| 2 | Importers M5: GitLab | The second source, agreed 2026-12-23. Internal notes need confidential comments (P3) | M | Done (00131, 00194): token connections, plan, fetch with merge request heads, issues, merge requests, internal notes as confidential comments, LFS, and the SPA. OAuth applications (00202) and a group's epics in a chosen repo (00203). Tested only against a fake GitLab. Left: epics' comments, `&N` references |
| 3 | forge-operator driver for Hagane | Until it exists, runners, the cache's settings and agents' sandboxes are set up by hand, and runners don't scale | M | Deploying Hagane built (2026-12-28/29): forge-operator's `Hagane` kind (phases H1–H4, on forge-operator's local `main` 1c5f3002, not pushed) deploys Hagane, gitdb through a per-install gitdb-operator, and CloudNativePG databases; it upgrades as `hagane upgrade check` says and refuses a blocked upgrade (U3). Proven on minikube: an online upgrade that ran a migration, a first sign-in that makes the person's gitdb account (00621), push and clone over HTTPS, gitdb fetching Hagane's keys inside the cluster. Runners: Hagane's side of autoscaling built (00292, 00472, 00473, 00550, [design](design/runner-autoscaling.md)); forge-operator's `HaganeRunnerScaleSet` is still on its branch `feat/hagane-runner-autoscaling`, unmerged. The scale set and agents' sandboxes (RuntimeClass, deadline, egress policy) were later merged into the Hagane PR (`feat/hagane`, R5). SPIFFE built 2026-12-30 (forge-operator `feat/hagane-spiffe`, its design `docs/design/hagane-spiffe.md`; Hagane 00860): the operator, scale sets and bot Users authenticate with JWT-SVIDs in place of token Secrets, with spire-controller-manager or an external SPIRE, and sandboxes get a SPIFFE identity and token files for providers' workload identity federation. Hagane's side: SVIDs over git, `HAGANE_SPIFFE_PRIVATE_HOSTS`, unbindable sandbox prefixes, `spiffe_scopes`, and a fix so an enterprise's SVIDs verify only with its own bundle. Left: the SPIRE trial on minikube (S6), landing, a real cluster beyond minikube |
| 4 | First-hour gaps: repo templates, stars, Mermaid, maths and CSV, language stats, live logs | Every other forge has each of these, and each is small. Templates are half built: the API takes `template` and ignores it | M in all, S each | Done |
| **Next** | | | | |
| 5 | Token policy per org, and rate limits per principal | Listed for v1. Agents make both matter sooner | M | Done: rate limits (00137), token policy (00145) and token approvals (00146); and notifying a token's owner of a decision in their inbox (00246) ([design](design/token-policy.md)) |
| 7 | Agent tasks: issue, run, pull request, cost and budget as one resource | GitHub's cloud agent and agentic workflows, and GitLab's Duo flows, made this table stakes in 2026. Ours is the governed version | L | Done ([agent tasks](design/agent-tasks.md)), decided 2026-12-24: Actions first with a claim API, four triggers, `agent/<login>/<n>` branches, enforced budgets. T1 (the resource and API, 00152), T2 (Actions dispatch and git push, 00155), T3 (assignment, mention and label triggers, follow-ups, the timeline, 00161), T4 (budgets and concurrency limits, 00162) and T5 (the SPA, tried in a browser); and `require_actions` (00170) |
| 8 | Check runs with annotations; test and coverage reports | CI and agents need somewhere to report more than pass or fail. GitHub's tools post check runs | M | Done: check runs, annotations and Actions jobs as check runs (00150, [design](design/check-runs.md)), annotations in the diff, and test and coverage reports with the changed lines' coverage (00166) |
| 6 | Planning: dependencies, sub-issues, issue types, custom fields, boards | The largest daily-use gap. GitHub and GitLab both have it, and imports from them will bring the data. First, decided 2026-12-24 | L | Done ([planning](design/planning.md)): sub-issues, blocks and related (PL1, PL2), projects (PL3, 00156), imports (PL7, 00157), the code graph (PL5, 00158), the SPA's table, board and roadmap (PL4, tried in a browser), and projects linked to repos with a board whose columns are edited on it (PL8, 00173). PL6 (GitHub's GraphQL projects API) skipped |
| 9 | Push rules: file size, paths, commit message pattern | GitLab and GitHub both have them. They fit the rules engine | S | Done: size, paths, extensions, path length, message and email patterns |
| 19 | Chat: threads on work, org and team channels, direct messages, and agents in them, with attachments | Proposed 2026-12-25. No other forge has it, and talking to an agent while it works is what Hagane's permissions make safe. After agent tasks (#7), decided | L | Done ([chat](design/chat.md)): threads on issues and pull requests, live (00169); org and team channels with members, invitations and moderation (00184); direct conversations, who may message you, and blocking (00185); retention, legal holds and purges (00186); attachments in channels and direct conversations (00201); chat in the inbox and email, `@channel` and `@here` (CH4, 00212); agents in threads and channels: task threads, mentions that start tasks, notices and budget notices (CH5, 00215, 00219, 00220); your Hagane conversation, routing to it and access announcements (CH4 part two, 00230, 00231). Exporting direct conversations for a legal hold is org export's E4 (00242) |
| **Before a first enterprise customer** | | | | |
| 10 | Emergency override: reason, time limit, audit | Decided for v1. Without it, a stuck rule means editing the rule | S | Done (00167, [design](design/emergency-override.md)): API, merge-box start, repo banner, timeline, enterprise list |
| 11 | Consistent backup and restore across Hagane, gitdb and S3 | A buyer's first question, and DORA evidence | M | Design agreed 2026-12-26 ([backup and restore](design/backup-restore.md)). Built (00200, 00210, 00211; gitdb 0045): hourly cuts across the four databases, checked against each database's base backups (WAL-G, pgBackRest or the archive's history files), `hagane backup status`, the RPO metric and alerts, deleted blobs and images kept for the 14-day window, `hagane restore save-tail` and `reconcile`, which signs everyone out, retires every key, replays security decisions and moves numbers past the lost ones, and `make restore-drill` (RPO 77 s, RTO 14 s on the demo) ([guide](guides/backup-restore.md)). Done |
| 12 | Full export of an org | The way out, which DORA customers must have | M | Design agreed 2026-12-27 ([org export](design/org-export.md)): one archive in Hagane's own documented format, everything but secrets, written by a job in parts, importable back as its test. E1 built (00232): the org, people, repos with bundles and LFS, issues and pull requests with everything in them, releases and attachments ([format](reference/export-format.md)). E2 built (00233): projects, chat, security, Actions settings and the opt-ins, the audit log with `hagane audit verify`, the SPA screen. E3 built (00241, gitdb's `ImportBundle`): an export brought into an empty org, uploaded or from this Hagane, people matched safely, what can't come over listed, the round trip tested. E4 built (00242): a legal hold's export of direct conversations, with a reason, audited. Both have SPA screens. An import also fetches an export from another Hagane's API or from its bucket (00264). E5 (00277): the everyday tables out and back in; outside connections left out, to connect again. Done |
| 13 | Clone and fetch auditing | Listed as a design-up-front item | M | Done (00139, gitdb 0044): gitdb's git access stream, LFS, registry and archive downloads, in a signals database anchored hourly, and to SIEMs as OCSF through the audit streams (00144). Security signals built on it: sightings and refusals (00151), findings and freezes with built-in rules (00159), your own security page, org and enterprise security pages with works-council mode (00174), refusals, sign-ins and findings in the audit streams (00181), custom detection rules with Sigma (00182), agents' trust boundary and fan-out limit (00183), and city geo with impossible travel. Step-up at the IdP, receiving OpenID SSF (CAEP, RISC) and opt-in DBSC done (00364–00366, [design](design/step-up-ssf-dbsc.md)); the SSF transmitter done too (00624) |
| 14 | SBOM export | Dependencies and advisories are there already | S | Done ([design](design/sbom.md)): CycloneDX 1.6 and SPDX 2.3 of a branch's dependencies, no migration. VEX (`getGraphVEX`, CycloneDX or OpenVEX, only reachable is exploitable) and declared licences (codeboard 00072) done too; licence policy built as licence compliance ([design](design/licence-compliance.md)) |
| 15 | The rest of SAML, and SSH certificates | Encrypted assertions, IdP-initiated sign-in and single logout are what IdP admins try first | S | Done (00178, 00179): encrypted assertions, signed requests, IdP-initiated sign-in (opt-in), single logout; enterprise-trusted SSH CAs, through gitdb's AddSSHCA ([design](design/saml-and-ssh-certificates.md)) |
| 16 | Licence, trademark search, support bundle, air-gapped install | Needed to ship at all | M | Decided 2026-12-27 ([shipping](design/shipping.md)): proprietary, with enforced offline licence keys; **changed 2026-12-30: Apache-2.0, and enforcement off unless `HAGANE_LICENCE_ENFORCE=1` (00870)**. Built: `LICENSE` in both repos and checked third-party notices (K0); licence keys with a 30-day trial, 30 days' grace and seats enforced on every provisioning path (K1, 00239); `hagane support bundle` (K3); `HAGANE_AIRGAPPED`, advisories from files, `airgap check` and `make airgap-bundle` (K4). Left: read-only on expiry (K2): M1 has landed and its `AddSource(maintenance.FromLicence, …)` is ready, but nothing in the server calls it yet (checked 2026-12-29), so an expired licence is reported and not enforced; counsel's trademark clearance search; the Kubernetes install (#3) |
| 17 | Several replicas, and caching in Valkey | Two background workers write duplicates when Hagane runs more than one replica, one of them into the audit chain. Git reads by commit are repeated by every worker and every replica | M | C1–C8 done ([caching](design/caching.md)): the replica fixes, a shared cache keyed by commit and blob ids, compare views and highlighting, trees, blame and languages, settings seen at once (00163), graph reads, Markdown and verifications, pollers woken by `NOTIFY` (00180), and credentials and repo metadata kept in each process and dropped by `NOTIFY` (C8, 00190) |
| 20 | Read-only maintenance mode, and a pre-flight upgrade check | A cell grows from one pod to many API, gitdb, registry and search pods, and today an upgrade means stopping, with nothing checked first | M | Design proposed 2026-12-27 ([maintenance and upgrades](design/maintenance-and-upgrades.md)); decided 2026-12-27; U1, M1, M2, U2 and M3 (gitdb's own read-only and GetVersion) built ([maintenance](guides/maintenance.md), [upgrading](guides/upgrades.md)); U3 (forge-operator) is phase H3 of forge-operator's Hagane driver, which deploys Hagane first; its Hagane part (H0: the release and CloudNativePG images, `HAGANE_GITDB_CA_FILE`, `setup-roles`, `maintenance status --json`) built |
| **Later, or when a customer asks** | | | | |
| 18 | Everything else below | | | |

## All the gaps

Who else has each one is in the [gap document](research/forge-gaps.md).

### Daily use

| Gap | Size | When |
|---|---|---|
| Follows | S | Done (D6, 00268): people follow people; a followed person's public activity in your feed, no counts on profiles ([everyday](design/everyday.md)) |
| Notebook rendering | S | Done (D7, 00269) ([everyday](design/everyday.md)) |
| Contributor and commit graphs | S | Done (D7, 00269) ([everyday](design/everyday.md)) |
| Issue dependencies and sub-issues | M | Done (#6) |
| Issue types and custom fields | M | Done (#6) |
| Project boards | M | Done (#6); agents could use them as work queues |
| Pinned issues, org-wide labels, saved replies, bulk edit, issue transfer, body edit history | S each | Done (D4, D5: 00265–00267); org labels are shared and live ([everyday](design/everyday.md)) |
| Iterations, roadmaps, time tracking | M | Done (D10, 00272–00273): org cadences that iteration fields follow, /estimate and /spend, milestone totals ([everyday](design/everyday.md)) |
| Wiki | M | Done (D8, 00270): `<repo>.wiki` in gitdb, cloned and pushed, edited in the browser as commits ([everyday](design/everyday.md)) |
| Pull and push mirrors | M | Done (D9, 00271); tried against a real gitdb, the remotes only as fakes ([everyday](design/everyday.md)) |
| Push rules | S | Done (#9); GitLab's "author is a known user" and branch name patterns aren't, though creation rules cover names |
| AGit (`refs/for/`) | M | Later; needs gitdb |
| Snippets, Pages, discussions, service desk | M each | When a customer asks |
| Confidential comments (P3) | S | Done (00193) |
| Release notifications, download counts | S | Done (D6, 00268) ([everyday](design/everyday.md)) |
| Translations | M | Plumbing done (D14): one catalogue for Go and the SPA, a pseudo-locale, every email and the SPA's shell through it; the rest of the SPA moves page by page, languages when a customer asks ([everyday](design/everyday.md)) |
| OAuth apps, for Woodpecker (T3) | M | OAuth apps done (00002): Hagane is an OpenID provider for Argo CD, tested with go-oidc ([guide](guides/oauth-apps.md)); Woodpecker itself untried ([tool compat §5](design/tool-compat.md)) |
| A CLI for users | M | Done (D13): `hags`, with `hagsd` the Codeboard client daemon renamed (Dan, 2026-12-27) [guide](guides/hags.md) |
| GraphQL | – | Never: REST and MCP are enough (decided 2026-12-24) |
| In-app chat, with attachments | L | Threads, channels, direct messages and retention done (#19); attachments everywhere (00201), agents in chat (CH5: 00215, 00219, 00220) and the inbox for chat (CH4: 00212, 00230, 00231) done |
| Planning updated live: boards, tables and roadmaps, with no CRDT (LD1) | S | Done (00238): a project's views reload when it, or an issue on it, changes, over the sync hub; not while you type in the page ([live documents](design/live-documents.md)) |
| Editing together (CRDTs): descriptions first, then repo files and the wiki | L | On hold (Dan, 2026-12-25). Yjs in the browser; on the server, our own Go code weighed against Yrs in wazero ([live documents](design/live-documents.md)) |
| Slack and chat notifications; Jira links | S each | Done (D11, D12: 00274–00276): autolinks, Slack incoming webhooks, a Slack app (unfurls, `/hagane`), Jira's development panel; Slack and Jira tried only against fakes ([everyday](design/everyday.md)) |

### Pull requests and Actions

| Gap | Size | When |
|---|---|---|
| Check runs with annotations, test and coverage reports | M | Done (#8: 00150, 00166) |
| Named approval rules, each with its own approvers | M | Done (00280, 00471): a repo's rules, with people and teams, counts, branches and paths, on top of the rulesets; org rules that repos inherit and can only add to; a configurable bar on pushers' approvals from push-time records; review requests to a rule's approvers when it first applies; the ruleset `pull_request` rule's `require_last_push_approval`, from the same push records (2026-12-28). Not in the org export yet ([design](design/approval-rules.md), [guide](guides/approval-rules.md)) |
| Pipeline graph; linting a workflow before the push | S each | Done: the run page draws jobs by `needs`; `lintWorkflow`, the web editor and `hags workflow lint` check a workflow with the runs' own parser; no warning on `git push` itself ([daily use §5](design/daily-use.md), [guide](guides/actions-lint.md)) |
| A deployments API for outside tools | S | Built (DP1, 00284): GitHub's deployments and statuses, protected as jobs' are; deleting one, and `/compat/github`, aren't ([deployments](design/deployments.md), [guide](guides/deployments.md)) |
| More triggers: create, delete, label, fork, checks | S | Done (00288): `create`, `delete`, `label`, `fork`, `check_run` and `check_suite`, with rerequesting a check run. Since 2026-12-28 a job's own token runs nothing on any event but the dispatches, and its pull requests' `pull_request` waits for approval, as on GitHub ([design](design/s4-actions.md) §4) |
| Workflow lockfiles | M | Built (00330): GitHub's `actions.lock`, read with GitHub's parser; onboarded workflows run their actions at the locked commits; `workflow_lockfile` is Require lockfile, as a ruleset rule ([design](design/workflow-lockfiles.md)). Left: composite actions' own actions, run-time reachability and id checks, whether Renovate updates the file |
| Environments: wait timers, custom protection rules | S | Built (DP1, 00284): timers up to 30 days; rules are the org's bots, asked by webhook, with timeouts; admins can't bypass them yet ([deployments](design/deployments.md)) |
| Runner autoscaling | M | Built (00292, [design](design/runner-autoscaling.md), [guide](guides/runner-autoscaling.md)): demand by label set (API and metrics), split between overlapping scale sets, registered with Hagane with a lease (00473, 00550), just-in-time one-job runners, removal only if idle, and the scaler's token rotating itself (00472); forge-operator's scale set is on its branch (#3). Tried only with both stock runners in tests, not on a cluster |
| Review apps, feature flags | M | When a customer asks |
| Artifacts on issues and pull requests: evidence attached by people, apps or agents, optionally to a commit, as GitHub's (GA on issues 2026-12-10, preview on PRs 2026-12-15) | M | Wanted (Dan, 2026-12-29), as a new artifact type rather than a view over check runs, reports and attestations. Designed 2026-12-29 as **Evidence** ([evidence](design/evidence.md)): GitHub's four types and API paths, every version kept with Hagane's own provenance for the audit window (`audit_retention_days`, or 13 months when unset), HTML in a script-less sandboxed frame, signed versions, and a `required_evidence` rule that forks can't meet (slices A1–A4, 00650–00653). A1 built (00650): the API on issues and pull requests, versions, restore, pruning, webhooks, export and `hags`. A2 built (00651): the SPA's Evidence section, tab and side panel, with versions, their diff, outdated commits and the signature's state, HTML in a frame sandboxed with no allow- tokens, and images through attachments, hidden as their version is. A3 built (00652): versions signed with the attestations key (always for jobs, agent tasks and agents, on request for people), the signature operations, `hags evidence verify`, checked with cosign. A4 built (00653): the `required_evidence` ruleset rule (named pieces, their writers from the base repo, signed and verified where asked) in the merge box, merging, the queue and auto-merge, the ruleset editor, and the reviewer agent's findings published as signed evidence, `Agent review`. Done |

### Moving to Hagane

| Gap | Size | When |
|---|---|---|
| M5: GitLab | M | Done (#2) |
| M6: Gitea and Forgejo | S | Built (00205): token connections, numbers kept, reviews and threads, timelines, reactions, dependencies, LFS; a fake server only |
| Bitbucket | M | Not planned (Dan, 2026-12-29), though Gitea 29 and Forgejo 17 both have one |
| Releases and wikis in imports | S each | Later. The wiki exists now (00270), but imports still skip wikis and releases |

### Artifacts

| Gap | Size | When |
|---|---|---|
| Registry R3 and R4: retention, collecting while running | M | Done (00228, 00229): retention off until set, org defaults, the collection window, and Hagane deleting unnamed blobs under leases; S3 unchecked |
| Signed attestations | M | Built (00331, [attestations](design/attestations.md)): SLSA provenance Hagane signs with its own key for jobs' and agents' pushes, a job's attest API, published keys; `cosign verify-attestation --key` tried |
| A dependency proxy | M | Built ([dependency proxy](design/dependency-proxy.md)): images from Docker Hub or any OCI registry (00332–00333), then npm, PyPI and Maven upstreams behind the org's registries, local names never served from upstream (00336) |
| npm, PyPI, Maven and the rest | L | npm, PyPI and Maven built on one core (00334, 00335, [packages](design/packages.md)); Dan asked 2026-12-27. Tried with real npm and pip; Maven and Gradle not yet. Others (NuGet, Cargo, RubyGems) when asked |

### Security

| Gap | Size | When |
|---|---|---|
| SBOM export | S | Done, with VEX and declared licences (#14) |
| Private vulnerability reports, repo advisories | M | Done ([design](design/security-advisories.md), 00340): private reporting (off by default), drafts with CVSS 3, CWEs and packages, collaborators, a private conversation, publishing with OSV records and a webhook event, the inbox. Left: a temporary private fork, feeding the code graph, mail, credits, CVSS 4.0 |
| Licence compliance | M | Done ([design](design/licence-compliance.md)): enterprise and org licence policies over SPDX expressions, a branch's report with CSV and JSON export, a pull request's licence changes in the merge box, and a `licence_compliance` ruleset rule that blocks merging a denied licence (00348). Left: the org export, webhooks, concluded licences |
| A security overview across an org | M | Done (00356, docs/design/security-overview.md): dependency, code scanning and secret alerts per org and enterprise, with trends; dismissing dependency and code alerts isn't built |
| Scanners of our own | L | Not planned; SARIF upload takes other tools' results |
| Compliance frameworks: rules bundled with a report of who meets them, as GitLab's (P; PCI DSS template U) | M | Wanted (Dan, 2026-12-29). Designed 2026-12-29 ([compliance frameworks](design/compliance-frameworks.md)): enterprise and org frameworks whose rule controls are enforced by their own rulesets (evaluate or active), setting, measure, external and attestation controls checked from events, violations from the audit log, a chain of custody and a signed auditor's package, templates for SOC 2, ISO 27001, PCI DSS, SSDF, DORA, NIS 2 and agent governance (slices F1–F5, 00720–00723) |
| Step-up at the IdP for risky actions; OpenID Shared Signals (SSF); device-bound sessions (DBSC) | S each | Done (00364–00366, [design](design/step-up-ssf-dbsc.md)); SSF transmitting done (00624) |
| Dependency-update pull requests | – | Never: Renovate, through `/compat/gitea` (decided 2026-12-24) |

### Enterprise and identity

| Gap | Size | When |
|---|---|---|
| Org policy on API tokens: scopes, lifetime, approval | S | Done (00145, 00146) |
| Rate limits per principal | S | Done (00137) |
| Emergency override | S | Done (00167, #10) |
| Backup and restore, full export | M | Done (#11, #12) |
| Clone and fetch auditing | M | Done (00139); security signals slice 1 |
| SAML's other parts; SSH certificates | S | Done (00178, 00179) |
| Admin impersonation, audited | S | Done (00500): read-only by default, acting behind `enterprise.impersonation.act`; the person is told; starting one needs a passkey and a step-up ([design](design/impersonation-and-abuse.md)) |
| User blocking, abuse reports | S | Blocking done, for direct messages (00185); abuse reports done (00501): routed to maintainers or admins, with hidden comments and org blocks; blocking and suspending need a passkey ([design](design/impersonation-and-abuse.md)) |
| Storage quotas per org | S | Done (00510): one limit over every kind, instance and enterprise defaults and org overrides, refused at pushes and uploads, owners warned in the inbox; changing limits needs a passkey; git sizes wait on a gitdb RPC ([design](design/org-quotas-and-health.md)) |
| An admin health and stats page | S | Done (00511): Enterprise settings › Health, getEnterpriseHealth; gitdb's nodes and quorum wait on a gitdb RPC |
| Audit log as Iceberg tables | M | Done (00521, 00850): the customer's S3, GCS or Azure storage, static keys or web identity, with per-object SSE-KMS, a Cloud KMS key or an encryption scope; `signals` (git access among them) and `security_findings` tables, which a shred rewrites too; Glue or REST catalogs kept at Hagane's pointer; hosted tables in Hagane's bucket, read through its own Iceberg REST catalog with vended read-only credentials; forge-operator's `spec.audit`; changing it needs a passkey and a step-up ([design](design/audit-iceberg-and-shred.md)) |
| Crypto-shred of a user's audit trail | S | Done (00520): a key per person, under the enterprise's own KEK when it has one, refused under legal hold; two-person with passkeys; copies, streams and the lake follow ([design](design/audit-iceberg-and-shred.md)) |
| Customers' own keys (AWS, GCP, Azure KMS) | M | Done (00530–00531, [design](design/customer-kms.md)): an enterprise's KEK in AWS KMS, Cloud KMS, Key Vault or OpenBao wraps per-org DEKs for sealed fields, blobs and audit shred keys; fails closed; removing it is two-person. Only AWS (LocalStack) and OpenBao were run; GCP and Azure only against fakes. Left: SSH lock, registry blobs, gitdb |
| Second factor for admins: passkeys, the two-person rule | M | Done (00540): composed with step-up at the IdP ([design](design/passkey-admin-approval.md)) |
| FIPS builds, residency cells, usage metering | L | Later, for government, SaaS and billing |
| Local accounts with passkeys, for installs without an IdP | M | LA1 built ([design](design/local-accounts.md), 00628): the `local` provider, invitations (API and `hagane local-account`), passkey sign-in, enrolment and step-up, policy `on`/`off` (and `owners` as owners-only); LA2 built (00629): passwords with TOTP, recovery codes, `local_credentials`, the Postgres failure counter; LA3 built (00630): break-glass owners, at most 3, every sign-in told and signalled, 8-hour sessions; LA5 built (00631): the People list, disable, enable and delete, inactivity notices; LA4 (forge-operator) left |
| Read replicas in other regions | L | Later; gitdb replicates with a quorum |
| LDAP | – | Never: the IdP does it |

### Agents

| Gap | Size | When |
|---|---|---|
| Agent tasks on a schedule, as Copilot Automations have | S | Decided (Dan, 2026-12-29): no new trigger; an `on: schedule` workflow that makes tasks covers it. Worth a guide that shows how |
| Agent tasks | L | Done (#7) |
| Concurrency and budget limits per agent and org | M | Done (00162) |
| A built-in reviewer agent | M | Built (00470, 00543, [reviewer agent](design/reviewer-agent.md)): a repo's review agent gets a task for each pull request when it's ready, and after new commits if the repo asks; `hagane-reviewer` runs it from a shipped `on: agent_task` workflow, on Claude (API, Bedrock, Vertex, Foundry) or OpenAI (and Azure OpenAI), through the runner's model gateway when it has one, and posts a comment review. Its image builds and carries its notices. Tested only against fakes. Its model key can now be a granted Actions secret (00600) |
| Outside agents with their own identity (workload authorization grants) | L | All four slices built (00187, 00188, 00191, 00192), with the SPA. Left: trying it against a real Managed Agents organization, which needs Anthropic's beta access ([WAG](design/wag.md#trying-it-with-claude-managed-agents)) |
| Hiding chosen files from agents, in the API and MCP | M | Built (00460, gaps closed in 00541 and 00542): [agent-hidden-files](design/agent-hidden-files.md) |
| Allowlists of models and providers | S | Built (00450): an org's list of `provider/model` entries, narrowed per agent; a usage report naming another model ends the task; jobs get the list in `HAGANE_ALLOWED_MODELS` and their OIDC token, for agentgateway to enforce ([agent models](design/agent-models.md)). The agentgateway recipe was tried against agentgateway 1.8.1 with fake providers (2026-12-28); never on a cluster's gateway or a real provider |
| Chosen Actions secrets and variables for agent runs | S | Built (00600, [agent secrets](design/agent-secrets.md)): none by default; the org's Actions policy file grants them by name (`agent_secrets`, `agent_variables`), narrowed to agents, workflows and environments; enforced in `hagane_task_inputs`; each job's names recorded. Tested with the Actions rig and a fake runner only |

## Built, but not tried for real

| What | What has been checked |
|---|---|
| Reusable workflows and `lfs: true` checkouts on a real runner | Tried on the demo's forgejo-runner (2026-12-27): inputs, outputs and an LFS file arrive whole. The job image needs `git-lfs`, as GitHub's runners have |
| The workflow run page | Looked at in headless Chromium on the demo (2026-12-27); steps now carry their workflow names (00263) |
| LFS files on Garage, Ceph and the cloud stores, and direct S3 transfers (00127) on AWS | MinIO and a directory only |
| The GitHub App flow and an import from a real GitHub org | A fake server only |
| Imports from a real GitLab (token, OAuth, epics), Gitea or Forgejo | Fake servers only |
| "Possible duplicates" with the real embedding model | 14 made-up issues |
| Repo templates and language stats against gitdb | Tried on the demo's gitdb (2026-12-27): languages right; making a repo from a template failed there and is fixed |
| Following a job's log while a real runner writes it | Tried on the demo (2026-12-27): each poll by cursor brings only the new lines |
| SAML's encrypted assertions, IdP-initiated sign-in and single logout with Okta, Entra ID, ADFS or Keycloak | crewjam's IdP in tests only. The provider page was looked at in headless Chromium (2026-12-27) with Keycloak's own metadata: it reads it, makes Hagane's key, and sends signed requests. No sign-in against Keycloak: Hagane takes only https IdP URLs, and the demo's Keycloak is plain http |
| SSH certificates from Vault, Teleport or step-ca | Certificates the tests sign, over gitdb's SSH; the page not looked at in a browser |
| Mermaid inside the SPA | Tried in the SPA on the demo, in headless Chromium (2026-12-27), with maths |
| The first-hour screens: templates, stars, CSV, languages, live logs | Stars, the run page, CSV, Mermaid and maths looked at in headless Chromium on the demo (2026-12-27); stars also through the API for each visibility |
| gitdb's hardware soak, game day and benchmarks | Open, by the architecture's §2 |

## Closed since 2026-12-23

| Gap | Migration |
|---|---|
| SAML sign-in, SP-initiated | 00120 |
| GitHub imports: mapping people, whole orgs, syncing, LFS files (M4) | 00121 |
| OCI registry: push and pull, permissions, quota, audit (R1) | 00122 |
| The part of Gitea's API that Renovate, Argo CD, Flux and forgejo-release call; API tokens as git passwords | 00123 |
| Your own settings in one place, and sessions you can sign out of | 00124 |
| Protected environments and deployment approvals | 00125 |
| Registry pages and API, provenance, deletion, agents' tags (R2) | 00126 |
| LFS files straight to and from S3 (L2) | 00127 |
| Prometheus metrics, health and readiness on an operations listener; worker and gitdb traces; example alerts | 00132 |
| Repo templates: a new repo from a template's files | 00133 |
| Stars, stargazers and your own stars | 00134 |
| CSV and TSV files as tables; a repo's languages; following a job's log as it's written | – |
| Maths in Markdown as MathML from the server; Mermaid diagrams in a sandboxed frame | – |
| Rate limits per principal, shared in Valkey; enterprise budgets, exemptions and audit | 00137 |
| Token policy per org and enterprise: lifetime and scopes, enforced at each use | 00145 |
| Push rules: file size, restricted paths and extensions, path length, commit message and email patterns | – |
| Token approvals: an org's owners approve people's tokens for it | 00146 |
| Sub-issues, blocks and related issues; issue types and custom fields (PL1, PL2) | 00140, 00141 |
| Security signals: sightings, refusals and places; findings, freezes and the built-in rules | 00151, 00159 |
| Check runs: an output and annotations, mirrored as commit statuses; Actions jobs as check runs, annotated by their workflow commands | 00150 |
| Projects with fields, views and workflows; planning in imports and in the code graph | 00156–00158 |
| Projects in the SPA: table, board and roadmap | – |
| Check annotations in a pull request's and a commit's diff, at their lines | – |
| Agent tasks: assignment, mention and label triggers; budgets and concurrency limits; the SPA | 00161, 00162 |
| Caching in Valkey: results, compare views, trees, blame, languages, settings, graph reads, Markdown (C1–C6) | 00163 |
| Test and coverage reports on check runs: JUnit's counts and failures; Cobertura, LCOV and Go coverage by line; a pull request's changed lines' coverage | 00166 |
| Emergency override: a person with enterprise.overrides.write bypasses a repo's rulesets for up to 4 hours, for a reason on a thread; audited, on the timeline, org owners told | 00167 |
| SBOM export: CycloneDX and SPDX of a branch's dependencies | – |
| Your own security page: your signals, sightings and findings | – |
| Chat's threads on issues and pull requests, followed live (CH1) | 00169 |
| Agent tasks that must run on Actions (`require_actions`) | 00170 |
| Projects linked to repos, many to many, with a repo's Projects tab; a board's columns edited on it, with limits and hidden columns | 00173 |
| Org and enterprise security pages, and works-council mode | 00174 |
| SAML: encrypted assertions, signed requests, IdP-initiated sign-in, single logout | 00178 |
| SSH certificates from CAs an enterprise trusts, limited to orgs, for people only | 00179 |
| Background pollers woken by `NOTIFY` across replicas (cache C7) | 00180 |
| Security signals in the audit streams: refusals, sign-ins and findings | 00181 |
| Custom detection rules, a test runner for them, and Sigma | 00182 |
| Agents' trust boundary: a run that read untrusted content and someone's private data can't write wider than that data's owner without approval; a fan-out limit | 00183 |
| City geo, a world map of sign-ins, and impossible travel | – |
| Chat: org and team channels; direct messages and blocking; retention, legal holds and purges (CH2, CH3, CH6) | 00184–00186 |
| Outside agents by workload authorization grant: trusted issuers, agents and bots bound to them, 15-minute `wag` tokens, OAuth metadata; `auth.grant` signals and four grant rules; workspace bindings with owners' approval; the SPA. Tried only against a fake issuer, never Managed Agents | 00187, 00188, 00191, 00192 |
| Credentials and repo metadata kept in each process for up to 30 seconds, dropped by `NOTIFY hagane_auth` on any change (cache C8) | 00190 |
| Chat attachments in channels and direct conversations: their own quotas, kept by holds | 00201 |
| Deployments from outside tools, with statuses, GitHub's shape; environments' wait timers and protection rules (bots, by webhook) | 00284 |
| Workflows on `create`, `delete`, `label`, `fork`, `check_run` and `check_suite`; rerequesting a check run; `check_run.*` and `check_suite.completed` events | 00288 |
| Chosen Actions secrets and variables for agent runs, granted by the org's Actions policy file | 00600 |
| Pull request permissions cover a pull request's issue side (comments, labels, assignees, reactions), with `repo.pulls.triage`, as on GitHub | 00570, 00620 |
| A person's gitdb account made at sign-in or at their first git token, not only by SCIM | 00621 |

Earlier closures are in the git history of this file.

## To decide

1. **The first customer:** a prospect who needs a registry or a particular import source changes this order.

Decided 2026-12-29, from the [forge gaps](research/forge-gaps.md): evidence on work is a new artifact type; agent tasks on a schedule reuse scheduled workflows, not a new trigger; compliance frameworks are wanted; Bitbucket imports aren't planned.

Decided 2026-12-27: workflow lockfiles are GitHub's format (`.github/workflows/actions.lock`, as `gh actions-lock` writes it), not pinning through the trusted-workflow policy, so repos from GitHub and the tools that write GitHub's lockfiles work here too.

Decided 2026-12-24: planning comes before agent tasks; the API stays REST and MCP, with no GraphQL; dependency updates are Renovate's job, through `/compat/gitea`.

Decided earlier: teams nest and orgs don't (2026-12-23), and LDAP stays with the IdP (inventory, 2026-12-20).
