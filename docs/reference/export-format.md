# The org export format, version 1

An org export ([design](../design/org-export.md)) is a set of tar files, `<org>-<yyyymmddThhmmssZ>-0001.tar` and on, downloaded with `downloadOrgExportPart`. Unpacked together, they make one tree. Each part's size and SHA-256 are listed by `getOrgExport`, and every file in the tree is in `manifest.json`, with its own.

Conventions:

- **JSON Lines** (`.jsonl`): one record per line, in a stable order (given for each file below), so two exports of one org can be compared with `diff`.
- **Absent and null are the same.** A field with no value is left out of a `.jsonl` record.
- **Times** are RFC 3339, as Postgres writes them. **Dates** are `YYYY-MM-DD`.
- **People** are logins. `ghost` is an account since deleted. A field `x_was` next to `x` is who did it on the forge the text was imported from: `{host, login, url}`.
- **Ids** (`id`, `comment`, `review`, `in_reply_to`, `review_comment`) are uuids, unique in the export. They exist to link records, and change on a round trip: an export imported and exported again differs only in these, and in `id`, `created_at` and `finished_at` of the manifest.
- **Files** are under `blobs/sha256/<hex>`, each once, named by the SHA-256 of their bytes.
- **Not in an export:** secrets' values, tokens, credentials, sessions, notifications and watch settings, search indexes, code graphs, caches, webhook deliveries, drafts (pending reviews and their comments), deleted issues and comments.
- **Readers** must ignore fields they don't know: version 1 gains fields. A field changed or removed is version 2.

## `manifest.json`

In the last part.

| Field | |
|---|---|
| `format` | `hagane-export` |
| `version` | `1` |
| `id` | the export's id |
| `org` | the org's login |
| `created_at` | when it was asked for; every tar entry has this time |
| `finished_at` | when its last part was written |
| `include` | the opt-ins asked for: `runs`, `artifacts`, `packages` |
| `parts` | how many tar files |
| `counts` | records by kind: `repos`, `issues`, `comments`, … `blobs` and `blob_bytes` for files, `missing` for files storage didn't have |
| `missing` | each file a record names but storage didn't have: `{kind, repo, name}`. The record is in the export, the file isn't |
| `files` | every other file: `{path, size, sha256, part}` |

## `org.json`

| Field | |
|---|---|
| `login` | |
| `name` | |
| `created_at` | |
| `settings` | `ip_allowlist` (on or off), `email_content`, `token_max_lifetime_days`, `token_allowed_scopes`, `token_policy_workloads`, `token_require_approval`, `chat_enabled`, `chat_outside_direct`, `chat_retention_channel_days`, `chat_retention_thread_days` |
| `ip_allowlist` | its entries: `{cidr, description, created_at}` |
| `issue_types` | `{name, description, color, position, archived_at}`, by position |
| `issue_fields` | `{name, description, kind, options, types, position, archived_at}`, by position; `types` are issue types' names |

## `roles.jsonl`

The roles anyone in the org holds, by level and name.

| Field | |
|---|---|
| `level` | `org` or `repo` |
| `name` | |
| `description` | |
| `builtin` | Hagane's own, rather than the enterprise's |
| `permissions` | what it permits, by name (`spec/permissions.yaml`) |

## `members.jsonl`

Members, and outside collaborators (granted a repo of the org's without being members), by login.

| Field | |
|---|---|
| `login` | |
| `kind` | `user`, `bot` or `agent` |
| `name` | their display name |
| `created_at` | |
| `role` | their org role; absent for outside collaborators |
| `outside` | an outside collaborator |
| `gone` | their account is deleted, not yet purged |
| `identities` | their sign-ins at the enterprise's identity providers: `{provider, subject, email}` |

## `teams.jsonl`

By slug.

| Field | |
|---|---|
| `slug` | |
| `name` | |
| `description` | |
| `parent` | the parent team's slug |
| `created_at` | |
| `members` | `{login, role}`, role being `member` or `maintainer` |
| `repos` | `{repo, role}`: the repos the team is granted, by name |

## `repos/<name>/repo.json`

| Field | |
|---|---|
| `name` | |
| `description` | |
| `visibility` | `public`, `internal`, `limited` or `private` |
| `default_branch` | |
| `object_format` | `sha1` or `sha256` |
| `archived` | |
| `template` | |
| `topics` | |
| `properties` | custom properties' values, by name |
| `created_at` | |
| `fork_of` | `org/name` of the repo it was forked from |
| `last_number` | the highest issue or pull request number ever used, deleted ones too: the next is one more |
| `grants` | people granted the repo directly: `{login, role}` |

## `repos/<name>/git.bundle`

Every branch and tag, as `git bundle create` writes it (`git clone repos/widgets/git.bundle`). Absent for a repo with none.

## `repos/<name>/labels.jsonl`

By creation.

| Field | |
|---|---|
| `name` | |
| `color` | six hex digits |
| `description` | |
| `exclusive` | one only of those with the same prefix, up to the last `/` |
| `archived_at` | |
| `created_at` | |

## `repos/<name>/milestones.jsonl`

By creation.

| Field | |
|---|---|
| `title` | |
| `description` | |
| `state` | `open` or `closed` |
| `due_on` | a date |
| `closed_at` | |
| `created_at` | |

## `repos/<name>/issues.jsonl`

Issues and pull requests, by number.

| Field | |
|---|---|
| `number` | |
| `kind` | `issue` or `pull` |
| `title` | |
| `body` | Markdown, as written |
| `state` | `open` or `closed` |
| `state_reason` | why it was closed: `completed`, `not_planned`, `duplicate` |
| `confidential` | seen only by those who may see confidential issues |
| `author` | |
| `author_was` | |
| `on_behalf_of` | the person an agent or bot opened it for |
| `created_at` | |
| `updated_at` | |
| `closed_at` | |
| `closed_by` | |
| `closed_by_was` | |
| `imported_at` | when it was imported from another forge |
| `locked_at` | |
| `lock_reason` | |
| `milestone` | its title |
| `type` | its issue type's name |
| `parent` | the number of the issue it is a sub-issue of |
| `sub_issue_rank` | its place among its parent's sub-issues |
| `labels` | names |
| `assignees` | logins |
| `fields` | custom fields' values by name: `{text}`, `{number}`, `{date}` or `{option}` |
| `links` | `{kind, repo, number, by, at}`: blocks, blocked by, duplicates and the like; `repo` is `org/name` |
| `pull` | for a pull request, as below |

`pull`:

| Field | |
|---|---|
| `head_ref` | |
| `base_ref` | |
| `head_sha` | |
| `base_sha` | |
| `draft` | |
| `cross_repo` | from a fork |
| `head_repo` | the fork's `org/name` |
| `merged_at` | |
| `merged_by` | |
| `merged_by_was` | |
| `merge_commit_sha` | |
| `merge_method` | `merge`, `squash` or `rebase` |
| `review_requests` | `{login, by, at}` |
| `team_review_requests` | `{team, by, at}` |

## `repos/<name>/comments.jsonl`

By issue, then order.

| Field | |
|---|---|
| `id` | |
| `issue` | its issue's or pull request's number |
| `body` | |
| `confidential` | an internal note |
| `author` | |
| `author_was` | |
| `on_behalf_of` | |
| `created_at` | |
| `updated_at` | |
| `edited_at` | when its text last changed |

## `repos/<name>/events.jsonl`

What happened to each issue and pull request, by issue, then order.

| Field | |
|---|---|
| `issue` | |
| `kind` | what happened: `labeled`, `closed`, `renamed`, … |
| `data` | its details, by kind |
| `actor` | |
| `actor_was` | |
| `on_behalf_of` | |
| `at` | |

## `repos/<name>/refs.jsonl`

Mentions, in this repo's texts, of an issue or pull request anywhere. By issue, then order.

| Field | |
|---|---|
| `issue` | the number whose text mentions it |
| `comment` | the comment's `id`, when a comment mentions it |
| `review` | the review's `id` |
| `review_comment` | the review comment's `id` |
| `target` | `org/name#number` |
| `closes` | merging closes it |
| `actor` | |
| `actor_was` | |
| `at` | |

## `repos/<name>/reactions.jsonl`

By issue, then time.

| Field | |
|---|---|
| `issue` | |
| `comment` | the comment's `id`; absent for one on the issue itself |
| `content` | `+1`, `-1`, `laugh`, `confused`, `heart`, `hooray`, `rocket`, `eyes` |
| `by` | |
| `by_was` | |
| `at` | |

## `repos/<name>/reviews.jsonl`

Submitted reviews, by pull request, then order.

| Field | |
|---|---|
| `id` | |
| `pull` | |
| `state` | `approved`, `changes_requested`, `commented` or `dismissed` |
| `body` | |
| `commit_sha` | the head it reviewed |
| `author` | |
| `author_was` | |
| `on_behalf_of` | |
| `submitted_at` | |
| `dismissed_at` | |
| `dismissed_by` | |
| `dismissed_by_was` | |
| `dismiss_message` | |

## `repos/<name>/review_comments.jsonl`

Line comments, by pull request, then order.

| Field | |
|---|---|
| `id` | |
| `pull` | |
| `review` | its review's `id` |
| `in_reply_to` | the `id` of the comment that starts its thread |
| `path` | |
| `line` | |
| `start_line` | the first of several lines |
| `side` | `LEFT` or `RIGHT` |
| `commit_sha` | |
| `diff_hunk` | |
| `body` | |
| `author` | |
| `author_was` | |
| `on_behalf_of` | |
| `created_at` | |
| `updated_at` | |
| `edited_at` | |
| `resolved_at` | its thread was resolved |
| `resolved_by` | |
| `resolved_by_was` | |
| `applied_sha` | the commit that applied its suggestion |
| `applied_by` | |

## `repos/<name>/releases.jsonl`

By creation.

| Field | |
|---|---|
| `tag` | |
| `target` | the branch or commit the tag was made from |
| `title` | |
| `body` | |
| `draft` | |
| `prerelease` | |
| `latest` | |
| `commit_sha` | |
| `author` | |
| `created_at` | |
| `updated_at` | |
| `published_at` | |

## `repos/<name>/assets.jsonl`

Release files, by release, then name.

| Field | |
|---|---|
| `release` | its release's tag |
| `name` | |
| `size` | |
| `sha256` | its file in `blobs/` |
| `uploader` | |
| `created_at` | |

## `repos/<name>/attachments.jsonl`

Files in issues' and pull requests' texts.

| Field | |
|---|---|
| `id` | what texts' `/attachments/<id>` links name |
| `name` | |
| `content_type` | |
| `size` | |
| `sha256` | its file in `blobs/` |
| `uploader` | |
| `created_at` | |
| `links` | the texts it is in: `{issue, comment, review, review_comment}` |

## `repos/<name>/lfs.jsonl`

Git LFS files.

| Field | |
|---|---|
| `oid` | its SHA-256, so its file is `blobs/sha256/<oid>` |
| `size` | |
| `pull` | the pull request that brought it, while unmerged |
| `inherited` | it came with a fork |
| `added_by` | |
| `created_at` | |
