# The org export format, version 1

An org export ([design](../design/org-export.md)) is a set of tar files, `<org>-<yyyymmddThhmmssZ>-0001.tar` and on, downloaded with `downloadOrgExportPart`. Unpacked together, they make one tree. Each part's size and SHA-256 are listed by `getOrgExport`, and every file in the tree is in `manifest.json`, with its own.

Conventions:

- **JSON Lines** (`.jsonl`): one record per line, in a stable order (given for each file below), so two exports of one org can be compared with `diff`.
- **Absent and null are the same.** A field with no value is left out of a `.jsonl` record.
- **Times** are RFC 3339, as Postgres writes them. **Dates** are `YYYY-MM-DD`.
- **People** are logins. `ghost` is an account since deleted. A field `x_was` next to `x` is who did it on the forge the text was imported from: `{host, id, login, url}`, where `id` is that forge's own id for them.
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
| `kind` | `org`; or `direct` for a legal hold's export of direct conversations (see below), which has no org and isn't imported |
| `org` | the org's login |
| `host` | the Hagane it came from, as its `HAGANE_BASE_URL`; empty when unset. An import names people it can't match as identities of this host |
| `enterprise` | the enterprise's id. An import into the same enterprise matches people by login |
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

## `avatar`

The org's avatar, as uploaded, when it has one.

## `secrets.jsonl`

The org's own. Actions secrets, by name. Names only: a value never leaves Hagane.

| Field | |
|---|---|
| `name` |  |
| `created_at` |  |
| `updated_at` |  |
| `updated_by` |  |

## `variables.jsonl`

The org's own. Actions variables, by name.

| Field | |
|---|---|
| `name` |  |
| `value` |  |
| `created_at` |  |
| `updated_at` |  |
| `updated_by` |  |

## `webhooks.jsonl`

The org's own. By creation. Without their secrets, which are set again after an import.

| Field | |
|---|---|
| `url` |  |
| `events` | the events it is sent |
| `active` |  |
| `format` | `json` or `form` |
| `confidential` | whether it is sent confidential issues' events |
| `has_secret` | whether it had a secret |
| `created_by` |  |
| `created_at` |  |
| `updated_at` |  |

## `rulesets.jsonl`

The org's own. By creation; deleted ones are left out.

| Field | |
|---|---|
| `name` |  |
| `target` | `branch`, `tag` or `push` |
| `enforcement` | `active`, `evaluate` or `disabled` |
| `ref_include` | ref patterns |
| `ref_exclude` |  |
| `repo_include` | repository name patterns: the org's own only |
| `repo_exclude` |  |
| `property_include` | custom property conditions |
| `property_exclude` |  |
| `rules` | the rules, as `getOrgRuleset` gives them |
| `bypass` | who may bypass them |
| `created_by` |  |
| `created_at` |  |
| `updated_at` |  |

## `runners.jsonl`

The org's own. Self-hosted runners, by registration; their tokens are not exported, so they register again.

| Field | |
|---|---|
| `name` |  |
| `class` | `standard` or `agent` |
| `labels` |  |
| `version` |  |
| `ephemeral` |  |
| `registered_by` |  |
| `created_at` |  |
| `last_seen_at` |  |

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

## `repos/<name>/secrets.jsonl`

The repo's own, as the org's are. Actions secrets, by name. Names only: a value never leaves Hagane.

| Field | |
|---|---|
| `name` |  |
| `created_at` |  |
| `updated_at` |  |
| `updated_by` |  |

## `repos/<name>/variables.jsonl`

The repo's own, as the org's are. Actions variables, by name.

| Field | |
|---|---|
| `name` |  |
| `value` |  |
| `created_at` |  |
| `updated_at` |  |
| `updated_by` |  |

## `repos/<name>/webhooks.jsonl`

The repo's own, as the org's are. By creation. Without their secrets, which are set again after an import.

| Field | |
|---|---|
| `url` |  |
| `events` | the events it is sent |
| `active` |  |
| `format` | `json` or `form` |
| `confidential` | whether it is sent confidential issues' events |
| `has_secret` | whether it had a secret |
| `created_by` |  |
| `created_at` |  |
| `updated_at` |  |

## `repos/<name>/rulesets.jsonl`

The repo's own, as the org's are. By creation; deleted ones are left out.

| Field | |
|---|---|
| `name` |  |
| `target` | `branch`, `tag` or `push` |
| `enforcement` | `active`, `evaluate` or `disabled` |
| `ref_include` | ref patterns |
| `ref_exclude` |  |
| `repo_include` | repository name patterns: the org's own only |
| `repo_exclude` |  |
| `property_include` | custom property conditions |
| `property_exclude` |  |
| `rules` | the rules, as `getOrgRuleset` gives them |
| `bypass` | who may bypass them |
| `created_by` |  |
| `created_at` |  |
| `updated_at` |  |

## `repos/<name>/runners.jsonl`

The repo's own, as the org's are. Self-hosted runners, by registration; their tokens are not exported, so they register again.

| Field | |
|---|---|
| `name` |  |
| `class` | `standard` or `agent` |
| `labels` |  |
| `version` |  |
| `ephemeral` |  |
| `registered_by` |  |
| `created_at` |  |
| `last_seen_at` |  |

## `repos/<name>/environments.jsonl`

Deployment environments, by name.

| Field | |
|---|---|
| `name` |  |
| `prevent_self_review` |  |
| `ref_patterns` | the refs that may deploy to it |
| `created_at` |  |
| `updated_at` |  |
| `updated_by` |  |
| `reviewers` | who must approve: `{login}` or `{team}` |
| `variables` | `{name, value}` |
| `secrets` | its secrets' names |

## `repos/<name>/deploy_keys.jsonl`

By creation; deleted ones are left out.

| Field | |
|---|---|
| `title` |  |
| `public_key` |  |
| `fingerprint` |  |
| `write` | whether it may push |
| `created_by` |  |
| `created_at` |  |

## `repos/<name>/statuses.jsonl`

Commit statuses, in the order they were set.

| Field | |
|---|---|
| `sha` |  |
| `context` |  |
| `state` | `pending`, `success`, `failure` or `error` |
| `description` |  |
| `target_url` |  |
| `creator` |  |
| `on_behalf_of` |  |
| `created_at` |  |

## `repos/<name>/checks.jsonl`

Check runs, in the order they were made.

| Field | |
|---|---|
| `head_sha` |  |
| `name` |  |
| `status` |  |
| `conclusion` |  |
| `title` |  |
| `summary` |  |
| `text` |  |
| `details_url` |  |
| `external_id` |  |
| `creator` |  |
| `on_behalf_of` |  |
| `started_at` |  |
| `completed_at` |  |
| `created_at` |  |

## `repos/<name>/workflows.jsonl`

Each workflow's settings, by its file.

| Field | |
|---|---|
| `workflow` | its file's path |
| `disabled_at` | when it was turned off |
| `disabled_by` |  |
| `schedules` | its cron schedules |

## `repos/<name>/trusted.jsonl`

Who may run workflows without approval.

| Field | |
|---|---|
| `login` |  |
| `by` | who trusted them |
| `at` |  |

## `repos/<name>/agent_tasks.jsonl`

Agent tasks, by number.

| Field | |
|---|---|
| `number` |  |
| `agent` |  |
| `requested_by` |  |
| `source` | what started it |
| `issue` | its issue's number |
| `pull` | its pull request's number |
| `parent` | the task it was split from |
| `prompt` |  |
| `base` |  |
| `branch` |  |
| `state` |  |
| `reason` |  |
| `max_cost` | its budget |
| `cost` |  |
| `created_at` |  |
| `started_at` |  |
| `finished_at` |  |

## `repos/<name>/runs.jsonl`

With `runs` asked for: Actions runs, by number.

| Field | |
|---|---|
| `number` |  |
| `workflow` |  |
| `name` |  |
| `event` |  |
| `ref` |  |
| `sha` |  |
| `actor` |  |
| `status` |  |
| `attempt` |  |
| `error` |  |
| `created_at` |  |
| `started_at` |  |
| `finished_at` |  |
| `jobs` | `{key, name, status, runs_on, needs, environment, error, created_at, tries}`; each try is `{attempt, status, steps, started_at, stopped_at, log}`, where `log` is its file under the repo's directory, `runs/<number>/<try>.log`: a line each, its time then its text |

## `repos/<name>/artifacts.jsonl`

With `artifacts` asked for: Actions artifacts not yet expired, by run.

| Field | |
|---|---|
| `run` | its run's number |
| `name` |  |
| `attempt` |  |
| `content_type` |  |
| `size` |  |
| `created_at` |  |
| `expires_at` |  |
| `sha256` | its file in `blobs/` |

## `repos/<name>/packages.jsonl`

With `packages` asked for: the repo's container images, by name. Each manifest and layer is in `blobs/` by its digest's hex.

| Field | |
|---|---|
| `image` |  |
| `created_at` |  |
| `manifests` | `{digest, media_type, artifact_type, subject, size, annotations, children, platforms, pushed_by, commit_sha, workflow, created_at, layers}` |
| `tags` | `{tag, digest, moved_by, moved_at}` |

## `projects/<number>/project.json`

A project of the org's.

| Field | |
|---|---|
| `number` |  |
| `title` |  |
| `short_description` |  |
| `public` |  |
| `base_role` | what the org's members may do in it |
| `closed_at` |  |
| `creator` |  |
| `created_at` |  |
| `updated_at` |  |
| `repos` | its linked repositories |
| `collaborators` | `{login, role}` |
| `teams` | `{team, role}` |
| `fields` | `{id, name, kind, options, iteration, position}` |
| `workflows` | `{kind, enabled, field, option, options, repo, filter, terms}` |

## `projects/<number>/items.jsonl`

By rank.

| Field | |
|---|---|
| `id` |  |
| `issue` | `<org>/<repo>#<number>`; an issue in another org's repository is left out |
| `draft_title` |  |
| `draft_body` |  |
| `rank` |  |
| `archived_at` |  |
| `creator` |  |
| `created_at` |  |
| `updated_at` |  |
| `values` | by field id: `{text, number, date, option, iteration}` |

## `projects/<number>/views.jsonl`

By position.

| Field | |
|---|---|
| `number` |  |
| `name` |  |
| `layout` |  |
| `filter` |  |
| `group_by` |  |
| `column_field` |  |
| `columns_field` |  |
| `sort_by` |  |
| `sort_desc` |  |
| `slice_by` |  |
| `fields` |  |
| `column_limits` |  |
| `hidden_columns` |  |
| `position` |  |
| `created_at` |  |
| `updated_at` |  |
| `ranks` | items' order in it, by item id |

## `chat/conversations.jsonl`

Channels, and issues' and agent tasks' threads, by creation. Direct conversations are not in an org export, only in a legal hold's (below).

| Field | |
|---|---|
| `id` |  |
| `kind` | `channel`, `thread` or `task` |
| `name` |  |
| `topic` |  |
| `private` |  |
| `repo` | its repository |
| `issue` | its issue's number |
| `agent_task` | its agent task's number |
| `team` | the team it is for |
| `created_by` |  |
| `created_at` |  |
| `archived_at` |  |
| `members` | `{login, role, joined_at, added_by}` |

## `chat/<id>/messages.jsonl`

A conversation's messages, in order; deleted ones are left out.

| Field | |
|---|---|
| `id` |  |
| `author` |  |
| `on_behalf_of` |  |
| `body` |  |
| `reply_to` | the message it answers |
| `notice` | Hagane wrote it |
| `notice_data` |  |
| `created_at` |  |
| `edited_at` |  |
| `edits` | earlier bodies: `{body, replaced_at}` |
| `reactions` | `{content, by, at}` |

## `chat/attachments.jsonl`

Files in conversations, as a repo's attachments.

| Field | |
|---|---|
| `id` |  |
| `conversation` | its conversation's id |
| `name` |  |
| `content_type` |  |
| `size` |  |
| `sha256` |  |
| `uploader` |  |
| `created_at` |  |
| `messages` | the messages it is in |

## `security/findings.jsonl`

The org's security findings, by first seen.

| Field | |
|---|---|
| `id` |  |
| `rule` | the rule that found it |
| `severity` |  |
| `group_key` |  |
| `mode` | `alert` or `enforce` |
| `who` | the account |
| `run` |  |
| `source_ip` |  |
| `first_at` |  |
| `last_at` |  |
| `count` |  |
| `evidence` |  |
| `response` |  |
| `state` | `open`, `dismissed`, `confirmed` or `resolved` |
| `decided_by` |  |
| `decided_at` |  |
| `note` |  |
| `raised_at` |  |

## `security/freezes.jsonl`

Who is frozen in the org, by when.

| Field | |
|---|---|
| `who` |  |
| `credential` | only one of their credentials is frozen |
| `frozen_at` |  |
| `frozen_by` |  |
| `finding` | the finding that froze them |
| `reason` |  |

## `audit/records.jsonl`

The org's audit records, by sequence, up to `through_seq` of `audit/chain.json`. Each holds the text its hash is of, so `hagane audit verify <dir>` checks the copy without Hagane.

| Field | |
|---|---|
| `seq` |  |
| `at` | to the microsecond |
| `event` |  |
| `operation` |  |
| `actor` |  |
| `actor_kind` |  |
| `on_behalf_of` |  |
| `resource` |  |
| `approved_by` |  |
| `source_ip` |  |
| `user_agent` |  |
| `detail` |  |
| `run` |  |
| `canonical` | the record as hashed: `hagane_audit_canonical`'s JSON array |
| `prev_hash` | the hash of the enterprise's record before it, hex |
| `hash` | SHA-256 of `prev_hash`'s bytes then `canonical`, hex |

## `audit/chain.json`

What proves the records. The log is one chain for the whole enterprise, so the other orgs' records between the org's aren't in the copy: `hagane audit verify` checks each record's hash, the links between records next to each other, and the anchors that fall on the org's records, and it relies on Hagane's check of the whole chain at export time for the rest.

| Field | |
|---|---|
| `enterprise` | |
| `through_seq` | the enterprise's last record when the export began |
| `checked` | records Hagane checked, the whole chain, when exporting |
| `broken_at` | the first record that didn't verify, if any |
| `last_seq` | |
| `last_hash` | |
| `starts` | where the chain starts again after records were removed by retention: `{seq, hash}` |
| `anchors` | hashes written outside Hagane: `{seq, hash, at, location}` |

## A legal hold's export of direct conversations

`createHoldExport` writes the direct conversations a legal hold keeps in the same format. Its manifest's `kind` is `direct` and its `org` is empty. It has `hold.json` and `chat/`, and nothing else. Only those who place holds (`enterprise.holds.write`) ask for one and download it; each request and each download is audited, and the request has its reason. No org imports it.

### `hold.json`

| Field | |
|---|---|
| `hold` | the hold: `{id, scope, user, reason, created_by, created_at}`; `scope` is `user` or `enterprise` |
| `reason` | why the export was asked for |
| `requested_by` | |
| `created_at` | |
| `custodians` | logins whose direct conversations it has: a user hold's user, or those an enterprise hold's export named |

### `chat/conversations.jsonl`, `chat/<id>/messages.jsonl`, `chat/attachments.jsonl`

Every direct conversation of the enterprise that a custodian is or was in, deleted ones included, with the fields above, and these:

| File | Field | |
|---|---|---|
| `conversations.jsonl` | `deleted_at`, `deleted_by` | |
| `conversations.jsonl` | `left` | those who left: `{login, joined_at, left_at}` |
| `messages.jsonl` | `deleted_at`, `deleted_by` | a deleted message is here, with its text and edits |
| `attachments.jsonl` | `unlinked_at` | a file no message links any more is here too |
