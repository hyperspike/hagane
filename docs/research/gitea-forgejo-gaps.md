# Gitea and Forgejo: feature gaps (2026-12-22)

This compares Hagane with Gitea and Forgejo in both directions: what they lack that Hagane can win on, and what they have that Hagane lacks.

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
2. **Hagane's merge queue can't use Hagane's own Actions** (see below). This is the first thing to fix.
3. **Hagane leads on governance and trails on daily use.** Notifications, cross-references, templates, web editing, releases and importers are all missing.

## What they lack

| Gap | Gitea | Forgejo | Hagane |
|---|---|---|---|
| Merge queue | Merged for v29 | [Open request](https://codeberg.org/forgejo/forgejo/issues/5102) | Built, except native CI |
| Audit log | v28: [off by default, written after the change commits](https://github.com/go-gitea/gitea/pull/38189) | [Open request](https://codeberg.org/forgejo/forgejo/issues/6982) | Built: same transaction, hash-chained, anchored, SIEM streams |
| SCIM | Not found | [Open PR](https://codeberg.org/forgejo/forgejo/pulls/13080) | Built |
| Org-wide branch rules | [Paid edition](https://about.gitea.com/products/gitea-enterprise/) | Not found | Built: enterprise, org and repo rulesets |
| Resolving conflicts in the browser | [No](https://docs.gitea.com/installation/comparison) | Not found | Built |
| Review suggestions | [Open request, 63 👍](https://github.com/go-gitea/gitea/issues/14765) | Not checked | Built |
| Nested groups | [Top open request, 263 👍](https://github.com/go-gitea/gitea/issues/1872) | [Open request](https://codeberg.org/forgejo/forgejo/issues/12873) | **Missing** |
| Confidential issues | [Open request, 188 👍](https://github.com/go-gitea/gitea/issues/3217) | [Open request](https://codeberg.org/forgejo/forgejo/issues/4944) | **Missing** |
| Secret scanning | Not found | [Open request](https://codeberg.org/forgejo/forgejo/issues/3721) | **Missing** (planned, enterprise.md) |

[Gitea Enterprise](https://about.gitea.com/products/gitea-enterprise/) also sells SAML, IP allowlists and dependency scanning. Hagane has none of the three yet; IP allowlists are planned (architecture §4.9).

## What Hagane lacks

### Fix first

**1. The merge queue doesn't run Hagane Actions.** Three things stop it:
- `merge_group.checks_requested` is written with no actor (`00047_merge_queue.sql`), and `triggerEvent` ignores events that have none (`internal/server/actions.go`);
- `triggerEvent` and `matches` (`internal/actions/detect.go`) have no `merge_group` case anyway;
- a job's status context ends in its event, so a required `CI / test (pull_request)` would not be met by a candidate's `CI / test (merge_group)`.

Nothing posts a status on the candidate commits, so an entry whose required check comes from Hagane Actions should time out and leave the queue. External CI that listens for the event and posts statuses is unaffected. A fix also has to decide the run's trust level and actor (probably whoever queued the entry). A fix was in progress on the `forge-compat-gaps` branch on 2026-12-22.

**2. Users can't create API tokens.** The spec's `bearer` scheme mentions personal tokens, but no operation makes one. `createGitToken` is for git only; bots and agents do have tokens. Scripts and CLIs therefore have to act as a bot.

**3. Webhooks send only Hagane's own JSON.** The architecture README (§4.2) promises Gitea- and GitHub-shaped payloads for Argo CD, Woodpecker and Renovate. `internal/webhook` sends the `Event` shape, with only the `X-Hub-Signature-256` header in GitHub's style.

### Needed for daily use

| Area | Missing |
|---|---|
| Collaboration | Notifications, mentions, email; closing keywords and cross-references; issue and PR templates; attachments |
| Code | Creating and editing files in the browser (the git layer already has `CommitFiles`); releases; LFS; archives |
| Access | Users' SSH keys and deploy keys |
| Migration | Importers from Forgejo, Gitea and GitHub |
| Actions | Reusable workflows (`uses:` on a job is refused); triggers for issues, releases, `workflow_run` and `repository_dispatch`; showing step summaries, which are stored but not served |

For comparison, reusable workflows run as separate jobs since [Forgejo 15](https://forgejo.org/2026-04-release-v15-0/) and [Gitea 1.27](https://blog.gitea.com/release-of-1.27.0/). Job summaries came with Gitea 1.27 and [Forgejo 17](https://forgejo.org/2026-10-release-v17-0/).

### Can wait

- Issue dependencies, pins, org-wide labels and body edit history
- Project boards and wiki
- Pull and push mirrors
- Mermaid and maths in rendered Markdown
- Packages: already planned as a separate service

## Recommended order

1. The three "fix first" items.
2. Notifications, with mentions and cross-references, since they share the same parsing.
3. Importers. Without them nobody can move to Hagane.
4. Reusable workflows, then web editing and releases.

**Decide soon: nested groups.** It is the top open request on Gitea by 👍, and it affects tenancy, permission inheritance and URLs, so it gets harder to add later. Hagane's hierarchy is enterprise > org > repo.

**Positioning.** A merge queue won't set Hagane apart once Gitea 29 ships. Lead with:
- agent governance: agents as principals, approvals, trusted-workflow policy;
- provable audit;
- review tiers from the code graph;
- stacked pull requests.

## Open questions

1. Nested groups: nest orgs, nest teams, or neither?
2. Should confidential issues be a flag on an issue, or a separate security-report flow?
3. Which webhook shape comes first, GitHub's or Gitea's?
4. Should the inventory track Gitea as well as Forgejo from now on?
