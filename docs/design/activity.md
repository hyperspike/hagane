# Activity feed

*Design, 2026-12-22, agreed with the UI session the same day (§5 records its answers). Built: F1 (migration 00082, `internal/server/activity.go`, the SPA's `ActivityFeed`), F2 (00087), F3 (`internal/server/pushes.go`) and F4 (00099).*

An activity feed shows what happened across many repos, newest first: in an org, by a user, and in one repo. It is read from the event outbox (00035). It is not a copy of the outbox, and its items have a shape of their own.

## 1. Decisions

- **Read the outbox; add no table.** Every feed-worthy change already writes an `events` row in the same transaction (§4 lists the gaps). A second table would be one more thing to keep in step, for no gain. The feed adds partial indexes over `events` and reads them under the same permission rules.
- **The feed is a subset of event types (§3).** Status updates, job progress, label edits and `pull.synchronize` are for machines. A push already says what `pull.synchronize` would.
- **Items have their own shape, not the webhook payload.** The payload is the webhook contract. It is a snapshot, written for one consumer, and it is large (a whole issue or comment). A feed item names its subject and gives a few fields to render it (§2).
- **Titles and excerpts are read live, not from the snapshot.** An issue deleted for spam, or a comment edited to remove a secret, must not live on in the feed. The server joins the item to the current issue, pull request or comment, and drops the item if the subject has gone. The same join gives the current title, which is the title a link opens to anyway.
- **You see an item if you can read its subject now,** as you would with `listRepoEvents`: the event's `perm` on its repo, through `hagane_effective_repos_perms` (00079), computed once for the repos on the page. Org events (§4) need their `perm` on the org. A user's profile feed is therefore different for each viewer.
- **Newest first, by `at`, with an opaque `before` cursor.** `seq` is per enterprise, and a user acts in other enterprises' public repos, so a user's feed can't be ordered by `seq`. The cursor is `(at, enterprise_id, seq)`, which is unique and stable.
- **`listRepoEvents` stays as it is:** raw, oldest first, every type. It is the outbox for consumers. The feed is for people.

## 2. The API

| Operation | Path | Reads | Permission |
|---|---|---|---|
| `listOrgActivity` | `GET /orgs/{org}/activity` | events in the org's repos, plus the org's own (§4) | `org.read` (the items filter further) |
| `listUserActivity` | `GET /users/{login}/activity` | events whose actor is the user, in any repo you can read | `users.read` |
| `listRepoActivity` | `GET /repos/{owner}/{repo}/activity` | the repo's feed | `repo.metadata.read` |

A personal org answers 404 on `/orgs/{org}` (00078), so a user's own repos are found through `listUserActivity` and `listRepoActivity`.

Every operation takes these parameters:
- `before`: the cursor from the last page.
- `limit`: 30 by default, at most 100.
- `types`: categories, comma-separated: `push`, `issues`, `pulls`, `reviews`, `comments`, `repos`, `members`, `releases`.

The org feed also takes `repo` (a name) and `actor` (a login), alone or together. The user feed also takes `org`. With an actor, a feed walks the actor's index and keeps the org's or repo's rows (`in_org`, `in_repo`). Agents are allowed, and every operation is an MCP tool.

The response is `{items: [ActivityItem], next_before: string|null}`. An `ActivityItem` is:

```yaml
id: uuid            # the event id
at: date-time
type: string        # the event type, e.g. pull.merged
actor: PrincipalRef # login, kind, display_name, avatar_url, on_behalf_of
repository: {id, full_name, visibility} | null   # null for an org's own events
org: {id, login}
subject: one of     # by type, below; `kind` says which
```

| `subject.kind` | Types | Fields |
|---|---|---|
| `issue` | `issue.opened`, `.closed`, `.reopened` | `number`, `title`, `state`, `state_reason` |
| `pull` | `pull.opened`, `.closed`, `.reopened`, `.merged`, `.ready_for_review` | `number`, `title`, `state`, `draft`, `merged`, `base_ref`, `head_ref` |
| `comment` | `issue_comment.created` | `issue: {number, title, is_pull}`, `comment: {id, excerpt}`: the first 280 characters, as plain text, with markdown syntax stripped |
| `review` | `pull_review.submitted` | `pull: {number, title}`, `review: {id, state, excerpt}`, where `state` is `approved`, `changes_requested` or `commented` |
| `push` | `push.created`, `.updated`, `.deleted` | `ref`, `ref_kind` (`branch` or `tag`), `before`, `after`, `forced`, `total_commits`, `commits`: up to 3 `{sha, message}` (the first line). The UI says "and N more" and links to the compare view of `before...after` |
| `repo` | `repo.created`, `.forked`, `.renamed`, `.transferred`, `.visibility_changed`, `.archived`, `.unarchived` | `name`, `from` (the old name, the old owner, the old visibility or the fork's source), `visibility` |
| `member` | `member.added`, `.removed`, `.role_changed`, `team_member.added`, `.removed` | `member: PrincipalRef`, `role`, `from` (the old role), `team: {slug, name}` or null |
| `release` | `release.published` | `release`: `tag`, `title`, `prerelease` |

The UI groups consecutive items, for example five pushes to one branch in an hour. The server does not group them: grouping is presentation, and paging grouped items is awkward.

## 3. Which events are in the feed

- **In:** the types in §2's table.
- **Out:**
  - `issue.edited`, `.labeled`, `.unlabeled`, `.assigned`, `.unassigned`, `.milestoned` and `.demilestoned`;
  - comment edits and deletes;
  - review comments, review threads and review requests;
  - `pull.edited`, `.synchronize`, `.converted_to_draft`, `.enqueued` and `.dequeued`;
  - label and milestone events, `status.created`, `check_run.*`, `check_suite.*`, `merge_group.*`, `workflow_*` and `workflow.dispatched`.

A failed workflow run on the default branch is the strongest case for another type. It is left out for now, because the repo's Actions page shows it.

The included types are one constant in Go and one partial-index predicate in SQL. A test checks that they agree.

Indexes (all `WHERE type IN (…feed types…)`):
- `events (org_id, at DESC, enterprise_id, seq DESC)`;
- `events (actor_id, at DESC, enterprise_id, seq DESC)`;
- `events (repo_id, at DESC, enterprise_id, seq DESC)`.

`hagane_activity` (00082) reads a page. It walks one index in order from the cursor, up to 500 candidates. It works out once what the request may do on their repos (`hagane_request_repos_perms`, as search does), and keeps those it may read. A user's feed walks two indexes, the actor's and `on_behalf_of`'s, so their agents' items are theirs too. Fewer than `limit` readable items among 500 candidates make a short page, which still carries `next_before`, so a page is never slow because the viewer can read little of what's there. If short pages become common, the fix is to walk per readable repo and merge.

A push with no actor is Hagane's own write: a merge from the API or the merge queue. Its `pull.merged` already tells of it, so the feed leaves it out.

## 4. Changes that emitted no event

Until F3 and F4, `writeEvents` wrote only events about the request's repo, and these changes emitted nothing. They now do:

| Change | Where | New type | Perm |
|---|---|---|---|
| Repo created, from scratch or a template | `createRepository`, `createUserRepository` | `repo.created` | `repo.metadata.read` |
| Fork | `createFork` | `repo.forked`, on the fork | `repo.metadata.read` |
| Rename, visibility, archive | `updateRepository` | `repo.renamed`, `.visibility_changed`, `.archived`, `.unarchived` | `repo.metadata.read` |
| Transfer, when accepted | `acceptRepositoryTransfer` | `repo.transferred` | `repo.metadata.read` |
| Collaborator added, removed or role changed | `setCollaborator`, `removeCollaborator` | `member.*`, with the repo | `repo.collaborators.read` |
| Org member | `setOrgMember`, `removeOrgMember` | `member.*`, with no repo | `org.members.read` |
| Team member | `addTeamMember`, `removeTeamMember` | `team_member.*`, with no repo | `org.teams.read` |
| Push commits | the push consumer | adds `total_commits`, `forced` and `commits[]` (up to 20) to `push.*` | already emitted |
| Release | done (00110, [daily-use.md](daily-use.md) §3) | `release.published` | `repo.contents.read` |

Who is on a repo, a team or in an org is read with the permission that listing them takes. With `repo.metadata.read`, anyone could read who works on a public repo.

How it works (00099, `outbox.go`):
- **`emitChange` takes an explicit org and repo.** `emit` uses the request's repo, and a repo being created isn't in the request. A change that changes nothing (the same role again, a replay) emits nothing.
- **Org events have a read policy,** `events_read_org`: rows with no repo, by what the request holds on the org (`hagane_request_org_perms`: the credential's limits and the org's SSO count, as in `hagane_authorize_org`).
- **They are written by `hagane_change_event`,** not a plain insert. Someone who removes themself from an org has no permission left there to insert with. It takes the actor from the session, so a caller can't name another, and the read permission from the type. It refuses a caller who isn't of the org (or, for a personal repo, has no role on it), unless the event is their own leaving. Holding some permission there is no test: everyone is a viewer of every org.
- **A fork's source is kept by id** and named only to those who can see it.
- **Webhooks see the new types.** The webhook worker fans repo events out to repo and owner hooks. Org events go to org hooks only.
- **The push commit list comes from gitdb in the push consumer,** in the same walk Forgejo does: 20 commits at most, with the real count in `total_commits`. Webhooks gain the GitHub-compatible `commits` and `total_commits` too.
- **Releases** came later, with 00110.

## 5. What the UI session decided

1. **Both feeds, the profile first.** `listUserActivity` goes on the profile, under the repo list. The home dashboard, `GET /user/activity` (`listMyActivity`), comes next: it is a union over the viewer's orgs and personal repos, with the same item shape. The SPA has no home page yet.
2. **Excerpts are 280 characters of plain text.** The SPA renders no HTML from the server. The server strips markdown syntax with goldmark's AST (the text nodes only), which it already parses with.
3. **Three commits per push,** with `total_commits`, `before` and `after`, so the UI can link to the rest.
4. **Filter by category chips** (`types`), not raw event types.
5. **Polling.** The UI refetches when the tab regains focus. It also polls every 60 seconds for a "new activity" pill: `limit=1` with no `before`, which costs one index probe.

Also asked for, and in §2: `actor` is the usual `PrincipalRef` with `avatar_url`; `repository` carries `visibility`, for the lock icon; and comment and review items name their issue or pull request's number and title.

## 6. Build order

- **F1 (built):** the three read operations over the types emitted today: issues, pulls, reviews, comments and pushes. This includes the indexes, the live join and the item shape. In the SPA: an Activity tab on the org page and the repo, and a section on the profile.
- **F2 (built):** `GET /user/activity` (listMyActivity), the home dashboard: the orgs the caller belongs to (the first 200 by login) and their personal org. `hagane_activity` takes a list of orgs (00087) and walks each org's index on its own, merging after, since one index can't walk several keys in time order. In the SPA: a section under Your organizations on the home page.
- **F3 (built):** push commits in the push consumer. A branch push's payload gains `created`, `deleted`, `forced`, `total_commits` and `commits` (the newest 20, oldest first, each with `id`, `message`, `timestamp`, `author` and `committer`), as GitHub's push webhook has them; webhooks send the payload as it is. The consumer asks gitdb to compare the old tip with the new:
  - An update counts what the new tip adds, and is forced when commits were dropped.
  - A new branch counts what the repo's HEAD lacks, so a branch made at HEAD adds none. The first push to an empty repo (every branch is new) counts its history, up to 20; a longer one goes uncounted.
  - A force push whose old tip is in no ref any more can't be compared, since gitdb reads only reachable commits. It is forced, and counts what HEAD lacks, as a new branch does.
  - When gitdb can't answer, the payload goes without the commits, and the feed shows none. Tags carry no commits.

  The feed shows the newest three.
- **F4 (built):** the repo and member events (§4), with the org read policy and webhook fan-out. An org event's webhook has `org` and no `repository`. Webhooks in GitHub's and Gitea's formats get none of the new events (00098). In the SPA: the Repositories and People chips. Members an identity provider adds (SCIM, IdP groups) emit nothing.
- **Releases:** done, with 00110.
