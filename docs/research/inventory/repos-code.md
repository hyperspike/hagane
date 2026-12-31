# Inventory: repositories and code (Forgejo v17.0.4)

Paths are relative to Forgejo v17.0.4. Items marked "(unverified)" come from the reader's prior knowledge, not from the source.

## Repo lifecycle
- **Create** (`services/repository/create.go`, `repository.go:43`):
  - Init options: gitignore, licence, readme, issue labels, default branch (`DEFAULT_BRANCH`) and object format (sha1 or sha256).
  - Creation limit: `User.MaxCreationLimit()`. -1 means unlimited, and admins bypass it (`models/user/user.go:283-317`).
  - Push-to-create (`PushCreateRepo`, `repository.go:70`).
  - Reserved names and a name pattern (unverified).
- **Rename and redirects** (`models/repo/redirect.go`, `transfer.go:288`):
  - A redirect maps (owner_id, lower_name) to repo_id. Transfers also write one.
  - **Creating a repo with an old name deletes the redirect**, so names can be taken over. Audit it.
- **Transfer** (`transfer.go:32,364,417`):
  - Pending transfer: the recipient accepts or rejects, and the sender can cancel. It's used when the doer has no rights on the target.
  - Into an org, the doer picks the teams.
  - Collaborators who are members of the target org are removed. Access is recomputed and watches are reset (unverified).
- **Delete** (`services/repository/delete.go`): a cascade across about 40 tables plus the wiki repo. **Hagane needs an explicit repo-dependency registry**, and it interacts with legal hold and retention (enterprise).
- **Archive** (`models/repo/archiver.go:128`):
  - Read-only for pushes, web edits, issue and PR writes, mirrors and SyncFork.
  - `MustNotBeArchived()` is checked in about 11 places. **Centralise it** (a spec flag, `rejectArchived`).
- **Visibility change** (`repository.go:108`):
  - Recomputes access.
  - Cascades private to forks.
  - Changes the visibility of the action feed.
  - A setting can force repos private.
- **Mirror → normal** (`repository.go:123`); **fork → normal** (`fork.go:216`).
- **Templates** (`generate.go`):
  - **Options:** GitContent, Topics, GitHooks, Webhooks, Avatar, IssueLabels, ProtectedBranch. At least one is required.
  - **Variable expansion:** only in files matched by `.gitea/template` or `.forgejo/template` globs. Syntax is `$VAR` or `${VAR}`.
    - Variables: REPO_NAME, REPO_OWNER, REPO_DESCRIPTION, REPO_LINK, REPO_HTTPS_URL, REPO_SSH_URL, TEMPLATE_* and the date.
    - Transformers: `_UPPER`, `_LOWER`, `_TITLE`, `_SNAKE`, `_KEBAB`, `_PASCAL`.
    - File names are expanded too, then sanitized.
  - **Git content:** copied as one squashed commit.
- **Fork** (`fork.go:55`):
  - Limits:
    - `MAX_FORKS` / `CanForkRepo`, which admins and `AllowForkWithoutMaximumLimit` bypass;
    - one fork per owner per base repo.
  - **The fork is private if the base or its owner is private.**
  - You can fork into any org where you can create repos.
  - A fork of a fork links to the root (unverified).
  - `SyncFork`: fast-forwards a branch from the base.
- **Stars and watches** (`models/repo/star.go`, `watch.go`):
  - Stars can be turned off instance-wide.
  - Watch modes: none, normal, dont, auto. Auto-watch is triggered by a push or by creating an issue.
- **Topics** (`models/repo/topic.go:24-45`):
  - Must match `^[a-z0-9][-.a-z0-9]*$`.
  - At most 35 characters each and 25 per repo, lowercased.
  - Orphaned topics are garbage-collected.
- **Repo flags:** admin-only string tags (`repo_flags.go`).

## Code browsing
- **Serving** (`routers/common/serve.go`, `modules/httplib/serve.go:95-150`):
  - The content type is sniffed.
  - SVG gets `default-src 'none'; style-src 'unsafe-inline'; sandbox` (served as text when SVG is disabled).
  - PDF gets CSP without sandbox.
  - `nosniff` is always set, and HTML is served as text/plain.
  - `/media` resolves LFS pointers; `/raw` serves the pointer itself.
- **Limits:**
  - `UI.MaxDisplayFileSize` is 8 MiB, and highlighting has a lower cap.
  - CSV rendering caps at 512 KiB.
  - Binary files get a "view raw" link.
  - LFS pointers are detected by size and prefix.
- **Language stats** (`modules/git/repo_language_stats.go`):
  - go-enry, plus `.gitattributes` keys: `linguist-vendored`, `-generated`, `-documentation`, `-detectable`, `-language` and `gitlab-language`.
  - Explicit attributes override enry. Results are stored in `language_stat`.
- **README selection** (`routers/web/repo/view.go:85`):
  - Ordered by markup extension, with a natural-sort tiebreak.
  - At the root it also checks `.forgejo`, `.gitea`, `.github` and `docs`.
  - Symlinked READMEs are followed.
- **Symlinks and submodules:** a symlink shows its target. A submodule links to the URL from `.gitmodules` (`modules/git/submodule.go`).
- **Last commit per entry** (`modules/git/commit_info.go:26,122`, `last_commit_cache.go`):
  - A log walk accelerated by the commit graph, cached per (repo, ref commit, path).
  - Warmed on push to a depth limit (`services/repository/cache.go`).
  - **This is the gitdb composite RPC `GetTreeView` (built in M5.R3).**
- **Commit graph:** `services/repository/gitgraph`.
- **Contributors and code frequency:** a background `git log --numstat`, cached, that returns 202 until ready (`contributors_graph.go`).
- **Archives** (`services/repository/archiver/archiver.go`):
  - Formats: zip, tar.gz, bundle.
  - Unique per (repo, type, commit), with a queued generating → ready state, stored, and cleaned by cron.
  - Can be disabled. Download counts are kept per release tag.
- **Compare:** `...` and `..`, including across forks (`modules/git/repo_compare.go`).

## Web file edits (`services/repository/files/*`)
- **Path validation** (`pathutils.go:15`):
  - Normalises `\` to `/` and rejects a leading `/`.
  - Cleans `..` and trims whitespace in segments.
  - Rejects `.git/` (unverified; **enforce it explicitly**).
- **Conflict checks** (`update.go:292`):
  - `LastCommitID`: fails if the file changed since then.
  - Blob `SHA`: must match.
  - File versus directory collisions are rejected.
- **Protections:**
  - `VerifyBranchProtection` (`update.go:466`) checks push rights and protected-file globs.
  - New-branch mode requires that the branch doesn't exist.
  - LFS-tracked paths are written as pointers, with quota (`update.go:381`).
- **Identity:**
  - The API may override author and committer.
  - The doer must be the committer, or the signer if instance signing is on (`SignCRUDAction`).
  - Dates and Signoff are supported.
- **Mechanism:** temp clone, then `update-index --index-info`, then `commit-tree`, then a push with hooks. **This becomes gitdb `CommitFiles`.**
- **Patch, the diffpatch RCE fix** (`patch.go:151-166`):
  - The flaw: `git apply --cached` wrote conflict files into the bare repo directory, which let a user plant hooks or config.
  - The fix runs apply with `--git-dir` and a throwaway cwd.
  - Flags: `--index --recount --cached --ignore-whitespace --whitespace=fix --binary -3`.
- **Cherry-pick and revert:** `cherry_pick.go`.

## Branches and tags
- **The branch table** (`models/git/branch.go`) mirrors refs, with `IsDeleted`, `DeletedByID` and the time, so deleted branches can be restored. Cron purges them. **In Hagane, `ref_log` provides this history.**
- **Rename and delete** are blocked on the default branch and protected branches. A rename updates PR targets and protection rules.
- **A default-branch change** updates HEAD, the PR base default and fires an event.
- **Tags and releases:**
  - A release uses an existing tag, or creates one on publish. Drafts create no tag.
  - Deleting a tag in the UI deletes its release.
  - Tag-only release rows are synced by the push hook.

## Mirrors
- **Pull** (`services/mirror/mirror_pull.go`):
  - The interval is at least 10 minutes (default 8 hours); 0 disables it.
  - **Credentials** are encrypted in the DB and passed through a credential helper, never in the URL. Errors are sanitized (`SanitizeCredentialURLs`).
  - **The allowlist is re-checked on every sync** (`recheckPullPermitted`), which covers DNS rebinding and policy changes.
  - LFS and the wiki can be mirrored too.
- **Push** (`models/repo/pushmirror.go`):
  - `SyncOnCommit` (default true), an interval and a branch filter.
  - Credentials are either an encrypted ed25519 key per mirror (the public key is shown) or an encrypted username and password.
- **SSRF** (`modules/hostmatcher`, `setting/migrations.go`):
  - Builtins: `external`, `private`, `loopback`.
  - `ALLOWED_DOMAINS` and `BLOCKED_DOMAINS`, with `ALLOW_LOCALNETWORKS=false` by default.
  - **Enforced at dial time** (`NewDialContext`), so the resolved IP is checked.
  - `file://` is blocked unless the doer is admin and imports are allowed.

## Wiki (`services/wiki/wiki_path.go`)
- A separate `<repo>.wiki` repo, with one page per `<path>.md`.
- Web paths are URL-escaped segments, with `-` standing for a space.
- Reserved names: `_pages`, `_new`, `_edit`, `raw`. Special pages: `_Sidebar`, `_Footer`.
- Revisions come from the path log. The wiki has its own default branch.

## Releases and attachments
- Release types: draft, prerelease, latest.
- Attachments:
  - Keyed by UUID.
  - `ExternalURL` assets bypass storage (`attachment.go:50,82`).
  - Download counts.
  - An allowed-extensions list and `MAX_FILES=5` (`setting/attachment.go`), with size limits.
- Quota is checked on upload.

## LFS (`services/lfs/server.go`, `locks.go`)
- **Batch API:** download, upload and verify. The maximum size is checked only for objects not already stored.
- **Quota per owner** (413 when exceeded).
- **Auth:** basic or token, or JWTs issued over SSH (`git-lfs-authenticate`). With presigned storage the Authorization header is stripped.
- **Metadata is per repo even when the content is shared, so access is checked per repo.**
- **Locks** are per path. The owner, or an admin, can force-unlock.

## Markup (`modules/markup/sanitizer.go`, `html.go`)
- **Sanitizer:**
  - bluemonday's UGC policy, with an anchored-regex class allowlist per element.
  - Allows `input[type=checkbox]`, svg octicons, `video src` and the frontend's `data-*` attributes.
  - URL schemes: standard plus `CustomURLSchemes`. Admins can add custom rules (`:215`).
  - The description sanitizer is stricter (`:190-203`).
- **Post-processing** runs only on text nodes, never inside `<a>` or `<code>`:
  - @mentions;
  - `#N`, `owner/repo#N` and `!N` references;
  - SHAs, checked to exist;
  - compare links, file-preview permalinks, emoji and email links.
- **Links and images:** relative links are rewritten to src, raw or media. Images go through camo (HMAC-SHA1).
- **Math and mermaid:** emitted as `code.language-*` blocks and rendered client-side. Mermaid is sandboxed in an iframe (unverified).

## What this needs from gitdb
(These are added to architecture §4.1.)
- **Repo admin:**
  - CreateRepo(object_format, default_branch), DeleteRepo, ForkRepo (pool), SetHEAD, CreateWiki, RepoSize.
  - **Repos addressed by ID**, so renames and transfers are metadata-only.
- **Refs:** ListRefs, GetRef, UpdateRefs (batched CAS with a hook-run flag), DeleteRef, and the ref event stream.
- **Objects:** GetCommit, GetTree (recursive), GetBlob (range, cap, stream), GetBlobByPath, batch ObjectInfo, batch IsLFSPointer, ResolveRevision.
- **History:** Log (path, follow, pagination, since/until, author), LastCommitForPaths, CommitGraph, Blame, CommitsCount, AheadBehind, MergeBase.
- **Diff:** Diff and Patch (raw and format-patch), numstat log, Compare across forks in a pool.
- **Search and attributes:** Grep, **CheckAttributes** (batch; for linguist and LFS), LanguageStats.
- **Writes:** CommitFiles (put, delete and move ops; author, committer and dates; signing callback; branch CAS), **ApplyPatch** (3-way, in memory or in an isolated scratch dir), CherryPick, Revert, MergeTree.
- **Other:**
  - CreateArchive (zip, tar.gz or bundle, streamed, with a prefix).
  - CreateTag (annotated).
  - SyncFork.
- **Mirrors:** Fetch and Push with a credentials handle, refspecs, prune, and **host policy enforced at dial time**.
- **Maintenance:** GC and repack, commit-graph writes and fsck. gitdb already does these.

## Security items (design inputs)
1. **No worktree-touching git command ever runs against a bare repo directory** (the diffpatch RCE). ApplyPatch must run in memory or in an isolated scratch dir.
2. **SSRF:**
   - Re-check the host policy at dial time on every mirror sync and LFS fetch.
   - Block private and loopback addresses by default.
   - No `file://`.
   - Disable `protocol.file`, `ext::` and upload-pack hooks.
3. **Option injection:** refnames and paths are always dynamic arguments, validated with `check-ref-format`.
4. **Credentials:** mirror credentials and keys are encrypted at rest (per-org keys, architecture §4.9), and URLs are redacted in logs.
5. **Raw content** is served from the user-content origin, with `nosniff` and a sandbox CSP.
6. **Write paths:**
   - Path cleaning and blocking `.git/`.
   - Protected files and branch protection on web edits.
   - Archived checks centralised.
   - Quota on LFS, attachments and blobs.
7. **Private forks** inherit visibility. LFS objects are authorized per repo even when stored once.
8. **Sanitizer:** anchored class regexes, camo HMAC, and no links created inside `<a>` or code.
9. **Commit identity:** decide whether the author can be spoofed versus the committer, and how instance signing works. This is also the place for **agent trailers** (architecture §4.9).
10. **Rename and transfer:** taking over an old name's redirect is deliberate, and audited.
