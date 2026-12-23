# Gitea and Forgejo: feature gaps (2026-12-22)

This compares Hagane with Gitea and Forgejo in both directions: what they lack that Hagane can win on, and what they have that Hagane lacks.

What is left to build, and in what order, is in the [roadmap](../roadmap.md).

**Compared:**
- Gitea 28.5.0, plus what has merged for the unreleased 29.0.0;
- Forgejo 17.0.4;
- Hagane `main` at 9dcc2136.

**Method:** release notes, Gitea's own comparison table, both issue trackers, and Hagane's spec and code. Hagane's code was read, not run.

**How far to trust it:**
- 👍 counts favour old issues. Forgejo's issues were ranked by comments, not 👍.
- "Not found" means a tracker search returned nothing, not that the feature is known to be absent.

## Main points

1. **Gitea is closing the gap faster than our docs assume.** The [inventory](inventory/README.md) follows Forgejo only.
   - A native merge queue [merged on 2026-11-26](https://github.com/go-gitea/gitea/pull/40431) for v29, whose [release checklist is open](https://github.com/go-gitea/gitea/issues/41070).
   - v28 [added audit logging, bot account management and deploy tokens](https://github.com/go-gitea/gitea/releases/tag/v28.0.0).
2. **Hagane's merge queue couldn't use Hagane's own Actions** (see below). Fixed on 2026-12-22.
3. **Hagane leads on governance and trails on daily use.** When this was written, notifications, cross-references, templates, web editing, releases and importers were all missing; since then all are built, importers for GitHub's repos, issues and pull requests so far.

## What they lack

| Gap | Gitea | Forgejo | Hagane |
|---|---|---|---|
| Merge queue | Merged for v29 | [Open request](https://codeberg.org/forgejo/forgejo/issues/5102) | Built |
| Audit log | v28: [off by default, written after the change commits](https://github.com/go-gitea/gitea/pull/38189) | [Open request](https://codeberg.org/forgejo/forgejo/issues/6982) | Built: same transaction, hash-chained, anchored, SIEM streams |
| SCIM | Not found | [Open PR](https://codeberg.org/forgejo/forgejo/pulls/13080) | Built |
| Org-wide branch rules | [Paid edition](https://about.gitea.com/products/gitea-enterprise/) | Not found | Built: enterprise, org and repo rulesets |
| Resolving conflicts in the browser | [No](https://docs.gitea.com/installation/comparison) | Not found | Built |
| Review suggestions | [Open request, 63 👍](https://github.com/go-gitea/gitea/issues/14765) | Not checked | Built |
| Nested groups | [Top open request, 263 👍](https://github.com/go-gitea/gitea/issues/1872) | [Open request](https://codeberg.org/forgejo/forgejo/issues/12873) | Nested teams built (00014), as on GitHub; nested orgs won't be (decided 2026-12-23) |
| Confidential issues | [Open request, 188 👍](https://github.com/go-gitea/gitea/issues/3217) | [Open request](https://codeberg.org/forgejo/forgejo/issues/4944) | Built (00104) |
| Secret scanning | Not found | [Open request](https://codeberg.org/forgejo/forgejo/issues/3721) | Built (00116), with push protection |

[Gitea Enterprise](https://about.gitea.com/products/gitea-enterprise/) also sells SAML, IP allowlists and dependency scanning. Hagane has IP allowlists (00117), and no SAML yet. Dependency graphs and OSV advisories landed on 2026-12-23 (7ca33d53), fetched only once a repo's admin turns that on.

## What Hagane lacks

### Fix first

All three were fixed on 2026-12-22.

**1. The merge queue didn't run Hagane Actions.** `merge_group` workflows now run on every candidate, for whoever queued it, and a required `CI / test (pull_request)` is met there by `CI / test (merge_group)`. The base's required workflows gate the batch too (00089).

**2. Users couldn't create API tokens.** They now do, at `/settings/tokens`: scoped, always expiring, and made only from a signed-in session (00097).

**3. Webhooks sent only Hagane's own JSON.** A hook's `format` can now be `github` or `gitea` (00098). This covers tools that only receive webhooks, such as Argo CD. Renovate, Argo CD, Flux and forgejo-release also call Gitea's REST API: Hagane serves the part they use at `/compat/gitea` (`docs/design/tool-compat.md`). Woodpecker needs OAuth sign-in too, which isn't built. Commits in a push don't list their changed files yet.

### Needed for daily use

Collaboration was here too, and is built ([design](../design/collaboration.md)): closing keywords and cross-references (00102), notifications and mentions (00103), issue and PR templates (00105), attachments (00106) and email (00107).

Access was here too, and is built: users' SSH keys and repos' deploy keys, over gitdb's SSH door (00108, with gitdb's 0043). Users' GPG and SSH signing keys came earlier (00051).

| Area | Missing |
|---|---|
| Migration | Importers from GitLab, Gitea and Forgejo; whole orgs from GitHub ([design](../design/importers.md)). GitHub's repos, issues and pull requests are built (00111, 00113, 00118) |

Creating and editing files in the browser and releases (00110) are built ([design](../design/daily-use.md)), as are reusable workflows and step summaries (00109), Git LFS (00115, 00119, 00127, [design](../design/lfs.md)), source archives, and workflows for issues, comments, other runs and `repository_dispatch` (00114). For comparison, reusable workflows run as separate jobs since [Forgejo 15](https://forgejo.org/2026-04-release-v15-0/) and [Gitea 1.27](https://blog.gitea.com/release-of-1.27.0/). Job summaries came with Gitea 1.27 and [Forgejo 17](https://forgejo.org/2026-10-release-v17-0/).

### Can wait

- Issue dependencies, pins, org-wide labels and body edit history
- Project boards and wiki
- Pull and push mirrors
- Mermaid and maths in rendered Markdown
- Packages: already planned as a separate service

## Recommended order

1. The three "fix first" items (done).
2. Notifications, with mentions and cross-references, since they share the same parsing.
3. Importers. Without them nobody can move to Hagane. GitHub first, then GitLab. They depend on confidential issues and on changes in gitdb (decided 2026-12-23).
4. Reusable workflows, web editing and releases (done).

**Decided 2026-12-23: nested teams, not nested orgs.** Teams nest up to 8 deep within an org, and a team's members hold the repo roles of the teams above it. Their reviews count as those teams' too (00101); ruleset bypass stays with a team's direct members. The hierarchy stays enterprise > org > repo, because nested orgs would complicate tenancy, permission inheritance and URLs. The cost is GitLab's subgroups: folders of repos with their own admins.

**Positioning.** A merge queue won't set Hagane apart once Gitea 29 ships. Lead with:
- agent governance: agents as principals, approvals, trusted-workflow policy;
- provable audit;
- review tiers from the code graph;
- stacked pull requests.

## Open questions

1. Nested groups: nest orgs, nest teams, or neither? (Teams, which were already built.)
2. Should confidential issues be a flag on an issue, or a separate security-report flow? (A flag, as in GitLab, decided 2026-12-23: [design](../design/confidential-issues.md).)
3. Which webhook shape comes first, GitHub's or Gitea's? (Both were built.)
4. Should the inventory track Gitea as well as Forgejo from now on?
