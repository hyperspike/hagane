# Forgejo feature inventory (spike 1)

Status: **first pass, 2026-12-20**. Reference: **Forgejo v17.0.4** (`v17.0/forgejo` @a616122, which includes the 2026-12-17 security patches). Paths are relative to the Forgejo tree.

This spike maps everything Forgejo does onto Hagane, deciding for each feature whether it's **v1**, **later** (wanted, deferred), **never** (replaced by a different design), or owned by **another component** (gitdb, the registry, Codeboard, the operator, the IdP). The deep dives cover the three areas with the most behaviour to get right:
- [pull-requests.md](pull-requests.md): PRs, reviews, merging, protection, auto-merge, AGit, CODEOWNERS, statuses.
- [actions.md](actions.md): workflows, triggers, trust, secrets, tokens, the runner protocol, artifacts.
- [identity-permissions.md](identity-permissions.md): the permission algorithm, teams, visibility, tokens, OAuth2, auth sources, quotas.

## Size of what we're replacing

| Surface | v17.0.4 |
|---|---|
| REST API | **512 operations / 331 paths**. By tag: repository 201, user 80, organization 69, issue 69, admin 51, misc 14, activitypub 11, notification 7, package 6, settings 4. |
| Web UI routes | **603** (`routers/web/web.go`). The web UI does much more than the API. `routers/web/repo` alone is 18.2k LOC. |
| DB tables | **128** registered models. The heaviest are `models/issues` (16 tables, 12.8k LOC), `repo` (19), `actions` (15), `user` (12), `auth` (12) and `git` (9). |
| Services | **44 packages**. The largest by LOC: repository 8.8k, migrations 8.5k, actions 6.6k, webhook 6.3k, auth 6.0k, packages 5.8k, pull 4.9k, notify 3.9k. |
| Migrations | Three generations: `gitea_migrations` 11.3k LOC, `forgejo_migrations_legacy` 2.0k, `forgejo_migrations` 2.5k. **None of it carries over.** |
| Notifier events | 55 methods in `services/notify/notifier.go`. These form the starting catalogue for our event outbox. |
| Cron tasks | 34 (`services/cron`) |
| Package formats | 25 (`routers/api/packages`) |
| Webhook targets | 12 (`services/webhook`) |
| Migration sources | 10 (`services/migrations`) |

## Domain map

The **Stage** column is the build stage from the architecture architecture §6.

### Identity, orgs and permissions
| Feature | Forgejo reference | Verdict | Stage | Notes |
|---|---|---|---|---|
| Users, profiles, emails, avatars | `models/user`, `services/user`, `routers/api/v1/user` | v1 | S2 | Users come from the IdP via OIDC. Emails are read from the IdP's claims. |
| OIDC login | `services/auth/source/oauth2` | v1 | S2 | The only v1 login method. |
| Local passwords, 2FA (TOTP, WebAuthn) | `models/auth/twofactor.go`, `webauthn*` | later | – | Optional, for installs without an IdP. |
| LDAP, PAM, SMTP and "remote" sources | `services/auth/source/*` | **never** | – | The IdP handles these. |
| IdP group → team, admin and restricted mapping | `source_group_sync.go` | v1, **via SCIM Groups** (plus OIDC claims) | S2 | Privileged config, so every change is audited. |
| **SCIM 2.0 provisioning** | – (not in Forgejo) | **v1, new** | S2 | Users and Groups. Deprovisioning revokes sessions and tokens immediately. |
| **Audit log** | – (Forgejo has none; anvil derives one) | **v1, new** | S2 | Append-only, hash-chained, SIEM streaming, `x-audit` in the spec. See architecture architecture §4.9. |
| Org security policy (SSO enforcement, token policy, IP allowlists) | – | **v1, new** | S2–S3 | Enterprise. |
| Reverse-proxy auth | `services/auth/method/reverseproxy.go` | never | – | OIDC only. |
| Orgs, teams, team units, members | `models/organization`, `routers/api/v1/org` | v1 | S2 | The Owners team becomes a flag, not a name. |
| Permission algorithm | `models/perm/access/repo_permission.go` | v1 | S2 | Rebuilt as **one live function** used by every surface. See identity-permissions.md. |
| Visibility (public, limited, private) | `modules/structs/visible_type.go` | v1 | S2 | **`internal` visibility is in** (enterprise-tenant RLS predicate). Collaborators **don't** bypass private owner visibility (decided). |
| Restricted users | `models/user` | v1 | S2 | |
| Personal access tokens and scopes | `models/auth/access_token*.go` | v1 | S2 | Every request carries a scope; there are no scope-less paths. |
| Repo-limited tokens | `services/authz` | v1 | S2 | Bots depend on them. |
| Bots and agents | – (not in Forgejo ≤17) | **v1, new** | S2 | First-class principal kinds with an owner, on-behalf-of attribution, and policy limits (architecture architecture §4.9). |
| SPIFFE / workload identity | `models/auth/authorized_integration.go` | v1 | S2 | First-class, with an API. Keep "claim rules before JWKS fetch" and "JWKS host = issuer host". |
| OAuth2 provider (third-party apps) | `models/auth/oauth2.go`, `routers/web/auth/oauth.go` | v1-late | S3 | S256 only, exact redirect matching, refresh-token reuse detection. |
| SSH keys, SSH certificates and principals | `models/asymkey` | v1 | S2 | Verified by the gitdb router through the AuthzProvider. |
| Deploy keys | `models/asymkey/ssh_key_deploy.go` | v1 | S2 | |
| GPG and SSH commit signature verification | `models/asymkey/*_object_verification.go` | **v1-late** | S3 | Promoted for enterprise: `RequireSignedCommits`. |
| Instance signing key (signed merges) | `services/asymkey` | later | – | Requires gitdb-side signing or a signer callback. |
| User blocking | `services/user/block.go` | later | – | Needed for SaaS. |
| Follow, star, watch | `models/user/follow.go`, `models/repo/star.go`, `watch.go` | v1 (star, watch), later (follow) | S3 | |
| Moderation and abuse reports | `models/moderation` | later | – | Needed for SaaS. |
| Quotas | `models/quota` | later | – | Needed for SaaS. Keep the subject hierarchy; fix the edge semantics. |
| Captchas (hCaptcha, reCAPTCHA, mCaptcha, Turnstile) | `modules/{hcaptcha,recaptcha,mcaptcha,turnstile}` | never | – | The IdP handles registration. |

### Repositories and code
| Feature | Forgejo reference | Verdict | Stage | Notes |
|---|---|---|---|---|
| Create, delete, rename, transfer, archive, visibility | `services/repository/{create,delete,transfer}.go` | v1 | S2 | Transfers respect blocks once blocking exists. |
| Units and per-repo unit config | `models/unit`, `models/repo/repo_unit.go` | v1 | S2 | Drop the Admin-lowering quirk of the "writable by all" wiki default. |
| Forks, including sync-fork | `services/repository/fork.go`, `sync_fork.go` | v1 | S3 | gitdb object pools. |
| Templates (generate from a repo) | `services/repository/generate.go`, `template.go` | later | – | |
| Adopt unmanaged repos | `services/repository/adopt.go` | **never** | – | There are no local repos. |
| Topics, languages, flags, redirects, avatars | `models/repo/{topic,language_stats,repo_flags,redirect,avatar}.go` | v1 | S2–S3 | Language stats come from gitdb `RepositoryService.Languages`. |
| Code browser: tree, blob, raw, media, history, commit view | `routers/web/repo/{view,commit,…}.go` | v1 | S2 | gitdb Tree, Blob and Commit services, with composite RPCs. Raw files are served from the user-content origin. |
| Blame | `routers/web/repo/blame.go` | v1 | S2 | gitdb `BlameService`. |
| Compare and diff | `services/gitdiff`, `routers/web/repo/compare.go` | v1 | S3 | gitdb `DiffService`. |
| Archives (zip, tar.gz) | `services/repository/archiver` | v1 | S3 | gitdb `ArchiveService`. |
| Branches and tags (list, create, delete) | `services/repository/branch.go`, `routers/api/v1/repo/{branch,tag}.go` | v1 | S2 | |
| Protected branches and tags | `models/git/protected_*.go` | v1 | S2–S3 | Enforced in the gitdb PolicyHook, per ref. See pull-requests.md. |
| Web edit, upload, delete, cherry-pick, diffpatch | `services/repository/files/*` | v1 (edit, upload, delete), later (cherry-pick, diffpatch) | S3 | gitdb `OperationService.CommitFiles`. diffpatch was the 15.0.6 and 15.0.9 RCE. Only implement it on gitdb, never with `git apply` in the forge. |
| Commit graph, contributors, code frequency, activity | `services/repository/{gitgraph,contributors_graph}.go`, `routers/web/repo/activity.go` | later | – | Some of this may come from Codeboard co-change data. |
| Markup: Markdown | `modules/markup/markdown` | v1 | S2 | Rendered and sanitized on the server (see ui-security.md). |
| Markup: Org mode, CSV, asciicast, console | `modules/markup/*` | later | – | |
| Markup: external renderers (exec) | `modules/markup/external` | **never** | – | Runs arbitrary commands. |
| `.editorconfig`, issue and PR templates, `FUNDING`, licence and gitignore templates | various | v1 (templates), later (rest) | S3 | |
| Pull mirrors | `services/mirror` | v1-late | S3 | gitdb fetch. |
| Push mirrors | `models/repo/pushmirror.go` | later | – | A worker driven by `StreamRefUpdates`. |
| LFS | `services/lfs` | v1-late | S3 | S3 with presigned URLs, served from the user-content origin. Quota later. |
| Wiki | `services/wiki` | v1 (repo plus markdown) | S3 | Writes go through `CommitFiles`. |
| Releases and attachments | `services/release`, `services/attachment` | v1 | S3 | Assets on S3, served from the user-content origin. |
| Migrations (import from GitHub, GitLab, Gitea, Forgejo, …) | `services/migrations` (10 sources) | later | S5 | Forgejo, Gitea and GitHub first. |
| Code search | `modules/indexer/code` (bleve, Elasticsearch, zoekt) | later | – | Codeboard's `graph_grep` and symbol search first; zoekt if needed. |
| Repo indexer stats, `repo_indexer` | `modules/indexer/stats`, `models/repo/repo_indexer.go` | v1 | S2 | Language stats only, from gitdb. |

### Issues and collaboration
| Feature | Forgejo reference | Verdict | Stage | Notes |
|---|---|---|---|---|
| Issues: create, edit, close, comments, content history | `models/issues/{issue,comment,content_history}*.go`, `services/issue` | v1 | S3 | |
| Labels (repo and org), milestones, assignees | `models/issues/{label,milestone,assignees}.go` | v1 | S3 | |
| Reactions, mentions, cross-references | `models/issues/{reaction,issue_xref}.go`, `modules/references` | v1 | S3 | |
| Dependencies, pin, lock | `models/issues/{dependency,issue_lock}.go` | v1 | S3 | Dependencies block merges. |
| Time tracking, stopwatches | `models/issues/{tracked_time,stopwatch}.go` | later | – | |
| Projects (boards) | `models/project`, `services/project` | later | – | Agents can use them as work queues. |
| Issue search | `modules/indexer/issues` | v1 | S3 | Postgres full-text search. |
| Notifications (in-app) | `models/activities`, `services/uinotification` | v1 | S3 | Driven by the outbox. |
| Mail notifications | `services/mailer` | later | – | |
| Activity feed, RSS/Atom, heatmap | `services/feed`, `routers/web/feed` | later | – | |
| External tracker and external wiki units | `models/unit` | later | – | |

### Pull requests and review
| Feature | Forgejo reference | Verdict | Stage | Notes |
|---|---|---|---|---|
| PRs (GitHub flow, forks) | `services/pull` | v1 | S3 | See pull-requests.md. |
| Reviews, review comments, requests, dismissals, outdated detection | `models/issues/review*.go`, `services/pull/review.go` | v1 | S3 | Enforce self-approval and last-pusher rules in the service layer. |
| Merge styles (merge, rebase, rebase-merge, squash, ff-only, manual) | `services/pull/merge*.go` | v1 | S3 | gitdb OperationService (`Replay` for rebase). The head SHA is mandatory. |
| Mergeability checks, conflict files | `services/pull/{check,patch}.go` | v1 | S3 | gitdb ConflictService. |
| Commit statuses and required checks | `models/git/commit_status*.go` | v1 | S3 | Keep "base repo statuses only". |
| CODEOWNERS | `models/issues/pull.go` | v1 | S3 | **Anchored regexes** (decided, Forgejo semantics). Feeds review tiers. |
| Auto-merge | `services/automerge` | v1 → becomes the **merge queue** | S5 | SHA-pinned and cancelled on push. |
| Merge queue | – | **v1, new** | S5 | On gitdb speculative merges (architecture §5). |
| Review tiers | – | **v1, new** | S5 | Codeboard blast radius. |
| AGit flow (`refs/for/*`) | `services/agit` | later | – | Agents use **forks** by default (decided). AGit is an option later, once per-ref write checks are in place. |
| Maintainer edits | `CanMaintainerWriteToBranch` | v1 | S3 | Re-checked on every push. |
| Update branch (merge or rebase base into head) | `services/pull/update.go` | v1 | S3 | |
| WIP prefixes, PR templates | `models/issues/pull.go`, `routers/web/repo/pull.go:75` | v1 | S3 | |

### Actions and CI
| Feature | Forgejo reference | Verdict | Stage | Notes |
|---|---|---|---|---|
| Runner protocol (`runner.v1`, connect-rpc) | `routers/api/actions/runner`, actions-proto v0.8.0 | v1 | S4 | Diff against gitea-runner's proto first. |
| Workflow parsing (act fork, `forgejo/runner/v13`) | `modules/actions` | v1 (import the library) | S4 | |
| Triggers and event filters (16 events) | `services/actions/notifier*.go` | v1 | S4 | Driven by the outbox. |
| Fork-PR trust and approval | `services/actions/trust.go` | v1, with the **trusted-workflow policy** | S4 | |
| Secrets and variables | `services/actions/secret.go`, `models/actions/variable.go` | v1 | S4 | Gate variables for fork PRs. |
| Automatic job token | `repo_permission.go:143` | v1, **redesigned** | S4 | Read by default; `permissions:` enforced. |
| Runtime JWT and OIDC ID tokens | `services/actions/auth.go`, `routers/api/actions/{id_token,oidc}.go` | v1 | S4 | GitHub-compatible claims. |
| Artifacts v3 and v4 | `routers/api/actions/artifacts*.go` | v1 (v4), later (v3) | S4 | Signed URLs; blobs on S3. |
| Cache | runner-side | n/a | – | Lives in the runner. |
| Logs, summaries, outputs | `modules/actions/log.go` | v1 | S4 | Logs on S3, not dbfs. |
| Schedules, dispatch, concurrency, reruns, badges | `services/actions/*` | v1 | S4 | |
| Ephemeral runners | `services/actions/cleanup.go` | v1 | S4 | |
| Woodpecker integration | (forge-operator CRD) | keep via the compat surface | – | Needs OAuth2 and webhooks. |

### Integrations and platform
| Feature | Forgejo reference | Verdict | Stage | Notes |
|---|---|---|---|---|
| Webhooks: Forgejo, Gitea and GitHub shapes | `services/webhook/{default,general}.go` | v1 | S3 | One consumer of the outbox. |
| Webhooks: Slack, Discord, Matrix, MS Teams, Telegram, DingTalk, Feishu, WeCom, Packagist, SourceHut builds | `services/webhook/*` | later | – | |
| Org and user webhooks, system webhooks | `routers/api/v1/{org,user,admin}/hook*.go` | v1 | S3 | |
| Packages (25 formats) | `services/packages`, `routers/api/packages` | **registry service** | post-v1 | architecture §4.8. OCI first. |
| ForgeFed / ActivityPub, nodeinfo | `services/federation`, `routers/api/v1/activitypub` | later | – | |
| Pages | – | later | – | From the user-content origin. |
| Admin: users, orgs, repos, runners, system notices, config view | `routers/web/admin`, `routers/api/v1/admin` | v1 (minimal) | S2–S4 | Most config lives in the operator CRDs, not in an admin UI. |
| Admin: doctor, queues, monitor, cron UI | `services/doctor`, `modules/queue` | never | – | New ops model (metrics, the operator). |
| Gitea API compat shim | – | open decision | – | architecture §8. |
| MCP | (gitea-mcp, external) | **v1, generated from the spec** | S5 | |
| Explore pages, sitemap | `routers/web/explore` | v1 (explore repos and orgs), later (sitemap) | S3 | |
| i18n | `options/locale`, `modules/translation` | v1 plumbing, English only | S2 | New strings, not copied. |
| Health check, metrics | `routers/web/healthcheck`, `modules/metrics` | v1 | S2 | |

### Cron tasks (34) → the new design
| Forgejo task | Becomes |
|---|---|
| `git_gc_repos`, `repo_health_check`, `delete_missing_repos`, `reinit_missing_repos`, `check_repo_stats`, `resync_all_sshkeys`, `resync_all_sshprincipals`, `archive_cleanup`, `delete_repo_archives`, `gc_lfs` | **gitdb** (maintenance, archives) or not needed (no `authorized_keys` file) |
| `update_mirrors` | Forge mirror worker |
| `cleanup_actions`, `delete_old_actions`, `stop_zombie_tasks`, `stop_endless_tasks`, `cancel_abandoned_jobs`, `cleanup_offline_runners`, `start_schedule_tasks`, `transfer_lingering_logs`, `actions_action_user` | Forge Actions workers |
| `cleanup_hook_task_table` | Outbox retention |
| `deleted_branches_cleanup` | Not needed: `ref_log` is the history |
| `rebuild_access_table` | **Not needed**: permissions are computed live |
| `rebuild_issue_indexer` | Not needed: Postgres FTS |
| `sync_external_users` | IdP sync (SCIM or OIDC claims) |
| `delete_inactive_accounts`, `delete_generated_repository_avatars`, `delete_old_system_notices`, `remove_resolved_reports`, `cleanup_packages` | Forge housekeeping (registry for packages) |
| `update_checker`, `update_migration_poster_id` | Not needed |

## Gaps this inventory adds to the plan
1. **More gitdb RPCs** (from pull-requests.md):
   - `Replay` (rebase)
   - patch-id / diff identity (stale reviews)
   - `BlameReverse` (outdated comments)
   - `ChangedPaths`
   - `ListNewCommits` (signing)
   - `ListAncestryMerges` (manual-merge detection)
   - cross-repo object availability for fork `refs/pull/N/head`
2. **gitdb PolicyHook carries PR-merge context.** The pusher, deploy key and "this is a server merge for PR N" are needed so merge-time checks run correctly, replacing Forgejo's environment-variable hand-off.
3. **Per-ref write enforcement on every push path.** Forgejo lowers `receive-pack` to a Read check at the door and relies on the hook.
4. **The event catalogue.** Start from the 55 notifier methods, plus Actions events, plus gitdb ref events. That becomes the outbox schema and the webhook payload set in the spec.
5. **Design fixes to carry into the spec** (each linked in the deep dives):
   - mandatory head SHA on merge;
   - auto-merge pinned and cancelled on push;
   - official status computed at merge time;
   - self-approval and last-pusher rules in the service layer;
   - `permissions:` enforced, with a read-only default job token;
   - variables gated for forks;
   - hashed registration tokens;
   - S256-only PKCE;
   - exact redirect matching;
   - a single live permission function;
   - Owners as a flag.

## Decisions (2026-12-20)
- **CODEOWNERS:** anchored regexes, the Forgejo semantics.
- **Collaborators bypassing private org visibility:** **no.** Org membership is required.
- **Internal repo visibility:** first answered **no** (it would blur RLS). **Reversed:** now **yes**, because the enterprise is the RLS tenant (see enterprise.md).
- **AGit vs forks for agents:** either works; **forks** by default, matching current practice.
- **Instance-admin `force_merge` and protection bypasses:** **emergency override.** Audited, reason required, time-boxed, owners notified, never for bots.
- **Added:** enterprise client book. **Audit, security controls, SCIM + OIDC, and first-class bots and agents are v1** (architecture architecture §4.9).

## Deep dives
All done (2026-12-20):
- [pull-requests.md](pull-requests.md)
- [actions.md](actions.md)
- [identity-permissions.md](identity-permissions.md)
- [repos-code.md](repos-code.md)
- [issues.md](issues.md)
- [events.md](events.md), which holds the event catalogue starting shape and the webhook redesign

Enterprise gap analysis: [../enterprise.md](../enterprise.md).

What Gitea, Forgejo, GitLab and GitHub have that Hagane lacks, and the reverse (2026-12-24): [../forge-gaps.md](../forge-gaps.md).

**Changes the enterprise analysis makes to this map:**
- **Protected branches and tags become the layered rules engine.**
- **Importers move to v1.**
- **Soft delete replaces hard-delete cascades** (repos, issues, comments).
- **The permission algorithm gains custom roles over a permission catalogue.**
- **The Owners team becomes a built-in role.**

## Next
- Spike 2 (spec toolchain) on **repos and branches**, now including:
  - the enterprise/org tenant model;
  - a permission catalogue entry per operation;
  - `x-audit` and `x-agent`;
  - soft delete.
