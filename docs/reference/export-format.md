# The org export format, version 1

An org export ([design](../design/org-export.md)) is a set of tar files, `<org>-<yyyymmddThhmmssZ>-0001.tar` and on, downloaded with `downloadOrgExportPart`. Unpacked together, they make one tree. Each part's size and SHA-256 are listed by `getOrgExport`, and every file in the tree is in `manifest.json`, with its own.

Conventions:

- **JSON Lines** (`.jsonl`): one record per line, in a stable order (given for each file below), so two exports of one org can be compared with `diff`.
- **Absent and null are the same.** A field with no value is left out of a `.jsonl` record.
- **Times** are RFC 3339, as Postgres writes them. **Dates** are `YYYY-MM-DD`.
- **People** are logins. `ghost` is an account since deleted. A field `x_was` next to `x` is who did it on the forge the text was imported from: `{host, id, login, url}`, where `id` is that forge's own id for them.
- **Ids** (`id`, `comment`, `review`, `in_reply_to`, `review_comment`, a field's `cadence`) are uuids, unique in the export. They exist to link records, and change on a round trip: an export imported and exported again differs only in these, and in `id`, `created_at` and `finished_at` of the manifest.
- **Files** are under `blobs/sha256/<hex>`, each once, named by the SHA-256 of their bytes.
- **Not in an export:** secrets' values, tokens, credentials (a mirror's, and a Slack webhook's URL, which is its secret), sessions, notifications (a release's among them) and watch settings (watching a repo for its releases too), follows, saved replies, an org's Slack workspace and Jira connection (each bound to the other service's credentials, and a Slack workspace to one org: connect Slack or Jira again in the new org; counted in the manifest's `left_out`), people's links to their Slack accounts, Slack sign-ins under way, search indexes, code graphs, caches, webhook deliveries, drafts (pending reviews and their comments), deleted issues and comments.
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
| `left_out` | what the org has that the export doesn't, by kind: `{count, why}`; `slack_workspaces` and `jira_connections`. An import adds these to its own |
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

## `labels.jsonl`

The org's labels, which show in each of its repos: every repo holds a copy (`org_label` in its `labels.jsonl`). By creation.

| Field | |
|---|---|
| `name` | |
| `color` | six hex digits |
| `description` | |
| `exclusive` | one only of those with the same prefix, up to the last `/` |
| `created_at` | |
| `updated_at` | |

## `cadences.jsonl`

The org's iteration cadences, which a project's iteration field may follow. By creation. The cadence's nth iteration's id is derived from the cadence's: an import gives the cadence a new id, and its iterations theirs, wherever a field, an item's value or a view names them.

| Field | |
|---|---|
| `id` | |
| `title` | its iterations are titled with it and their number |
| `start_date` | the first iteration's first day |
| `weeks` | each iteration's length, 1 to 8 |
| `ahead` | how many iterations are made before they start |
| `created_at` | |
| `updated_at` | |

## `autolinks.jsonl`

The org's autolinks, which apply in each of its repos: a prefix and a URL, so `PROJ-123` in text links to the URL with `123` for `<num>`. By prefix.

| Field | |
|---|---|
| `key_prefix` | |
| `url_template` | an http or https URL with `<num>` |
| `alphanumeric` | whether the reference may have letters, not only digits |
| `created_by` | |
| `created_at` | |

## `agent_hidden_paths.jsonl`

The org's files hidden from agents (docs/design/agent-hidden-files.md): one record, when it has any. Each repo's add to them.

| Field | |
|---|---|
| `patterns` | gitignore patterns, as stored, at most 200 |
| `updated_by` | |
| `updated_at` | |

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

The org's own. By creation. Without their secrets, which are set again after an import. A Slack webhook has no `url`: Slack's URL is its secret. An import leaves it out.

| Field | |
|---|---|
| `url` | absent for a `slack` webhook |
| `events` | the events it is sent |
| `active` |  |
| `format` | `hagane`, `github`, `gitea` or `slack` |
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
| `wiki_enabled` | whether its wiki is on |
| `actions_access` | `none` or `organization`: whether the org's other repos' Actions jobs may read it (`getActionsAccess`) |
| `actions_access_agents` | whether agents' runs may read it too |
| `last_number` | the highest issue or pull request number ever used, deleted ones too: the next is one more |
| `grants` | people granted the repo directly: `{login, role}` |

## `repos/<name>/git.bundle`

Every branch and tag, as `git bundle create` writes it (`git clone repos/widgets/git.bundle`). Absent for a repo with none.

## `repos/<name>/wiki.bundle`

The repo's wiki, a git repo of its own (`<name>.wiki`), as `git.bundle` is. Absent for a repo whose wiki was never written.

## `repos/<name>/labels.jsonl`

By creation.

| Field | |
|---|---|
| `name` | |
| `color` | six hex digits |
| `description` | |
| `exclusive` | one only of those with the same prefix, up to the last `/` |
| `archived_at` | |
| `org_label` | whether it is the repo's copy of the org's label of its name (`labels.jsonl`), which changes as that does. A repo's own label of the same name keeps the org's from showing in it |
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

## `repos/<name>/edits.jsonl`

Each earlier version of an issue's, a pull request's or a comment's text, as it was before an edit. By issue, then comment (the issue's own text first), then time.

| Field | |
|---|---|
| `issue` | its issue's or pull request's number |
| `comment` | the comment's `id`; absent for the issue's own text |
| `body` | the text as it was; absent when it was deleted since |
| `edited_by` | who replaced it. Who wrote it is the version before's `edited_by`, or the author |
| `at` | when it was replaced |
| `deleted_at` | when its text was deleted (a leaked secret, say) |
| `deleted_by` | |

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
| `downloads` | download counts by day: `{what, archive, day, count}`, `what` being a file's name, or for the source (`archive` true) its format, `zip` or `tar.gz`. Who downloaded isn't kept |

## `repos/<name>/pins.jsonl`

Issues pinned to the top of the repo's list, up to three, in order.

| Field | |
|---|---|
| `issue` | its number |
| `position` | 0 to 2 |
| `pinned_by` | |
| `at` | |

## `repos/<name>/forwards.jsonl`

Issues transferred out of the repo: each old number leads to where the issue is now. By number. An import keeps one whose issue is in the export, or, for an export of the same enterprise, another org's that isn't confidential; it counts the rest as left out.

| Field | |
|---|---|
| `number` | the issue's number here, before it was transferred |
| `issue` | where it is now: `<org>/<repo>#<number>` |
| `at` | when it was transferred |

## `repos/<name>/estimates.jsonl`

Issues' estimates, by issue.

| Field | |
|---|---|
| `issue` | its number |
| `minutes` | |
| `set_by` | |
| `at` | |

## `repos/<name>/time_entries.jsonl`

Time spent on issues, in the order it was recorded.

| Field | |
|---|---|
| `issue` | its number |
| `by` | who spent it |
| `minutes` | negative takes time back |
| `spent_on` | a date |
| `note` | |
| `comment` | the comment's `id` that recorded it (`/spend`) |
| `created_at` | |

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
| `links` | the texts it is in: `{issue, comment, review, review_comment}`; evidence's are in `evidence.jsonl` |

## `repos/<name>/evidence.jsonl`

Evidence on issues and pull requests ([design](../design/evidence.md)), live pieces only, by issue, then number. Its versions are those inside the audit window, the latest always among them. On import a version's provenance (`run`, `job`, `agent_task`, `by_agent`) and signature come in as they were: they say who wrote it then, and the runs and tasks themselves are not imported. A signature was made with the exporting Hagane's attestations key, so it verifies with that key (`hags evidence verify --key`), not the importing Hagane's, and the importing Hagane signs nothing it imported.

| Field | |
|---|---|
| `issue` | its issue's or pull request's number |
| `number` | scoped to the issue |
| `name` | |
| `type` | `generic`, `plan`, `link` or `embedded_html` |
| `description` | |
| `creator` | |
| `on_behalf_of` | the person an agent creator acted for |
| `created_at`, `updated_at` | |
| `latest_version` | |
| `versions` | `{version, body, url, commit_sha, restored_from, writer, on_behalf_of, run, job, agent_task, by_agent, signature, signed_at, created_at, attachments}`: `body` the text (a link has `url` instead), `run` and `agent_task` numbers, `job` a name, `signature` the Sigstore bundle, base64 on one line, `signed_at` when Hagane signed it, `attachments` the `id`s in `attachments.jsonl` its Markdown links to |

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

The repo's own, as the org's are. By creation. Without their secrets, which are set again after an import. A Slack webhook has no `url`: Slack's URL is its secret. An import leaves it out.

| Field | |
|---|---|
| `url` | absent for a `slack` webhook |
| `events` | the events it is sent |
| `active` |  |
| `format` | `hagane`, `github`, `gitea` or `slack` |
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

## `repos/<name>/agent_hidden_paths.jsonl`

The repo's own files hidden from agents, as the org's are (`agent_hidden_paths.jsonl`).

| Field | |
|---|---|
| `patterns` | |
| `updated_by` | |
| `updated_at` | |

## `repos/<name>/autolinks.jsonl`

The repo's own autolinks, as the org's are (`autolinks.jsonl`).

| Field | |
|---|---|
| `key_prefix` | |
| `url_template` | |
| `alphanumeric` | |
| `created_by` | |
| `created_at` | |

## `repos/<name>/mirrors.jsonl`

Where the repo is fetched from (`pull`, one at most) and pushed to (`push`). By direction, then creation. Without their secret, a password, token or SSH key, which never leaves Hagane: an import brings each mirror in turned off, without one, and counts as left out those that were on or had one.

| Field | |
|---|---|
| `direction` | `pull` or `push` |
| `url` | the remote, without credentials |
| `username` | |
| `has_secret` | whether it had a secret |
| `known_hosts` | for an SSH remote |
| `every_seconds` | how often it is fetched, or pushed besides after each push |
| `prune` | whether branches the other side doesn't have are deleted |
| `enabled` | |
| `created_by` | |
| `created_at` | |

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
| `source` | `actions` (Hagane Actions wrote it for a job) or `api`; an import writes every one as `api` |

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
| `fields` | `{id, name, kind, options, iteration, cadence, position}`; `cadence` is the `id` of the org's cadence (`cadences.jsonl`) an iteration field follows, whose iterations it then has |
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
| `pii_version` | `1` for a record whose people are in `canonical` by their commitments, `sha256(salt ‖ role ‖ 0x00 ‖ field ‖ 0x00 ‖ …)`, roles `actor` (`actor`, `source_ip`, `user_agent`), `on_behalf` and `approver`; absent for a record written before crypto-shredding, whose `canonical` holds the people themselves |
| `salts` | for `pii_version` 1, each role's salt, hex, in that order: what checks the people against `canonical` |
| `shredded` | the roles whose person's audit trail was shredded: their fields and salts are gone, and the commitments in `canonical` keep the chain whole |
| `redacted_digest` | set on a record written before crypto-shredding that a shred redacted: SHA-256 of its `canonical` as the shred left it, hex. Its `hash` is of what it said before, so the copy checks its links and this digest |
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
