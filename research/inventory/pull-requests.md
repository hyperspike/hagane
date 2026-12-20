# Inventory: pull requests, reviews, merging and protection (Forgejo v17.0.4)

Paths are relative to Forgejo v17.0.4.

## Behaviour to replicate

### Protected branches (`models/git/protected_branch.go`, `protected_branch_list.go`, `routers/private/hook_pre_receive.go`)
- **Rule matching:**
  - Only one rule applies to a branch.
  - Exact names (no glob characters) match case-insensitively and beat globs.
  - Ties go to the oldest rule.
  - Globs use gobwas with `/` as the separator. An invalid glob becomes a literal.
- **Push:**
  - `CanPush` off means nobody pushes directly.
  - With the allowlist off, anyone with code write can push. With it on, only the listed users and teams can.
  - Deploy keys can push only if `WhitelistDeployKeys` is set, or the allowlist is off.
- **Merge:** `EnableMergeWhitelist` plus its lists. When it's off, code write is enough.
- **Required checks:** `EnableStatusCheck` plus `StatusCheckContexts`, which are globs.
- **Approvals:**
  - `RequiredApprovals` counts only official, non-dismissed approvals.
  - `EnableApprovalsWhitelist` plus its lists defines who is "official". When it's off, code write is enough.
- **Blockers:** `BlockOnRejectedReviews`, `BlockOnOfficialReviewRequests`, `BlockOnOutdatedBranch` (commits behind > 0).
- **Stale approvals:**
  - `DismissStaleApprovals` dismisses approvals on a push that changes the diff.
  - `IgnoreStaleApprovals` keeps them but doesn't count them.
- **Signing:** `RequireSignedCommits` verifies every pushed commit, and requires the merge commit to be signable (every style except ff-only).
- **File patterns:**
  - `ProtectedFilePatterns` and `UnprotectedFilePatterns` are `;`-separated, lowercased globs, with `.` and `/` as separators.
  - A push that touches only unprotected files bypasses the push restriction.
- **Admins:** `ApplyToAdmins`.
- **Saving allowlists:** users without write (push and merge) or read (approvals) are **silently dropped**, and so are teams without repo access.

### Push enforcement (pre-receive, in order)
1. The default branch can never be deleted.
2. A protected branch can't be deleted or force-pushed (`rev-list old ^new` is non-empty). No admin override.
3. Signatures are checked.
4. Protected files are checked.
5. Push permission is checked.
6. If push is denied and this isn't a server merge (the environment carries a PR id), reject.
7. Server merges re-check the merge permission and the protections.

Instance admins bypass these checks. Repo admins bypass them unless `ApplyToAdmins` is set. With `ApplyToAdmins`, protected files block even repo admins.

### Tag protection (`models/git/protected_tag.go`)
- `NamePattern` is a glob, or a regex when written as `/…/`. Unmatched tags are allowed.
- A push is allowed if any matching rule's allowlist contains the pusher.
- No admin or deploy-key bypass. Code write is required.

### Merge preconditions (`services/pull/check.go`, `merge.go` `CheckPullMergeable`, in order)
1. The PR is not merged.
2. It is not closed.
3. The user may merge (the rule's merge allowlist, else code write).
4. A manual-merge mark stops the checks here.
5. The PR is not WIP.
6. Its status is mergeable or empty.
7. It is not being checked.
8. Branch protections pass. Auto-merge scheduling skips this step. `force_merge` lets instance admins skip it, and repo admins too unless `ApplyToAdmins`.
9. Signing passes.
10. No open issue dependencies remain.

**`CheckPullBranchProtections` order:**
1. Required status checks.
2. Approvals.
3. Rejections.
4. Official review requests.
5. Outdated branch.
6. Protected files (from the stored `ChangedProtectedFiles`).

### Merge styles (`merge*.go`, `models/repo/repo_unit.go`)
- **The styles:**
  - `merge` (`--no-ff`).
  - `rebase`: a fast-forward after rebasing. The tip message is amended only if a template exists.
  - `rebase-merge`.
  - `squash`: the author is the PR poster's commit identity if they have one, else the poster.
  - `fast-forward-only`.
  - `manually-merged`.
- Each style is allowed or denied per repo by `PullRequestsConfig`.
- `expectedHeadCommitID` is **optional**. A mismatch fails with a SHA mismatch error.
- A non-fast-forward push maps to "out of date".

### Merge message
- **Templates** come from the default branch, `.forgejo/` then `.gitea/` `default_merge_message/<STYLE>_TEMPLATE.md`, falling back to a server custom file.
- **Variables** use `$Var` expansion: BaseRepoOwnerName, PullRequestTitle, ReviewedBy, ClosingIssues and others.
- **Trailers:** `Reviewed-on:` and `Reviewed-by:`.
- **Squash:**
  - Title `Title (#N)`, plus optional commit messages.
  - `Co-authored-by:` trailers for authors other than the poster, within the commit limit and the all-authors setting.
- Issue references use `!` instead of `#` when an external tracker is set.

### Mergeability test (`patch.go`, `check.go`)
- Runs under a per-PR lock and a unique queue.
- It computes the merge base, then sets a status:

  | Status | When |
  |---|---|
  | ANCESTOR | head equals the merge base |
  | CONFLICT | merge-tree reports conflicts (with the file list) |
  | EMPTY | the result tree equals the base tree |
  | MERGEABLE | anything else |
  | ERROR | the check failed |

- It stores up to 10 changed protected files (merge base to head).
- The status is written only if the PR isn't merged and no re-check is queued.

### Manual merge (`merge_manual.go`, `check.go` `getMergeCommit`)
- **Explicit:** the commit must exist and be reachable from the base branch.
- **Autodetect** (per-repo flag): if the head is an ancestor of the base, take the first merge commit on `--ancestry-path`, or the head SHA if it was fast-forwarded.
- The merger is looked up by author email.

### Head sync on push (`services/pull/pull.go`, `services/repository/push.go`)
- **Which PRs:** open PRs whose head is the pushed branch and that were created before the push (a `TimeNano` guard).
- **GitHub flow:** the head is copied into the base repo's `refs/pull/N/head`, but only if the poster can still read the head repo.
- **Then:**
  - A push comment is added, flagging force pushes.
  - A re-check is queued.
  - Ahead and behind counts are updated, and code comments are re-checked.
- **Reviews go stale only if the diff against the base changed.** A rebase that leaves the diff unchanged keeps them. Dismissal is optional.
- **Other pushes and deletions:**
  - A push to a base branch re-tests every PR that targets it.
  - Deleting a head branch closes its PRs.
  - Merging can retarget child PRs, if configured.

### Maintainer edits (`models/issues/pull_list.go` `CanMaintainerWriteToBranch`)
Someone without write may push to a head branch when all three hold:
- some open PR from that branch has `AllowMaintainerEdit`;
- the poster currently has write on the head repo;
- the pusher has write on the base.

### Update branch (`update.go`)
- Merges or rebases the base into the head. Not available for AGit PRs.
- **Rebase-update** needs an unprotected head branch and the repo setting turned on.
- **Merge-update** needs push permission under the head branch's rule.

### Reviews (`models/issues/review.go`, `services/pull/review.go`)
- **Types:** pending, approve, comment, reject, request.
- **No approving or rejecting your own PR.** This is enforced only in the routers.
- **Content:** approve may have an empty body. Other types need content or code comments.
- **Official reviews:** only a reviewer's latest approve or reject is official. Official status is computed **once, at submit time**.
- **Submitting** deletes that reviewer's pending request, and any team request the reviewer belongs to.
- **Stale:** a review is stale if its commit's diff differs from the head's.
- **Dismissal:**
  - Repo admins only, and only for approve and reject.
  - Not on closed or merged PRs.
  - It can also dismiss that reviewer's earlier reviews.

### Review requests (`services/issue/assignee.go`)
- The reviewer needs read on the PR unit and can't be the poster.
- The doer must be allowed to change requests. The exception: the poster can re-request someone who has already reviewed.
- Users can remove their own request.
- On private repos, team requests need the team to have access.

### Code comments and outdated detection
- **Location:**
  - The line, negative for the old side.
  - `ExtraLinesCount`, capped by `MaxCodeCommentLines`.
  - The blame commit and a patch snippet.
- **Outdated** when a reverse blame at the new head shows that the line, or any line in its range, changed. Results are cached per head.
- Replies reuse the parent's location.

### CODEOWNERS (`models/issues/pull.go`, `services/issue/pull.go`)
- **Location:** the first existing file among `CODEOWNERS`, `docs/`, `.gitea/` and `.forgejo/`, read from the **default branch** (not the base or head).
- **Patterns are regexes** anchored `^…$`, not GitHub globs. A `!` prefix negates.
- **Every matching rule adds owners.** It is not last-match-wins.
- **Owners:** `@user` or `@org/team`, matched against the files changed between the merge base and the head.
- **Skipped** for WIP PRs and when the base repo is a fork. Users without PR read, and the poster, are skipped.

### Commit statuses and required checks (`services/pull/commit_status.go`, `models/git/commit_status.go`)
- Only the latest status per context counts.
- Statuses are read **from the base repo** for the head SHA.
- **Severity order:** error < failure < warning < pending < success < skipped.
- **Required globs:** for each one, the worst matching status counts. A required context with no match counts as pending.
- **Nothing matches:** the worst of all statuses is used. **No statuses at all blocks the merge.**
- `TargetURL` must be http, https or empty.

### Auto-merge (`services/automerge/*`, `models/pull/automerge.go`)
- **One schedule per PR:** doer, style, message, delete-branch.
- **When it runs:** on a status or review notification for a SHA, and only while the PR head still equals that SHA.
- **What it does:**
  1. Requires the statuses to pass.
  2. Runs the full check with the scheduler's **current** permissions (no admin skip).
  3. Merges.
- **Cancelling:**
  - Pushes don't cancel the schedule. Merging (post-receive) does.
  - Others can cancel only if they may merge.
- Failures are only logged.

### AGit (`services/agit/agit.go`, `hook_pre_receive.go` `preReceivePull`/`preReceiveFor`)
- **Ref:** `refs/for/<base>[/<topic>]`. The base is the longest existing branch prefix.
- **Push options:** topic, title, description, force-push.
- **Head branch:** `lowercase(pusher)/<topic>`.
- **Rejections:**
  - The push is rejected if the base already contains the commit.
  - A non-fast-forward update of an existing AGit PR needs `-o force-push`.
- Title and description come from the commit.
- `refs/pull/N/head` pushes are allowed only for AGit PRs, by code writers or the poster.
- Deletions pass for mirrors.

### Templates and WIP
- **PR templates:** `""`, `.forgejo/`, `.gitea/`, `.github/` or `docs/`, crossed with `PULL_REQUEST_TEMPLATE` or `pull_request_template`, crossed with `.md`, `.yaml` or `.yml` (`routers/web/repo/pull.go:75`).
- **WIP prefixes:** a case-insensitive list of title prefixes from settings.
  - A WIP PR can't merge and skips CODEOWNERS.
  - Review requests go out when the prefix is removed.

## Security flags (design inputs)
- **Auto-merge TOCTOU:** it merges with `expectedHeadCommitID=""` after its SHA check, and pushes don't cancel it. Without `DismissStaleApprovals`, a later push can be merged on the old approvals. **New forge: pin the SHA (ref CAS) and cancel on push.**
- **The merge API's head SHA is optional.** **New forge: make it mandatory, or always CAS on the head the check evaluated** (`OperationService` expected-old-oid).
- **Self-approval** is blocked only in the routers. A co-pusher can approve, and there's no "the last pusher can't approve" rule. **New forge: enforce both in the service layer.** This matters a lot for agents: a bot that pushed must not be the one that approves.
- **Official status is frozen at submit time.** Removing someone from the allowlist doesn't revoke their approvals. **New forge: compute it at merge time.**
- **CODEOWNERS teams** are resolved in any org, with no check that the team has repo access.
- **Statuses** are trusted only from the base repo. **Keep this.**
- **Re-checks to keep:** head copies re-check that the poster can read the head repo, and maintainer-edit delegation is re-checked on every push.
- **Instance admins** bypass all PR protections with `force_merge`, and in the server-merge ref checks. **New forge: audit every bypass, and consider "break-glass only".**

## Mapping work-tree operations to gitdb RPCs

| Forgejo behaviour | gitdb operation |
|---|---|
| Conflict and empty detection | `merge-tree --write-tree base head`. Compare the result tree with the base tree; return the conflict paths. |
| merge, rebase-merge | merge-tree, then commit-tree with two parents, then ref CAS (old = the base SHA the check saw). Server-side signing, or a signer callback. |
| squash | merge-tree, then commit-tree with the base as the only parent and the chosen author, then CAS. |
| ff-only | CAS to the head SHA if the base is an ancestor. |
| rebase | Server-side replay (cherry-pick sequence via merge-tree per commit, like `git replay`), an optional amend of the tip message, then CAS. |
| Update branch | The same operations in reverse, with CAS on the head ref. |
| Force-push detection, divergence | `is-ancestor`, `rev-list --count` both ways, `merge-base`. |
| Protected files, CODEOWNERS files | `diff-tree --name-only` between commits. |
| Stale reviews | Compare `base…old` with `base…new` (patch-id). |
| Outdated comments | `blame` and `blame --reverse` over a line range. Expensive; cache per head. |
| Signed-commit verification | Stream new commit objects (`old..new`, or not reachable from any ref). |
| Manual-merge autodetect | `rev-list --ancestry-path --merges`. |
| `refs/pull/N/head` from forks | Copy objects across repos (gitdb fork pools already share objects), then a ref update. |
| Pre-receive hook | An authz callback before the ref commit, carrying pusher, deploy key and PR-merge context. This is gitdb's PolicyHook plus the AuthzProvider. |
| LFS push before merge | Validate LFS object pointers. |
| CODEOWNERS, PR and merge templates | Read a blob at a ref, on the default branch. |

**gitdb API additions this implies** (beyond README §4.1):
- `OperationService.Replay` (rebase).
- `CommitService.PatchID` / `CompareDiffIdentity` (stale-review detection).
- `BlameService.BlameReverse`.
- `DiffService.ChangedPaths`.
- `CommitService.ListNewCommits` (signing).
- `CommitService.ListAncestryMerges`.
- Cross-repo object availability for fork PR refs.
