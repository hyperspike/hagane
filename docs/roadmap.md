# Gaps and roadmap (2026-12-23)

What Hagane still lacks, and a proposed order for building it. It covers what Gitea and Forgejo have ([gaps](research/gitea-forgejo-gaps.md)), what enterprises ask for ([gap analysis](research/enterprise.md)) and what our own designs left for later.

**Method.** Each item was looked for in the spec, server, migrations and SPA of `main` at 8100ccec. "Missing" means nothing was found there. The code was read, not run. The order and sizes are proposals, not decisions.

**Size** compares the items with work already done: **S** is one slice, like LFS over SSH; **M** is a few slices, like collaboration; **L** is a stage of its own, like Actions.

## In what order

| # | Item | Why here | Size | State |
|---|---|---|---|---|
| **Now** | | | | |
| 1 | Try what only tests have covered ([below](#built-but-not-tried-for-real)) | Faults here would hit the first users, and it's cheap | S | Not started |
| 2 | Importers M4: mapping people, whole orgs, syncing, LFS files | Nobody can move an org over without it | M | Built (00121) |
| 3 | forge-operator driver for Hagane | Runners, the cache's settings and agents' sandboxes are set up by hand until then | M | Not found in forge-operator |
| **Next** | | | | |
| 4 | Importers M5: GitLab | The second source, agreed 2026-12-23. Internal notes need confidential comments (P3) | M | [Designed](design/importers.md) |
| 5 | OCI registry R1 and R2 | Shows which agent, run and commit built an image | L | [R1](design/registry.md) built (00122): push and pull, permissions, quota, audit. R2 built (00126): pages, provenance, deletion, agents' pushes |
| 6 | Protected environments and deployment approvals | Listed for v1. Change control for deployments, on the rules engine | M | On main (00125) |
| 7 | Token policy per org, and rate limits per principal | Listed for v1. Agents make both matter sooner | M | Missing |
| 8 | Agent tasks: issue, run, pull request, cost and budget as one resource | Nothing else on the list sets Hagane apart as much | L | Missing |
| 9 | LFS direct transfers (L2) | Large files skip Hagane. Matters with size, not for a first customer | S | [Built](design/lfs.md) (00127) |
| **Before a first enterprise customer** | | | | |
| 10 | Emergency override: reason, time limit, audit | Decided for v1. Without it, a stuck rule means editing the rule | S | Missing |
| 11 | Consistent backup and restore across Hagane, gitdb and S3 | A buyer's first question, and DORA evidence | M | Missing as one procedure |
| 12 | Full export of an org | The way out, which DORA customers must have | M | Missing (the audit log exports) |
| 13 | Clone and fetch auditing | Listed as a design-up-front item | M | Missing |
| 14 | SBOM export | Dependencies and advisories are there already | S | Missing |
| 15 | Licence, trademark search, support bundle, air-gapped install | Needed to ship at all | M | Open |
| **Later, or when a customer asks** | | | | |
| 16 | Everything else below | | | |

## All the gaps

### Daily use

| Gap | Gitea / Forgejo | Size | When |
|---|---|---|---|
| Issue dependencies | Both have it | S | Later |
| Pinned issues, org-wide labels, body edit history | Both have them | S each | Later |
| Project boards | Both have them | M | Later; agents could use them as work queues |
| Wiki | Both have it | M | Later; a repo plus Markdown |
| Mermaid and maths in Markdown | Both have them | S | Later |
| Pull and push mirrors of repos | Both have them | M | Later; imports already fetch through gitdb |
| A REST API that Gitea's tools can call | Gitea's is what they call | M | Built for Renovate, Argo CD, Flux and forgejo-release ([design](design/tool-compat.md)). Woodpecker, which needs OAuth apps, when someone asks |
| API tokens as git passwords | Both have it | S | Built, with the above |
| Release notifications, download counts | Counts, both | S | Later |
| Confidential comments (P3) | Neither | S | With importers M5 |
| Translations | Both have many | M | Later; no i18n plumbing found in the SPA, though the architecture called for it from day one |
| Pages | Neither built in | M | Later |

### Moving to Hagane

| Gap | Size | When |
|---|---|---|
| M4: mapping, whole orgs, syncing, LFS | M | Built (00121) |
| M5: GitLab | M | Next |
| M6: Gitea and Forgejo | S | After M5 |
| Releases and wikis in imports | S each | Later; releases now have somewhere to go (00110) |

### Artifacts

| Gap | Size | When |
|---|---|---|
| Registry R1: push and pull, permissions, quota, audit | M | Done (00122) |
| Registry R2: pages, provenance, deletion, agents' pushes and promotion | M | Done (00126) |
| Registry R3 and R4: retention, collecting while running | M | Later |
| Signatures and attestations | M | After R2 |
| npm, PyPI, Maven and the rest | L | When a customer asks (decided 2026-12-23) |
| LFS direct transfers (L2) | S | Done (00127) |

### Enterprise and security

| Gap | Size | When |
|---|---|---|
| Protected environments and deployment approvals | M | On main (00125, 2026-12-23): required reviewers (people and teams), no self-review, deployment refs, environment secrets and variables, an environment OIDC subject; no wait timers or custom protection rules |
| Org policy on API tokens: scopes, lifetime, approval | S | Next |
| Rate limits per principal | S | Next |
| Emergency override | S | Before a first customer |
| Backup and restore, full export, clone auditing, SBOM export | M | Before a first customer |
| Admin impersonation, audited | S | Later |
| SAML | M | On main (00120, 2026-12-23): SP-initiated sign-in from the IdP's metadata; not encrypted assertions, artifacts, IdP-initiated sign-in or single logout |
| Audit log as Iceberg tables | M | When a customer's SIEM pulls; streams already push |
| Crypto-shred of a user's audit trail | S | Later |
| Customers' own keys (AWS, GCP, Azure KMS) | M | Later; OpenBao works now |
| FIPS builds, residency cells, usage metering | L | Later, for government, SaaS and billing |
| Passwords with WebAuthn, for installs without an IdP | M | Later |

### Agents

| Gap | Size | When |
|---|---|---|
| Agent tasks | L | Next |
| Concurrency and budget limits per agent and org | M | With agent tasks |
| Hiding chosen files from agents, in the API and MCP | M | Later |
| Allowlists of models and providers | S | Later |

## Built, but not tried for real

| What | What has been checked |
|---|---|
| Reusable workflows and `lfs: true` checkouts on a real runner | Tests only |
| The workflow run page | Tests only; not looked at in a browser |
| LFS files on AWS S3, Garage, Ceph and other cloud stores, direct transfers included | MinIO and a directory only; a store that doesn't check uploads is found at startup |
| The GitHub App flow and an import from a real GitHub org | A fake server only |
| "Possible duplicates" with the real embedding model | 14 made-up issues |
| gitdb's hardware soak, game day and benchmarks | Open, by the architecture's §2 |

## Closed since 2026-12-22

| Gap | Migration |
|---|---|
| `merge_group` workflows, users' API tokens, GitHub's and Gitea's webhook formats | 00089, 00097, 00098 |
| Collaboration: references, notifications, templates, attachments, email | 00102, 00103, 00105–00107 |
| Confidential issues | 00104 |
| SSH keys and deploy keys | 00108 |
| Reusable workflows, web editing, releases, more triggers, source archives | 00109, 00110, 00114 |
| GitHub imports: git, issues, pull requests, whole orgs, people, LFS files | 00111, 00113, 00118, 00121 |
| Git LFS, over HTTPS and SSH, and straight to S3 | 00115, 00119, 00127 |
| Secret scanning, IP allowlists | 00116, 00117 |
| Dependency graphs and advisories | – |

## To decide

1. **The first customer:** a prospect who needs GitLab imports or a registry changes this order.

Nested orgs won't be built: teams nest instead (decided 2026-12-23).
