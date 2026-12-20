# Inventory: issues and collaboration (Forgejo v17.0.4)

Paths are relative to Forgejo v17.0.4.

## Issue core
- **Numbering:** issues and PRs share one sequence per repo (a PR is an `issue` row with `is_pull`).
  - The counter table `issue_index` is updated by an upsert in the same transaction as the insert (`models/db/index.go`, `issue_index.go`).
  - Numbers are never reused, and a recalculation path exists.
- **Permissions:**
  - **Create:** Issues reader, repo not archived, and the poster not blocked by the repo owner (`services/issue/issue.go:33`).
    - Labels, milestone, assignees and deadline set at creation are **silently dropped** unless the creator is a writer (`routers/api/v1/repo/issue.go:703-720`). **The new forge returns 403 instead.**
  - **Edit:** title, body, ref and state need a writer, **or the poster while unlocked**. Assignees, milestone and deadline need a writer. An `updated_at` override needs the owner or a site admin (`req_edit_issue.go`).
  - **Close** is refused while blocking dependencies are open.
  - **Delete:** repo admin only.
- **Delete cascade** (`services/issue/issue.go:171-310`):
  - It is a hard delete of history, comments, labels, dependencies, assignees, notifications, reactions, watches, time, project links, attachments, the PR row, and the ref-comments pointing at the issue.
  - **The new forge uses soft delete, an audit record and legal-hold awareness** (see enterprise.md).
- **Pinning:** repo admin only, ordered, capped at `MaxPinned=3`, with issues and PRs pinned separately.
- **Locking:**
  - Writers only, with a reason from `LockReasons` ("Too heated, Off-topic, Spam, Resolved").
  - While locked, only writers can comment, react or edit.
- **Templates:**
  - Location: `ISSUE_TEMPLATE` or `issue_template` in the root, `.forgejo`, `.gitea`, `.github`, `.gitlab` or `docs` (`services/issue/template.go`).
  - Markdown with front matter, or YAML forms.
    - Field types: markdown, textarea, input, dropdown, checkboxes.
    - Validation: `id`, `label`, `required`.
    - `visible: [form|content]` per field.
  - `config.yml` sets `blank_issues_enabled` and `contact_links`.
- **Content history** (`models/issues/content_history.go`):
  - Every body edit is kept, at most 20 revisions, and readable by anyone who can read the issue.
  - Soft delete of a revision is allowed for the owner, writers, the poster or the revision's author.
  - **A secret that was edited out stays readable.** The new forge adds an admin hard-purge, which is audited.

## Comments and timeline
- **Comments:**
  - **Create:** reader access, the issue unlocked (or the doer is a writer), the repo not archived, and the doer not blocked by the poster or the repo owner (`services/issue/comments.go:50`).
  - **Edit and delete:** the poster or a writer. Edits record history and neutralise old cross-refs.
- **Reactions:** from `UI.Reactions` (default `+1 -1 laugh hooray confused heart rocket eyes`) plus custom emoji. The lock rule applies.
- **Attachments:** at most 5 files, with quota. The repo must not be archived.
- **CommentType** (`models/issues/comment.go:67-124`). These are the timeline event catalogue:

  | # | Type | # | Type |
  |---|---|---|---|
  | 0 | Comment | 1 | Reopen |
  | 2 | Close | 3 | IssueRef |
  | 4 | CommitRef | 5 | CommentRef |
  | 6 | PullRef | 7 | Label |
  | 8 | Milestone | 9 | Assignees |
  | 10 | ChangeTitle | 11 | DeleteBranch |
  | 12 | StartTracking | 13 | StopTracking |
  | 14 | AddTimeManual | 15 | CancelTracking |
  | 16 | AddedDeadline | 17 | ModifiedDeadline |
  | 18 | RemovedDeadline | 19 | AddDependency |
  | 20 | RemoveDependency | 21 | Code (diff line comment) |
  | 22 | Review | 23 | Lock |
  | 24 | Unlock | 25 | ChangeTargetBranch |
  | 26 | DeleteTimeManual | 27 | ReviewRequest |
  | 28 | MergePull | 29 | PullRequestPush |
  | 30 | Project | 31 | ProjectColumn |
  | 32 | DismissReview | 33 | ChangeIssueRef |
  | 34 | PRScheduledToAutoMerge | 35 | PRUnScheduledToAutoMerge |
  | 36 | Pin | 37 | Unpin |
  | 38 | Aggregator (render-time grouping) | | |

  **New forge:** a string enum plus a JSONB payload, not overloaded columns. Add events for agent tasks, merge-queue state, review-tier changes and emergency overrides.

## Labels, milestones, assignees
- **Labels** (`label.go:194`):
  - A label belongs to a repo or an org; org labels are usable in all the org's repos.
  - Writers manage labels and apply them.
  - **Scoped labels:**
    - The scope is the text up to the **last** `/`. There is no scope if the `/` is first or last.
    - Only one label per scope can be on an issue.
  - Archived labels are hidden from pickers but stay on issues.
  - Colours are normalised to `#rrggbb`.
  - Built-in label templates live in `options/label/`.
- **Milestones** (`milestone_list.go:62`):
  - Title, description, optional due date and state.
  - Denormalised open and closed counts (recompute them on change), and a completeness percentage.
  - Sort options: due date, completeness, issue count, id and name. Writers only.
- **Assignees:**
  - A user is assignable with write on any unit **or** read on Pulls (`repo_permission.go:416`).
  - No limit and no auto-assign. Assigning sends a notification and mail.

## Dependencies
- Types: blocked-by and blocks. **Cross-repo** links are allowed (`ALLOW_CROSS_REPOSITORY_DEPENDENCIES`, default true).
- **Rules** (`issue_dependency.go:544`):
  - Write on the target and read on the dependency.
  - The target repo is not archived and has dependencies enabled.
  - Failures return 404.
- **The cycle check is direct only** (A↔B, `dependency.go:146`). **New forge: transitive check with a recursive CTE.**
- Lists hide blockers the viewer can't read.

## Cross-references and keywords (`modules/references/references.go`)
- **Patterns:**
  - `#N`, `!N`, `owner/repo#N`, `owner/repo@sha` (7–64 hex);
  - full local URLs;
  - `ABC-123` (external tracker);
  - `@user` and `@org/team`;
  - time logs like `@1h30m`.
- **Keywords:**
  - close: close, closes, closed, fix, fixes, fixed, resolve, resolves, resolved
  - reopen: reopen, reopens, reopened
  - Case-insensitive, with an optional `:`. They must immediately precede the reference, and don't work with URLs.
- **Authorization** (`issue_xref.go:197`):
  - Close and reopen effects only go **from PR to issue**.
  - **A ref comment is created only if the doer can read the target.** This prevents private-issue leaks.
  - The action is kept only if the doer can write the target or is its poster. A new PR in the same repo is the exception: it keeps the action, and the merger is responsible.
- **Commits** (`services/issue/commit.go:106`):
  - Close and reopen happen only on the default branch, unless `CloseIssuesViaCommitInAnyBranch` is set or the issue's ref matches.
  - The pusher must be admin, owner, writer or the poster; readers only get a CommitRef.
  - Time logs in the message add tracked time.
- **Editing** neutralises old refs (`XRefActionNeutered`).
- **New forge: re-authorize keyword closes at merge time.**

## Mentions, notifications, subscriptions
- **Mentions** (`issue_update.go:484+`):
  - A mentioned user is notified **only if they can read** that unit.
  - Team mentions need the team linked to the repo with the unit (or admin).
  - Users who blocked the doer are excluded.
- **Recipients** (`models/activities/notification_list.go:105-190`):
  - Who: issue watchers, repo watchers (issue versus PR), participants, mentions and assignees.
  - Removed: explicit unwatchers, blockers, and anyone without unit access (`CheckRepoUnitUser`).
  - The same rules feed mail (`services/mailer/mail_issue.go`).
- **Notification model:**
  - Statuses: Unread 1, Read 2, Pinned 3.
  - Sources: Issue, PullRequest, Commit, Repository.
  - One row per (user, issue), updated to point at the latest comment.
  - Delivered by polling or event-source, plus a list API.
- **Subscriptions:**
  - Explicit watch and unwatch. Participating subscribes you automatically.
  - Subscribing someone else needs admin.

## Search
- **Backends:** db (LIKE), bleve (default), Elasticsearch, Meilisearch. **New forge: Postgres `tsvector` plus `pg_trgm`.**
- **Query syntax** (`internal/qstring.go`):
  - `+must`, `-not`, `"phrase"`
  - `is:open|closed|all`, `sort:`, `modified:>/<date`
  - `author:`, `assignee:`, `review:`, `mentions:`
- **Filters:**
  - state and type;
  - labels: include, exclude, any, none;
  - milestones, project and column;
  - poster, assignee (0 means unassigned), mentioned, reviewed, review-requested, subscriber;
  - updated before and after;
  - repo set.
- **Sorting:** relevance, created, updated, comments, deadline.
- **Every query is scoped to readable repos.** With RLS this becomes a policy rather than app-layer filtering.

## Time tracking and projects
- **Time tracking:**
  - Per repo, and optionally limited to contributors.
  - One stopwatch per (user, issue).
  - Manual time can be added and deleted, and an issue's times can be reset.
- **Due dates:** writers only.
- **Project and column links:** comment types 30 and 31.

## Abuse and blocking
- **Abuse reports** cover users, repos, issues and comments, with statuses Open, Handled and Ignored. A **shadow copy** of the content is kept when the original is edited or deleted, which is useful as audit evidence.
- **Blocking:**
  - Prevents creating issues in, commenting on, and editing titles in the blocker's repos.
  - Removes the blocked user's watches and collaborator rights.
  - Excludes them from mentions and notifications.
- **There is no rate limiting on issues.** The new forge adds per-principal rate limits, with separate budgets for bots and agents.

## Security items (design inputs)
1. **Every derived artefact is re-checked against the recipient's or viewer's read permission:** cross-ref comments, notifications, mail, mentions, search results, dependency lists and feeds. Under RLS, as many of these as possible are queries through policy.
2. **Content history keeps secrets** unless purged. Add an audited hard-purge.
3. **Keyword-close authorization** is re-checked at merge time.
4. **Cross-repo dependencies reveal titles.** Filter them, and answer 404, not 403.
5. **Deletes:** soft delete, audit, and legal-hold awareness.
6. **Silent field drops become explicit 403s.**
