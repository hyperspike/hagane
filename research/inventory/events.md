# Inventory: events, webhooks and activity (Forgejo v17.0.4)

Paths are relative to Forgejo v17.0.4. This is the starting point for the new forge's **event catalogue** (README §4.5). The audit catalogue is separate (see `enterprise.md`).

## Event sources and consumers
`services/notify/notifier.go` defines **52** `Notifier` methods. Nine consumers register:

| Key | Consumer | Path |
|---|---|---|
| W | webhooks | `services/webhook/notifier.go` |
| A | Actions triggers | `services/actions/notifier.go` |
| M | mail | `services/mailer/notify.go` |
| U | UI notifications | `services/uinotification/notify.go` |
| F | activity feed | `services/feed/action.go` |
| I | indexer | `services/indexer/notify.go` |
| AM | auto-merge | `services/automerge/notify.go` |
| MR | push mirrors | `services/mirror/notifier.go` |
| DEB | Debian packages | `services/packages/debian/notifier.go` |

Notifier calls run **after commit and aren't transactional**, so events can be lost on a crash. The outbox fixes this.

| Notifier method | Webhook event → action (payload, `modules/structs/hook.go`) | Consumers |
|---|---|---|
| AdoptRepository | – | I |
| CreateRepository / MigrateRepository | `repository` → created | W, A, F (create), I (migrate) |
| DeleteRepository | `repository` → deleted | W, I |
| ForkRepository | `fork` (plus `repository` created for the fork owner) | W, A, F |
| RenameRepository / TransferRepository | – | F only |
| RepoPendingTransfer | – | M, U |
| NewIssue | `issues` → opened | W, A, M, U, F, I |
| IssueChangeStatus | `issues` / `pull_request` → closed / reopened | W, A, M, U, F, I |
| DeleteIssue | **no webhook** | I |
| IssueChangeTitle / IssueChangeContent | → edited with `changes.{title,body}.from` | W, A, I (+ M, U for title) |
| IssueChangeRef | – | I |
| IssueChangeAssignee | `issue_assign` / `pull_request_assign` → assigned / unassigned | W, A, M, U, I |
| IssueChangeLabels / IssueClearLabels | `issue_label` / `pull_request_label` → label_updated / label_cleared | W, I (+ A for labels) |
| IssueChangeMilestone | `issue_milestone` / `pull_request_milestone` → milestoned / demilestoned | W, A, I |
| NewReaction / DeleteReaction | **no implementations** | – |
| NewPullRequest | `pull_request` → opened | W, A, M, U, F, I |
| MergePullRequest / AutoMergePullRequest | `pull_request` → closed (merged=true) | W, M, U, I (+ A for auto) |
| PullRequestSynchronized | `pull_request_sync` → synchronized | W, A |
| PullRequestReview | `pull_request_review_{approved,rejected,comment}` → reviewed | W, A, M, U, F, AM |
| PullRequestReviewRequest | `pull_request_review_request` → review_requested / removed | W, A, M, U |
| PullRequestChangeTargetBranch | `pull_request` → edited (`changes.ref.from`) | W, A |
| PullRequestCodeComment / PullRequestPushCommits | – | M, U |
| PullReviewDismiss | – | M, U, AM |
| Create / Update / DeleteComment | `issue_comment` / `pull_request_comment` → created / edited / deleted | W, A, I (+ M, U, F for create) |
| New / Edit / DeleteWikiPage | `wiki` → created / edited / deleted | W, A |
| NewUserSignUp | – | M (admin) |
| New / Update / DeleteRelease | `release` → published / updated / deleted | W, A (+ M, F for new) |
| PushCommits / SyncPushCommits | `push` | W, A, F, I, MR |
| CreateRef / SyncCreateRef | `create` | W, A, F |
| DeleteRef / SyncDeleteRef | `delete` | W, A, F |
| PackageCreate / PackageDelete | `package` → created / deleted | W, A (+ DEB) |
| ChangeDefaultBranch | – | A, I |
| WorkflowRun* (attempt, status, completed) | `workflow_run_{blocked,cancelled,failure,running,skipped,success,waiting}` | W |
| WorkflowJob* | `workflow_job_*` plus `action_run_{failure,success}` (failure, recover, success) | W, M |

- **41 webhook event types** are defined (`modules/webhook/type.go`).
- **Event selection:** PushOnly, SendEverything or ChooseEvents, stored as booleans on the hook. One flag covers all review sub-types.
- **Headers:** `X-*-Event` collapses sub-types (for example `issue_*` → `issues`, and `*_comment` → `issue_comment`). `X-*-Event-Type` carries the raw sub-type.
- **GitHub-compatible push fields:** `ref`, `before`, `after`, `compare_url`, `commits[]` (`added`, `removed`, `modified`, `verification`), `total_commits`, `head_commit`, `repository`, `pusher`, `sender`.

**Gaps that emit no webhook:** DeleteIssue, reactions, rename and transfer (they reach the feed only), member and team changes, branch protection, star and watch, and all user, org, admin and security events. **The new forge covers these in the outbox catalogue, and the audit log covers security events.**

## Push computation (`routers/private/hook_post_receive.go`, `services/repository/push.go`)
1. Post-receive batches about 30 refs. An empty repo's first branch becomes its default.
2. The batch goes on the `push_update` queue.
3. **Tags:**
   - New: PushCommits (head commit only), then CreateRef.
   - Deleted: PushCommits (zero), then DeleteRef.
   - Release rows are synced afterwards.
4. **New branch:** up to 10 commits (`CommitsBeforeLimit`), then CreateRef.
5. **Updated branch:** `CommitsBeforeUntil(old)` (no limit), plus force-push detection. Then `UpdateIssuesCommit` (keywords) and `AddTestPullRequestTask` (PR sync).
6. **Compare URL:** falls back to the first commit's parent, then the default branch.
7. **Branch delete:** DeleteRef, then close the PRs on that branch.
8. **Webhook payloads** truncate commits to `PAYLOAD_COMMIT_LIMIT=15`. `total_commits` stays the real count.

**In the new forge**, gitdb's `StreamRefUpdates` (`ref_log`) replaces post-receive. A forge worker turns each ref update into push, create and delete events, plus PR sync, keyword handling and release sync.

## Webhook delivery semantics
- **Fan-out** (`PrepareWebhooks`):
  - Active repo hooks, plus owner (user or org) hooks, plus **system hooks** (every repo).
  - "Default" hooks are templates copied into new repos.
- **Per-hook filters:**
  - The event is enabled.
  - Non-native types skip zero-commit pushes.
  - The branch filter is a gobwas glob on the bare branch name, for push, create and delete only. An invalid glob means the hook is not sent.
- **Storage:**
  - Each delivery is a `hook_task` row: a UUID plus the payload. PayloadVersion 2 stores the event and formats it when sending.
  - The full request and response (headers and body) are stored.
- **Queue and send:**
  - The `webhook_sender` queue is unique by task. It is refilled from undelivered rows at start.
  - `MarkTaskDelivered` is atomic, giving **at-most-once delivery, with no automatic retries**. Any 2xx counts as success. `last_status` is updated.
  - **Redelivery** copies the row under a new UUID. **Test** sends a fake push.
- **Transport:**
  - `DELIVER_TIMEOUT` is 5 seconds; the queue holds 1000.
  - Optional `SKIP_TLS_VERIFY`.
  - `PROXY_URL` plus `PROXY_HOSTS`, with the allowlist still applied.
- **Methods:**
  - Native hooks: POST JSON, POST form (`payload=`) or **GET** (`?payload=`).
  - Matrix uses PUT.
  - An optional Authorization header is stored encrypted and shown masked.
- **Signatures:**
  - `X-{Forgejo,Gitea,Gogs}-{Delivery,Event,Event-Type,Signature}` (hex HMAC-SHA256).
  - `X-GitHub-*`, `X-Hub-Signature` (sha1) and `X-Hub-Signature-256`.
  - The MAC is over the exact body bytes. **With no secret, the signature headers are sent empty.**
- **Retention:** the `cleanup_hook_task_table` cron keeps 168h, or the last 10 per hook. Undelivered rows are never cleaned.
- **Formatters** (`shared/payloader.go`): Slack, Discord, Matrix, MS Teams, Telegram, DingTalk, Feishu, WeCom, Packagist, SourceHut Builds (GraphQL), Gogs.

## Activity feed (`models/activities/action.go`)
27 ActionTypes:
- **Repo:** create_repo, rename_repo, transfer_repo, star_repo, watch_repo, commit_repo
- **Issues:** create_issue, comment_issue, close_issue, reopen_issue
- **PRs:**
  - create_pull_request, merge_pull_request, close_pull_request, reopen_pull_request
  - comment_pull, approve_pull_request, reject_pull_request
  - pull_review_dismissed, pull_request_ready_for_review, auto_merge_pull_request
- **Refs:** push_tag, delete_tag, delete_branch
- **Mirrors:** mirror_sync_push, mirror_sync_create, mirror_sync_delete
- **Releases:** publish_release

The feed is denormalised, filtered for reads by visibility, fanned out per watcher, and caps commits at `UI.FeedMaxCommitNum`. It is distinct from notifications (per-user inbox) and webhooks (outbound and configurable).

## Security items (design inputs)
- **SSRF:**
  - `ALLOWED_HOST_LIST` defaults to `external`. It is checked in the dialer's `Control` hook against the resolved IP on every connection, which covers redirects and rebinding. **Keep this.**
  - Also handle IPv6-mapped addresses and proxies.
- **GET hooks** put payloads in URLs, so they end up in logs. **Drop GET.**
- **Secrets:**
  - The HMAC secret is stored in plaintext.
  - Target tokens (Telegram, Matrix, SourceHut) sit in URLs or metadata.
  - Stored request bodies are visible to hook admins.
  - **New forge:** secrets are encrypted with per-org keys (README §4.9) and redacted in the delivery history.
- **Signatures:**
  - Today: plain HMAC with no timestamp, so replays are possible, and SHA1 is still sent.
  - **New forge:**
    - Standard Webhooks style, signing `id.timestamp.body` with key rotation.
    - `X-Hub-Signature-256` as a compatibility mode.
    - No SHA1.
    - Refuse hooks without a secret, or at least flag them.
- **Payload leakage:**
  - Repos are serialised with **Owner** permission. **System hooks receive every private repo's events.**
  - Commit author and committer emails and file paths are included.
  - Private issue bodies are sent verbatim.
  - No permission re-check happens at delivery.
  - **New forge:**
    - Payloads are built with a fixed, documented field set per event.
    - Who may create org-wide and system hooks is decided by policy.
    - Hook creation and changes are audited.
    - Optional data minimisation per hook (no bodies, no emails).
- **Delivery:**
  - Today: at-most-once, with no retries.
  - **New forge:**
    - At-least-once from the outbox.
    - Exponential retry with a cap.
    - A dead-letter state, visible in the UI and API.
    - Idempotency through the delivery ID.

## New-forge event catalogue: starting shape
- **Domains:**
  - `repo.*`, `ref.*` (push, create, delete, from gitdb)
  - `issue.*`, `pull.*`, `review.*`, `comment.*`, `label.*`, `milestone.*`
  - `release.*`, `wiki.*`, `actions.run.*`, `actions.job.*`
  - `package.*` (registry)
  - `member.*`, `team.*`, `protection.*`/`ruleset.*`
  - `agent.task.*`, `mergequeue.*`, `reviewtier.*`
  - `star.*`, `watch.*`
- **Schema:**
  - Each event has a schema in the OpenAPI spec (`components/schemas/Event*`).
  - A delivery ID and a sequence.
  - The actor, plus **on-behalf-of** for agents.
  - A tenant (enterprise) and org id for RLS.
- **Consumers** use the same stream: Actions, webhooks, notifications and mail, feed, search indexing, Codeboard ingest, forge-operator, and SIEM through the audit stream.
