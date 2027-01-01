# S4: Actions

*Design, 2026-12-21. Built so far: A1 (the runner service), A2 (workflows on push and pull requests), A3 (job tokens, and git with them), A4 (secrets, variables, and the run API), A5 (the trust table, and the escape spike), A6 (OIDC, artifacts) and A7 (housekeeping, concurrency, schedules and dispatch).*

S4's exit is **CI, plus the agent sandbox, on Hagane** (architecture §8): stock forgejo-runner and gitea-runner register with Hagane and run GitHub-Actions workflows, and agent work runs under the trusted-workflow policy instead of forge-operator's fork, home repo and main repo layout. The behaviour to match is in the [Actions inventory](../research/inventory/actions.md). This page settles how Hagane does it, and where it deliberately does not copy Forgejo.

## 1. Decisions up front

These change the dependencies, the schema or the security model, so they come before code.

### 1.1 The workflow parser: Gitea's (MIT), not Forgejo's (GPL)

The inventory recommends importing the runner's own `act/jobparser`. **Forgejo's runner (`code.forgejo.org/forgejo/runner/v13`) is GPL-3.0-or-later**, file by file. Importing it would bind Hagane's licence, which the architecture keeps a free choice (§7, open question 1).

- **Use Gitea's parser instead.** `code.gitea.io/gitea/modules/actions/jobparser` (about 3,100 lines) is MIT and covers the same ground: matrix expansion, reusable workflows (`workflow_call`), `needs`, expressions and `uses`. It builds on `gitea.com/gitea/runner/act` (`model`, `exprparser`), also MIT, and on `rhysd/actionlint` (MIT).
- **Vendor it** into `internal/actions/jobparser`, with its licence notice. Importing `code.gitea.io/gitea` would pull in all of Gitea for one package. Its two small internal helpers (`modules/container`, `modules/util`) get replaced by the standard library.
- **Workflow filters** (`branches`, `paths`, `types` and so on) come from the same `act` module's `workflowpattern`.
- The runners themselves stay whatever their projects license them as. Hagane only speaks their protocol.

### 1.2 One runner service for both runners

The runner-protocol diff (spike 5, done here) compared Forgejo's `actions-proto` v0.8.0 with Gitea's `actions-proto-go` v0.6.0, descriptor by descriptor.

- **69 fields, enums and RPCs are identical**, with the same numbers.
- **Forgejo adds:**
  - `FetchSingleTask`, for targeting one job attempt.
  - `UpdateStepSummary`, for step summaries.
  - `FetchTaskRequest.task_capacity` (2) and `FetchTaskResponse.additional_tasks` (3), for several tasks per poll.
- **Gitea adds** `capabilities`, as `RegisterRequest` 8 and `DeclareRequest` 3.
- **None of these clash.** Hagane's `proto/runner/v1` is Forgejo's v0.8.0 plus Gitea's two `capabilities` fields. It's served once, by connect-go at `/api/actions`, and both runners talk to it unchanged. The protos are MIT; Hagane keeps its own copy under `proto/` (buf, like gitdb's), and buf breaking checks it against both upstreams.

### 1.3 Where it runs

- **The Actions engine is part of Hagane**, in the same stateless pods: the runner service, the trigger worker and the API.
- **Postgres holds** all state, under the same RLS (the enterprise is the tenant).
- **Blobs** (finished logs, artifacts) go to **S3** or a **plain directory** (both supported, for small self-hosted installs too), behind one small `blobstore` interface. The architecture already has S3 for blobs (§3).
- **Long-polls** (`FetchTask`) wake on a Postgres `LISTEN`/`NOTIFY` per runner scope, so any pod can answer any runner.

### 1.4 What isn't copied from Forgejo

These are the inventory's decisions, kept:

- **`permissions:` is enforced**, and the job token defaults to read.
- **Variables are gated like secrets** for untrusted runs.
- **Registration tokens are hashed**, single-scope, and expire.
- Bot-caused events don't trigger workflows, except under the trusted-workflow policy (§4).
- Base-commit workflows for untrusted fork PRs.
- OIDC is off for untrusted runs.
- Tokens work only while their task runs.

## 2. Data model

There's one migration per milestone. Every table carries `enterprise_id` and is under RLS for `hagane_app`. Writes that cross tenants, or that need a permission check, go through SECURITY DEFINER functions, as elsewhere.

| Table | Holds |
|---|---|
| `runners` | id, scope (enterprise, org or repo) and its id, name, labels[], **class** (`standard` or `agent`), version, capabilities[], ephemeral, token hash, last seen, deleted_at |
| `runner_tokens` | Registration tokens: sha256 hash, scope, class, expires_at, uses left. Shown once, at creation. |
| `workflow_runs` | repo, workflow path, the source commit the workflow was read from, head sha and ref, event and payload, actor and on-behalf-of, **trust** (§4), status, run number, attempt, concurrency group, timestamps |
| `workflow_jobs` | run, job id, name, the single-job YAML, `runs-on` labels, needs[], status, result, outputs, required class |
| `job_attempts` | The protocol's *task*: job, attempt, runner, request key, token id, status, step states, log index, timestamps. Assignment is a compare-and-swap on `runner_id IS NULL`. |
| `job_logs` | While running: chunks of (task, first line, lines). On `no_more`, they're zstd-compressed into one blob and the rows go. |
| `artifacts` | run, name, size, blob key, expires_at, finalized |
| `actions_secrets` | scope (org, repo, later environment), name, **sealed value** (`hgs1:`, through `secrets.Sealer`, like 00031), updated_by |
| `actions_variables` | The same, in the clear |
| `workflow_schedules` | repo, workflow, cron spec, next_at. Rebuilt on default-branch pushes. |
| `workflow_settings` | Per repo and workflow: disabled. Per repo: Actions on or off, and the fork-PR approval policy. |
| `actions_trust` | (repo, principal): trusted with fork PRs (Forgejo's explicit trust), granted_by |

Retention and legal hold work as for every entity:

- Runs and logs: 365 days.
- Artifacts: 90 days, or the upload's own retention.
- A hold on the repo or org blocks the purge.
- Principal purge removes their runners and trust rows.

## 3. Triggering

The **trigger worker** is a consumer of the event outbox (00035), like webhooks, with its own cursor, so a crash loses nothing.

1. **Events:**
   - `push` and `create`/`delete` (from 00044's push events)
   - `pull_request` and `pull_request_target`: opened, synchronize and reopened by default; labeled, unlabeled, edited, ready_for_review and converted_to_draft where `types:` names them (#23). A label on a pull request is its `pull_request` event, not `issues`. A fork's run for a label or an edit takes its author's trust, not the labeler's. `github.event` is GitHub's shape: the pull request's number, title, state, draft, user, labels, head and base with their repos, and `repository`, `sender` and, for a label, `label`. `github.head_ref` and `base_ref` are set. Hagane fires no other type (closed among them), and the workflow linter warns on those.
   - `merge_group` (00089: a merge queue's candidates, for whoever queued them)
   - `pull_request_review` and `pull_request_review_comment`
   - `issues` and `issue_comment`
   - `release` (done, when one is published: daily-use.md §3)
   - `schedule`
   - `workflow_dispatch`
   - `workflow_run` and `repository_dispatch`
   - `label`, `fork`, `check_run` and `check_suite` (00288)
2. **Read the workflows from gitdb** at the event's source commit (§4 picks which commit). It reads `*.yml` and `*.yaml` in the first of `.forgejo/workflows`, `.gitea/workflows` and `.github/workflows` that exists, with one tree read and one blob read per file. Only blobs under 256 KiB are parsed.
3. **Filter and plan:**
   - Match `on:` and the filters (`branches`, `tags`, `paths` against the push's or PR's changed paths, `types`).
   - Skip-CI markers in the commit message or PR title skip the run.
   - A `synchronize` for a sha that already has a `pull_request` run is skipped.
   - Parse errors still make a run, failed, with the error as its message.
4. **Create** the run and its jobs in one transaction, with the outbox event `workflow_run.requested`. Jobs whose `needs` are met are `queued`; that `NOTIFY`s their scopes.
5. **Required workflows** (architecture §5, item 6) join here (§6).

**Events Hagane itself causes** carry their actor:

- A merge-queue landing is attributed to whoever queued each pull request (00049).
- An auto-merge is attributed to whoever turned it on.
- Events from bots and agents go through §4's policy.
- What a job does with its own token (the enterprise's Actions bot) runs no workflows, except the dispatches and a held `pull_request` (§4, "a job's own token").

An event with no principal behind it (Hagane itself, per 00049) triggers nothing.

## 4. Trust: which workflows, which secrets, which runners

Every run is given one **trust level** when it's created. Everything downstream reads that level, not the event, so the policy lives in one function (`actions.Trust`) with a table test.

| Who and what | Workflows from | Secrets and variables | OIDC | Runners | Job token cap | Approval |
|---|---|---|---|---|---|---|
| A **person with write**: push, or a same-repo PR | the head commit | yes | yes | standard | as `permissions:` asks | none |
| A **fork PR** from a person who is trusted (write on the base, or an `actions_trust` row) | the head commit | no (fork) | no | standard | read | none |
| A **fork PR**, untrusted poster | the **base** commit | no | no | standard | read | **needed**, with actions.approve: once, always (writes trust), or deny |
| `pull_request_target`, and default-branch events (`issues*`, `issue_comment`, `workflow_run`, `repository_dispatch`, `schedule`, `delete`, `label`, `fork`, `check_run`, `check_suite`) | the **default branch** tip | yes | yes | standard | as asked | none |
| **An Actions job's own token** (`GITHUB_TOKEN`: the enterprise's Actions bot): push, merge, release, issue, label, tag, check and the rest | – | – | – | – | – | **nothing runs**. Its `workflow_dispatch` and `repository_dispatch` run, and its PR's `pull_request` (opened, synchronize, reopened) waits for approval; both as the bot row below |
| **A bot or agent**: push, or its PR, from a fork or not (**trusted-workflow policy**) | the **default branch** tip, never the pushed ref | **no**, unless the policy file grants them by name (00600) | only if a ruleset grants it | **`agent` class only**, and only org- or repo-scoped | read, unless a ruleset widens it | **none** for review tiers at or below the policy's threshold, else as a fork PR |

Notes:

- **The trusted-workflow policy is what replaces forge-operator's three-repo layout.** It closes both escapes the layout was built for:
  - Workflows from the pushed branch running with secrets: a bot's push never picks its own workflows.
  - Job tokens that can always write: tokens are capped, and the cap is enforced (§5).
- Agent runs schedule **only on `agent`-class runners**, which can't be enterprise-scoped. So an instance-wide runner never takes agent work (architecture §5, #2). A standard runner never takes an agent run, even when the labels match.
- **The escape spike** (architecture §5, #10) runs against this table before A5 lands: an agent PR that edits `.github/workflows` must not run its edit, see a secret, or write with its token.
- *As built (A5):* `actions.Trust` is the table, with a table test. Whether a pull request is a fork's comes from the database, never the event's payload. An untrusted fork's run and its jobs are `waiting`, which only approval moves; `repo.actions.approve` (writers; never agents) approves once, or always (an `actions_trust` row), or denies. A rerun of a run that wasn't approved waits again. `pull_request_target` runs the default branch's workflows at its tip, as that commit, so a default checkout is no one's change. Agent runs need no approval until `workflow_policy` brings the threshold (A8). The escape spike is `TestEscapeSpike`.

- *As built (default-branch events, 00114, `actions_default.go`):* `issues`, `issue_comment`, `workflow_run` and `repository_dispatch` run the default branch's workflows at its tip.
  - **`issues`** has GitHub's types except those Hagane has no event for (`transferred`, `pinned`, `unpinned`). **`issue_comment`** covers pull requests' comments too; `github.event.issue.pull_request` says it's one. As on GitHub, anyone who can open an issue can start these, and they get secrets: pass an issue's text to a script through `env:`, never inside `run:`.
  - **A confidential issue runs nothing**, nor does an event from while it was one: everyone with `repo.actions.read` reads a run's logs. Making an issue confidential later doesn't take back what earlier runs were given.
  - **What a job does to an issue with its own token runs nothing**, so a workflow that comments can't start itself.
  - **`workflow_run`** needs `workflows:` (names, or paths), and takes `types` and `branches`. It's for whoever the first run was for, with agent trust if that run had it. A chain stops three runs deep (`workflow_runs.chain`), as on GitHub. After a fork's pull request it still gets secrets, as on GitHub, so it must treat that run's artifacts and branch name as untrusted.
  - **`repository_dispatch`** comes from `dispatchRepository` (`POST /repos/{owner}/{repo}/dispatches`, `repo.actions.write`), whose `client_payload` is up to 32 KiB of JSON. GitHub's is a little under 64 KiB.
  - `github.event` is cut to fit a run (64 KiB): an edit's `changes` are dropped first, then the texts of the issue and comment are shortened.
  - These runs post no commit status: they aren't checks of the commit the default branch happens to be at. A workflow that doesn't parse makes no failed run for them; the push that broke it did.
- *As built (workflow lockfiles, 00330, [workflow-lockfiles.md](workflow-lockfiles.md)):* the workflow directory's `actions.lock` (GitHub's format) is read at the same commit as the workflows, so this table decides whose lockfile a run gets, too. A workflow it has runs its steps' actions at the locked commits. One it hasn't runs as written, unless a `workflow_lockfile` rule requires it.

- *As built (more triggers, 00288, `actions_more.go`):* `create`, `delete`, `label`, `fork`, `check_run` and `check_suite`, with GitHub's payloads as far as Hagane has the fields.
  - **`create`** comes with the push of a new branch or tag, over git or through the API and SPA, and runs at it, as that push does (the same trust; a bot's or agent's reads the default branch's workflows). Its runs post commit statuses, like the push's. GitHub makes no `create` when more than three tags are pushed at once; Hagane makes one for each.
  - **`delete`** runs the default branch's workflows at its tip, for a branch or tag deleted. Both carry `ref` (the short name), `ref_type` and `pusher_type`; `create` also `master_branch` and `description`. Neither takes filters, as on GitHub: test `github.event.ref_type` in `if:`.
  - **`label`** is a repo's label created, edited or deleted (not an org's), with `types` and GitHub's `changes` (`name`, `color`, `description`, each with `from`).
  - **`fork`** runs in the repo forked, for whoever forked it, with the new fork as `forkee`. A fork into another enterprise runs nothing: the fork may be private there.
  - **`check_run`** has the types `created`, `completed` and `rerequested` (`requested_action` needs buttons, which Hagane has none of). One created completed is `created` and then `completed`. **`check_suite`** has `completed`, as GitHub's workflows do. Hagane has no suites (check-runs.md, decision 1), so a suite is one creator's check runs on a commit, with an id derived from the three, and it completes when the latest run of each of its names has. Its conclusion is the first of `action_required`, `cancelled`, `timed_out` and `failure` any run has, else `skipped` or `neutral` when all are, else `success`. `pull_requests` lists the repo's own open pull requests at that commit.
  - `rerequestCheckRun` (`repo.statuses.write`) asks a check run's creator to run it again: only the event, for its webhooks and workflows. An Actions job's is a 409: rerun the job.
  - **No loops.** As on GitHub, an Actions job's own check runs make no `check_run` or `check_suite` events (`workflow_job.*` covers them), and nothing a job does with its own token (the enterprise's Actions bot) runs `create`, `delete`, `label`, `fork`, `check_run` or `check_suite`: a workflow that tags, labels or posts a check can't start itself. Since 2026-12-28 that holds for every event (below). Other bots and agents run them with agent trust, on agent runners, as their other events do. A person's token used by a workflow can still loop, as a PAT can on GitHub.
  - `check_run` and `check_suite` workflows run with secrets for whoever can post a check (`repo.statuses.write`), as `issues` does for whoever opens one; their summaries and text reach `github.event` cut to 10,000 bytes each.

- *As built (a job's own token, decided 2026-12-28, `actions.go`, `byJob` in `actions_more.go`):* what a job does with its own token runs no workflows, on any event, so a workflow that pushes, merges or publishes with `GITHUB_TOKEN` can't start itself. This follows GitHub's "Triggering a workflow from a workflow" (docs.github.com, read 2026-12-28), exceptions included:
  - **Nothing runs** for its `push` (over git, or a commit, branch or file change through the API and SPA), `create`, `delete`, a merge it makes (the merge's push), `release`, `issues`, `issue_comment`, `label`, `fork`, `check_run` or `check_suite`. Whose it was comes from the database (`hagane_actions_by_job`, 00288): the push's pusher, or the principal an API write acted for.
  - **`workflow_dispatch` and `repository_dispatch` run**, as GitHub's always do, with agent trust like any bot's (the bot row of the table). Chaining dispatches is deliberate, as on GitHub; `workflow_run` still stops three runs deep.
  - **A pull request it opens, reopens or pushes to** (`opened`, `synchronize`, `reopened`) runs `pull_request` held for approval, as GitHub's now do ("Approve workflows to run"): agent trust, `waiting` until someone with `repo.actions.approve` approves it once (never always: it's an agent run). `pull_request_target` doesn't run for it; GitHub's exception names `pull_request` alone.
  - **Its push to the default branch still moves the schedules**: they're always the default branch's, whoever pushed.
  - Unchanged: other bots, agents (an agent task pushes and opens its pull request with the agent's token, not the job's), people's tokens and PATs, which can still loop as on GitHub; `workflow_run`, for whoever the first run was for; `merge_group`, for whoever queued each entry, since the queue waits on its checks; `agent_task`, for its agent; `schedule`. Tested by `TestJobTokenTriggers`.

## 5. Tokens

### 5.1 The job token (`GITHUB_TOKEN`, `GITEA_TOKEN`, `FORGEJO_TOKEN`)

- **A Hagane credential**, made for the task: a `credentials` row with `run = actions:<run>/<job>/<attempt>` (00028), so every audit record a job makes names its run.
  - Its principal is the enterprise's **Actions bot**, a `bot` principal Hagane makes per enterprise.
  - On-behalf-of is the run's actor, so audit says "Actions, for alice, in run 123".
- **Scoped to the run's repo**, with permissions mapped from `permissions:` onto Hagane's catalogue, and capped by the trust level:
  - `contents` maps to repo.contents and repo.branches.
  - `pull-requests` maps to repo.pulls: read gives repo.pulls.read; write adds repo.pulls.create, repo.pulls.triage and repo.labels.write, and with `contents: write` repo.pulls.merge. It is what the `pulls:read` and `pulls:write` token scopes grant (but merging, which the scope holds alone), and it follows GitHub's table ("Permissions required for GitHub Apps"), where `pull-requests` covers a pull request's issue-shaped operations and the repo's labels and milestones. Merging there is `contents: write`.
  - **Pull requests are issues too.** As on GitHub, it is enough to open, read, review, comment on, label, assign, react to and read the timeline of a pull request without `issues`. On a row of kind `pull` each issue permission or its counterpart counts: repo.issues.read or repo.pulls.read, repo.issues.create or repo.pulls.create, repo.issues.triage or repo.pulls.triage. On a row of kind `issue` only the issue permission does, so a pulls-only token opens, reads, comments on, labels and assigns no issue. The repo's labels and milestones, which both share, are read by either.
    - In the store: the pull request's row, number and events (00570); its comments, reactions, labels, assignees, the repo's labels and milestones, `hagane_reads_kind` (references, notifications, chat) and search (00620, `hagane_issue_kind_perms`, `hagane_request_on_issue`). Confidentiality (`hagane_sees_issue`) still applies on top. The per-row policies (issue_comments, reactions, issue_events) check the issue permission first and look the issue's kind up only for a request without it, so a request that has it pays what it did before 00570.
    - In the server: an operation has one `x-permission`, which can't say "either". An issue operation that a pull request's permission also does says so with `x-permission-pull` (specgen checks that it is the counterpart and adds the scopes that grant it). The middleware lets the counterpart through only once it has looked the path's `{number}` up, under row security as the request: a pull request passes; an issue, a pull request the caller can't read and a number with nothing are refused alike (403, so nothing tells them apart). On a pull request (and on any `/pulls/{number}` operation) the request's permissions then hold each held counterpart's issue permission too, so the handlers' own checks (an author's own edit, a triager's) go by what the row is. Without `{number}` (`listLabels`, `listMilestones`) the counterpart counts outright. `make policy` reports a new or changed `x-permission-pull` as a loosening.
    - Roles don't widen: repo.pulls.triage is the write role's, which has repo.issues.triage already, and the read role holds both read and create pairs. An agent's run is still capped by its role.
  - `issues` maps to repo.issues.
  - `statuses` maps to repo.statuses.
  - `actions` maps to repo.actions.
  - The default is `contents: read` and metadata read.
  - Any key Hagane doesn't know fails the job up front rather than being dropped silently.
- **Revoked when the task ends**, and refused outside the running state.
- **It works for git too.** gitdb asks Hagane's AuthzProvider for every op, so the same token checks out over HTTPS, and stops working the moment the task ends. That needs no gitdb change, because gitdb already accepts Hagane's tokens (M5.A2).
- *As built (A3):* audit names the bot and the run, not the run's actor as on-behalf-of. Git doesn't take the token directly: Hagane serves git by proxy and exchanges a job token, request by request, for a short git token of the bot scoped to the repo, so the job never holds a credential gitdb accepts. `id-token` grants nothing until A6.
- It's sent to the runner once, in `Task.secrets`/`context.token`. The **request-key recovery** path re-issues it, bound to the runner and the key, as Forgejo does.

#### 5.1.1 Reading other repos (#24, 00007)

A workflow often checks out a second repo: Hagane's own `setup` action checks out `hyperspike/gitdb`. GitHub lets `GITHUB_TOKEN` read public repos, and a private one whose "Actions access" setting lets in the org's repos. Hagane does the same, read-only:

- **The rule** is one store function, `hagane_job_cross_repos_perms(task, permissions, repos)`, used by the API (`hagane_effective_repo_perms`, `…repos_perms`), by git (`hagane_actions_git_cross` for the proxy's exchange, `hagane_gitdb_check` for gitdb's question about the Actions bot) and by Git LFS. A job's token reads another repo, while its task runs, when:
  - the repo is **public**: the read role's permissions, as anyone has them; or
  - the repo is in the **job's org** and its admins set `access_level: organization` (`PUT /repos/{owner}/{repo}/actions/access`, `repo.settings.write`, audited `actions.access.set`): the read role's permissions **within the job's own** (`permissions: {}` reads nothing there, `contents: read` clones).
  - An **untrusted** fork pull request's run reads public repos only. `trusted`, `fork` (a trusted author's fork) and `default` runs read both.
  - An **agent's** run (trust `agent`) reads another repo, public or not, only where its admins also set `agents: true` (default off), and never one that hides files from agents (`hagane_agent_hidden_of`).
  - Never a write: the permissions are the read role's, the git token Hagane signs names only that repo with `max_role: read`, and a push is 403.
- **It narrows what was there.** Through the API, a job's token used to read what the Actions bot saw by visibility: public, `limited`, and every `internal` repo of its enterprise, whatever its run's trust. It now reads only what the rule allows. Over git it read nothing but its own repo.
- **Every read is audited**, in the read repo's enterprise and org, so its owners see who reads it: `actions.repo.read`, with `via` (`git`, `api` or `lfs`), the operation (the git service, the API operation, `read` for LFS), the reading repo (`source`), the run, job, attempt, task and trust, and `access` (`public` or `organization`). The API writes it outside the request's transaction (a read's is read-only) before the handler runs; a read that can't be recorded is refused (503). Git records each exchange, so a clone is two or three records. Listing repos with a job's token is filtered by the same rule but not audited per repo.
- Changing the setting tells gitdb to ask again (trigger `repos_actions_access_authz`). It travels with the org export (`actions_access`, `actions_access_agents` in `repo.json`).
- Not done: an enterprise-wide level (GitHub's `enterprise`) and the `user` level. The setting is only what a job's token may read; it doesn't change where Hagane itself looks up reusable workflows.

### 5.2 The runtime token

The runtime token (artifacts, and the cache scope) is an HS256 JWT keyed from a sealed per-enterprise secret, valid only while the task runs, with Forgejo's claims (`scp`, task, run and job ids, `ac`).

### 5.3 OIDC (`id-token: write`)

- **Endpoint:** `GET /api/actions/_apis/pipelines/workflows/{run}/idtoken?audience=`, signed by **Hagane's issuer**, under its own issuer URL `…/api/actions`, with its own discovery and JWKS.
- **Claims** are GitHub-shaped (`repository`, `ref`, `sha`, `workflow`, `job_workflow_ref`, `run_id`, `actor`, `event_name`, `environment` and so on). Clouds' trust policies are written against those claims.
- **`sub`** is `repo:<org>/<repo>:ref:<ref>`, `:pull_request` or `:environment:<name>`, as on GitHub. Forgejo's id-laden form isn't copied. The id-based claims (`repository_id`, `repository_owner_id`) are there for policies that want rename safety.
- **Not for untrusted runs**, nor for bots and agents unless a ruleset grants it.
- **Key type: RS256** (decided 2026-12-21). Federation into AWS, GCP and Azure is required, and they differ:
  - **Microsoft Entra** documents only RS256-signed tokens from external issuers, and expects `"use": "sig"` on each JWKS key.
  - **AWS** IAM accepts RS256 and ES256.
  - **GCP**'s docs didn't give a clear list in the check; RS256 is what GitHub's own tokens use, so every federation accepts it.

  So the Actions issuer signs **RS256** with an RSA-2048 key of its own: a Transit `rsa-2048` key with PKCS#1 v1.5 signatures in production, or a DB key in development. Its JWKS sets `use: sig` and `alg: RS256`. Hagane's other tokens (gitdb and the registry) stay ES256 on the existing issuer.
- **A6's exit** includes a real federation into each of the three clouds, done by hand once, with the trust-policy snippets kept in the docs.
- *As built (A6, OIDC):* the issuer is `issuer.Issuer` with `Alg: RS256` and keys of its own (signing_keys purpose `actions`, or Transit `rsa-2048`). The request token is the job token, and the URL is given only to jobs that may have one (`id_token`, refused by the database for runs that may not write). Tokens last 10 minutes and are audited (`actions.oidc.issued`). The snippets are in [the OIDC guide](../guides/actions-oidc.md); **the hand federation into the three clouds is still to do.**
- *As built (A6, artifacts):* the runtime token is a JWT with Forgejo's claims, but Hagane never verifies its signature: it looks the token up by its hash (`job_tasks.runtime_hash`), so each token is signed with a random key that's then thrown away, and no sealed per-enterprise secret is needed. Neither runner's cache reads `ac` (§8 has what they do instead): caches don't cross repos, but may cross trust levels within one. Signed URLs are keyed by the token's hash, so they end with the task. `downloadArtifact` streams the artifact rather than redirecting to a signed URL. GitHub's own upload and download actions refuse non-GitHub hosts, so jobs use Forgejo's forks ([the guide](../guides/actions-artifacts.md)). Deleting the blobs of expired artifacts, and of runs that are gone, is A7's housekeeping.

## 6. The rules engine

Two new rule types join the rulesets, next to required_status_checks and the commit rules:

- **`required_workflows`**: `{repository, path, ref}`, where the ref is pinned to a sha or tag. Every PR, and every push to a matching branch, runs that workflow from its own repository, whatever the target repo's files say, with the target's trust level.
  - Its jobs' statuses are required, as if listed in required_status_checks.
  - The repo can't edit it, and can't skip it with skip-CI.
  - Evaluate mode runs it without blocking.
  - *As built (A8, 00067):* the ref is a full sha or `refs/tags/NAME`, and the rule's author must be able to read the file there (checked on create and update), in a repo of the ruleset's enterprise. The run's workflow is the key `OWNER/REPO/PATH@REF`, which no file of the target can be, and its `source_sha` is the required repo's commit. Merging checks the required run at the head (success or skipped), not a status, since the target's own workflow could post the same context; it reports as a `status_checks` blocker. A run's `on:` is ignored for the workflow it requires. Not yet: batches in a merge queue don't run required workflows (they gate entry instead), and nothing stops the target's workflow from being named the same in the UI.
- **`workflow_policy`** sets the trusted-workflow knobs per org or repo:
  - the agent approval threshold (a review tier);
  - whether OIDC is granted to agent runs;
  - the most an agent job token may hold;
  - whether fork PRs need approval for first-time contributors only, or for everyone untrusted.
  - *As built (A8, 00066):* review tiers are S5's (Codeboard's classifier), so the threshold is `agent_approval`: `never`, `paths` (a change touching `agent_approval_paths`, or one not known, such as a new branch's) or `always`. Paths are the floor the tiers will build on. The other knobs are `agent_oidc`, `agent_token_permissions` (by `permissions:` key) and `fork_approval` (`all_untrusted` or `first_time`: a merged pull request here). Policies combine most restrictively: the strictest approval with paths combined, and OIDC, writes and `first_time` only where every applicable policy grants them. *As changed (00069):* `agent_oidc`, `agent_token_permissions` and `fork_approval` left the ruleset. Whoever can write rulesets could loosen with them alone, so they now count only from the org's policy file (`.hagane/actions-policy.yml` in a repo named by `setOrgActionsPolicy`), and only while an enterprise ruleset with no bypass actors (00070) requires an approval and a code owner's review on that repo's default branch, and CODEOWNERS owns the file. Org owners can't change or bypass that guard, so naming another repo gains them nothing. The file's reading is cached by policy repo and commit. Rulesets keep `agent_approval`, and their approval tightens the file's. A run records its grants (`policy_approval`, `agent_grants`, `agent_oidc`), and `hagane_actions_add_job` and the OIDC functions check jobs against them. An agent run's OIDC subject is `repo:o/r:agent:...`, so CI's trust policies don't take it. "Approve always" is refused for agent runs. *As changed (00600):* the file's `agent_secrets` and `agent_variables` grant agent runs chosen secrets and variables by name, narrowed to agents, workflows and environments; a run records them (`agent_inputs`) and `hagane_task_inputs` gives its jobs nothing else ([agent secrets](agent-secrets.md)).

**Statuses:**

- Jobs report as commit statuses (00045), with context `<workflow> / <job> (<event>)` and the description "Successful in 1m3s" or "Failing after 12s".
- A status isn't re-posted when unchanged.
- Cron runs post none.
- So required checks, auto-merge and the merge queue already work with Actions, with no new code on that side.

## 7. The runner protocol

| RPC | Hagane |
|---|---|
| `Ping` | as is |
| `Register` | Takes a registration token (hashed lookup, single scope, expiry). Stores the runner's labels, version and capabilities, and gives back its uuid and token. The token is sha256-hashed at rest and compared in constant time. |
| `Declare` | Updates the labels, version and capabilities. |
| `FetchTask` | Long-polls on the runner's scopes' `tasks_version` and returns a task only when it moved. Picks queued attempts the runner may take: scope (repo, then org, then enterprise), **class**, `runs-on` ⊆ labels (empty on either side matches nothing), concurrency. Order is priority, then queued time. `task_capacity` and `additional_tasks` are honoured. Assignment is `UPDATE … WHERE runner_id IS NULL … FOR UPDATE SKIP LOCKED`. |
| `FetchSingleTask` | The same, for one attempt's handle. |
| `UpdateTask` | Step states and the result. On the final result: revoke the token, post the status, release `needs`, finish the run, and add outbox events `workflow_job.completed` and `workflow_run.completed`. |
| `UpdateLog` | Acks by stored line count. A duplicate is ignored; a gap returns the ack. `no_more` seals the log into a blob; writes after it get `AlreadyExists`. |
| `UpdateStepSummary` | 1 MiB per step. |

**Housekeeping** runs as a leader-elected job (a Postgres advisory lock):

- Zombie tasks after 10 minutes without an update.
- Endless tasks after the job's `timeout-minutes`, 6 hours at most.
- Abandoned queued jobs after 24 hours.
- Offline runners after 14 days, as on GitHub (24 hours until 00278), and ephemeral runners when their task ends.

- *As built (A7, housekeeping):* one round a minute (`hagane_actions_housekeep`, 00062). Servers take turns through a transaction-scoped advisory lock, not a leader. A stuck task, a timed-out task and an abandoned job end as `failure`, `failure` and `cancelled`, as in Gitea. Word from the runner is an update or a stored log line. `timeout-minutes` must be a number, otherwise it's 6 hours. Removing a runner is a soft delete. Expired artifacts, pending artifacts whose task ended, and runs finished over 365 days ago (unless a legal hold covers their repo) go in the same round. A blob outlives its row only in `blob_garbage`, which a trigger fills however a block row goes, a repo's cascade included; the round then deletes those blobs from the store. Logs stay in Postgres, so they go with their runs; sealing them into blobs is still to do.

**Concurrency** (`concurrency:` on the workflow or job) supports both queue-behind and `cancel-in-progress`.

- *As built (A7, concurrency):* 00063. Groups are evaluated when the run is planned, with the github context (`github.workflow` is the workflow's name) and the job's matrix, so `needs` and `vars` read as empty. A run or job entering its repo's group cancels the one waiting there, and with `cancel-in-progress` the one running. A job enters when it's queued (a trigger), so a rerun enters again. `hagane_runner_take` skips a job whose run's group or own group has another one running. A run or job leaving its group moves the tasks version, so runners ask again.
- *As built (matrix fail-fast, #25):* `strategy.fail-fast` (on by default, and an expression is evaluated when the run is planned) marks each of a matrix's jobs `fail_fast`. When one of them fails, whichever way (its runner's result, a timeout, a lost runner, a rejected deployment), a trigger cancels its siblings: the jobs of the same run and call with the same key that are still waiting, blocked, queued or running. A running sibling's runner hears so at its next report. Jobs that need the matrix are then skipped. A job with `continue-on-error: true` never fails its siblings, and `fail-fast: false` runs the rest on.
- *As built (A7, schedules and dispatch):* 00064. Schedules are the default branch's `on: schedule` crons, in UTC (robfig/cron's standard parser, so `@daily` works too). The trigger worker rebuilds them on each push to the default branch. A due one fires once at the commit it was last rebuilt from, for whoever pushed it, with `default` trust (agent trust when an agent pushed it); one missed while Hagane was down fires once, not once per missed time. `dispatchWorkflow` checks the inputs as GitHub does and emits a `workflow.dispatched` outbox event, from which the trigger worker makes the run, so a dispatch is audited in the caller's transaction like any write. A run now keeps its event's payload (`event_payload`), which its tasks get as `github.event`: a dispatch's `inputs`, a schedule's `schedule`, and a pull request's number. A disabled workflow (`workflow_settings`) isn't triggered by anything.

## 8. Secrets, variables, artifacts, cache, logs

- **Secrets:**
  - Write-only through the API (`PUT …/actions/secrets/{name}`), sealed by the server.
  - Unsealed only when a task is assigned, and only for a trust level that gets them.
  - The repo overrides the org.
  - The audit log records **which secrets each task received** (`actions.secrets.delivered`, by name). The architecture requires secret access by Actions to be audited (§4.6).
  - Runners mask them; Hagane also masks exact values in sealed logs before they're stored as blobs, as a second line.
- **Variables:** org then repo, the repo winning, in `vars`. Withheld from untrusted runs.
- **Artifacts v4** (the Twirp `ArtifactService` that `actions/upload-artifact@v4` uses):
  - Uploads go through Hagane to the blob store.
  - Download URLs are HMAC-SHA256 over length-prefixed fields, valid 60 minutes, and only while the task runs, as in Forgejo.
  - There's a per-org quota.
  - **v3 is left out** at first. Only `upload-artifact@v3` uses it, and GitHub has retired it.
- **Cache:** **the runner's**, since both runners ship a cache server. Hagane only puts the `ac` scope claim in the runtime token, so caches don't cross repos, or cross trust levels within one.
  - *As found (2026-12-22):* neither runner reads `ac`. Both scope entries by the task's `repository`, so caches don't cross repos. forgejo-runner also write-isolates a `pull_request` job by its `ref`: the job reads the repo's cache, but what it writes only its own pull request's later runs see. It fails a `pull_request` job whose ref isn't `refs/pull/…` before it starts. gitea-runner has no isolation, so on it a fork's approved run can write an entry a `main` build later restores. Agent runs take only `agent` runners, whose caches are their own, unless an operator points both classes at one external cache server: forge-operator must not.
  - *As changed:* every pull request's run is at `refs/pull/N/head`, a same-repo head mirrored there as a fork's is (with `ref_name` `N/head`, as GitHub's `N/merge`), so forgejo-runner isolates each one. `TestRealRunners` runs a `pull_request` job on both runners with their cache on.
  - **Next:** Hagane serves the cache itself (§8.1, A9).
- **Logs:**
  - The API serves a running log from Postgres (`?offset=`) and a finished one from the blob store, with Range support.
  - The SPA tails by polling with an ETag, like the other pages.

### 8.1 The cache, served by Hagane

*Decided 2026-12-22.* Neither runner's cache can be trusted to keep trust levels apart (§8), so Hagane serves the cache itself, as it does artifacts. Then the trust table decides what a job may restore, whichever runner takes it.

- **The protocol is `@actions/cache`'s v1 REST API**, the one both runners' cache servers speak. The toolkit uses it on any host other than github.com, and Forgejo's `actions/cache` fork speaks it too. It's served at `/api/actions_cache/`, under `_apis/artifactcache/`:
  - `GET cache?keys=&version=` looks an entry up: 200 with its `archiveLocation`, or 204.
  - `POST caches` reserves a key and version, and `PATCH caches/{id}` uploads a chunk at its `Content-Range`.
  - `POST caches/{id}` commits the entry once its chunks cover `[0, size)`.
  - `archiveLocation` is a signed URL, HMAC-SHA256 keyed by the task's runtime-token hash as artifacts' are. So it ends with the task. It takes `Range`, because the toolkit downloads in parallel ranges.
- **Requests carry the runtime token** as a bearer credential (the toolkit sends `ACTIONS_RUNTIME_TOKEN`). Hagane finds the running task by the token's hash, and from it the run's repo, ref, trust and pull request base.
- **Scopes follow GitHub's, plus a trust tier.** An entry belongs to a repo, a ref and a tier. The tier is `trusted` for runs of trust `trusted` and `default`, and `isolated` for `fork`, `untrusted` and `agent`.
  - A run **writes** only at its own ref and tier.
  - A run **reads**, in order: its own ref and tier, then `trusted` entries at its pull request's base branch, then `trusted` entries at the default branch. In each scope it tries the exact key, then the key and restore keys as prefixes, newest first, as both runners do. The version must match.
  - So a fork's, an untrusted poster's or an agent's write is never restored by a trusted run, not even at the same ref (an agent's push to `main`). A pull request's own writes stay with that pull request (`refs/pull/N/head`).
  - `pull_request_target` runs are `trusted` at the default branch, as on GitHub. A workflow there that checks out the pull request's head and caches what it built poisons the default branch's cache. That's the known `pull_request_target` hazard, and the guide says so.
- **Entries don't change once committed.** Reserving a key and version that are already there, in the same scope, gets 409. The toolkit treats that as another job making the entry, and skips the save.
- **Chunks are blobs** in the blob store, as artifact blocks are, keyed `caches/<repo>/<entry>/<offset>`. A commit checks that the chunks tile the entry exactly. A chunk is at most 64 MiB, and an entry at most the repo's quota.
- **Quota and eviction:** each repo gets `HAGANE_ACTIONS_CACHE_QUOTA` bytes (10 GiB by default, as GitHub's), not counted against the artifacts' quota. A commit evicts the repo's least recently used entries until the new one fits, as GitHub's does, and the chunks of a repo's uploads in progress are held to the quota too (00072). Housekeeping drops entries unused for 7 days, and reservations whose task has ended; their chunks go through `blob_garbage`.
- **The runners are pointed at Hagane** by configuration, with no patches: `cache.enabled: false`, and `ACTIONS_CACHE_URL` in `runner.envs`. forge-operator's driver writes it. A runner left on its own cache still works, without these guarantees, and the guide says so. Hagane can't see which cache a job used.
- *As built (A9, 00071):* the API is served under `/api/actions/`, so `ACTIONS_CACHE_URL` is `<url>/api/actions/` (`actions.CacheURL`). Both runners take the same configuration. gitea-runner 1.0.8 refuses `cache.external_server` without an `external_secret`, and then registers each job's token with the cache server, which Hagane has no use for. With its cache off, it passes `runner.envs` through, as forgejo-runner does. The scopes are `hagane_actions_cache_scope`. Eviction past `HAGANE_ACTIONS_CACHE_QUOTA`, at a commit (00072) and in housekeeping, goes by each repo's running total, newest used first; a repo's commits take an advisory lock, so two can't fit in the same room. `TestActionsCache` covers the scopes and the refusals. `TestRealRunnersCache` has both stock runners give a host step Hagane's cache, which it drives with curl: a fork's pull request restores main's entry, and main's next run doesn't restore the fork's. `TestRealActionsCache` does the same with GitHub's `actions/cache/save@v4` and `restore@v4`, fetched from github.com, so it runs only with `HAGANE_ACTIONS_NETWORK=1`; it passed on both runners on 2026-12-22. [The guide](../guides/actions-cache.md) has the configuration.
- **Not in v1:** the v2 Twirp cache service (`ACTIONS_CACHE_SERVICE_V2`), which uploads with Azure's blob SDK; a page for people; and audit records of jobs' saves and restores, which would be noise. *As built (00073):* people list a repo's entries (`listActionsCaches`, repo.actions.read) and delete one or every one with a key, at every ref or one (`deleteActionsCache`, `deleteActionsCachesByKey`, repo.actions.write, audited as `workflow.cache.deleted`). Deleting by key is how a poisoned entry is purged.

## 9. API

These are new operations in the spec, each with `x-permission` and `x-audit` as usual. The new permissions get the security review that every policy loosening gets.

- **Runs and jobs:**
  - `listWorkflowRuns`, `getWorkflowRun`, `listRunJobs`, `getJobLogs`
  - `rerunWorkflowRun`, `rerunFailedJobs`, `cancelWorkflowRun`
  - `approveWorkflowRun` (once or always), `denyWorkflowRun`
- **Workflows:** `listWorkflows`, `enableWorkflow`, `disableWorkflow`, `dispatchWorkflow` (inputs validated against `workflow_dispatch.inputs`).
- **Artifacts:** `listRunArtifacts`, `downloadArtifact` (a redirect to a signed URL), `deleteArtifact`.
- **Runners:** list, get, delete, and `createRunnerToken`, at repo, org and enterprise scope.
- **Secrets and variables:** list (names only for secrets), put, delete, at repo and org scope.
- **Settings:** Actions on or off per repo, and the fork-approval policy.
- **New permissions** (resources repo, org and enterprise):
  - repo.actions.read and repo.actions.write (rerun, cancel, dispatch)
  - repo.actions.approve
  - repo.secrets.write, org.secrets.write
  - repo.runners.write, org.runners.write, enterprise.runners.write
  - **Agents are denied** the secret and runner writes, and approval.
- **Events and webhooks:** `workflow_run` and `workflow_job` events in the outbox, with Gitea- and GitHub-shaped webhook payloads (a hook's `format`, 00098).
  - *As built (A8, 00065):* triggers on the runs' and jobs' status write the events, so every path that changes one is covered. The types are GitHub's actions (`workflow_run.requested`, `workflow_job.in_progress` and so on) and the payloads use GitHub's fields, status and conclusion, but they arrive in Hagane's own envelope (`api.Event`), as every event does. A GitHub- or Gitea-shaped envelope, with `X-GitHub-Event` and the like, would be a per-hook format option for all events, not these alone; it isn't built.

- **Environments and deployments** (00125, 00284): protected environments with reviewers, refs, wait timers and protection rules, and deployments from outside tools beside the jobs'. See [deployments](deployments.md).

## 10. forge-operator

- **Runners stay the operator's.** It deploys gitea-runner with the Kubernetes backend and Cilium FQDN egress, unchanged.
- **The operator's Hagane driver** creates registration tokens through the generated client (`createRunnerToken` with `class: agent` for agent pools), and declares runners as CRs. It drops the three-repo layout for ForgeAgents.
  - That's open question 4 in the architecture, and the escape spike decides it.
- The operator gets its tokens with SPIFFE (S2 already accepts JWT-SVIDs for bots), so no long-lived admin token is involved.
- *As built (00292):* the driver's runners scale with demand: [runner autoscaling](runner-autoscaling.md) adds demand by label set, just-in-time one-job runners the scaler makes itself (no registration token reaches a pod), and removal only if idle. forge-operator's `HaganeRunnerScaleSet` uses them, with a bot token scoped `org:runners` in a Secret until SPIFFE.

## 11. Milestones

Each is one or more commits on main, with tests against real gitdb and, from A2 on, **real runner binaries**. The runners are built from the module cache in a test helper, like gitdbtest, and never shipped.

| | Milestone | Exit |
|---|---|---|
| **A1** | Runner service: the proto, Register, Declare, FetchTask with a hand-made task, UpdateTask, UpdateLog; runner tokens; tables | forgejo-runner **and** gitea-runner register and run a one-step `echo` job; its log is readable |
| **A2** | The trigger worker, the vendored jobparser, runs and jobs, `needs`, matrix, statuses | A push runs the repo's workflow; its statuses gate a required check |
| **A3** | Job tokens and `permissions:`; checkout through gitdb | `actions/checkout` works; a job's write with a read token is refused; the token dies when the job ends |
| **A4** | Secrets and variables, sealed and audited; the run, job and log API; rerun and cancel | A secret reaches a trusted job and is masked; the audit log shows its delivery |
| **A5** | The trust table: fork PRs, approval, `pull_request_target`, the trusted-workflow policy, agent runners | **The escape spike passes**: an agent PR's workflow edit doesn't run, sees no secret, and can't write |
| **A6** | OIDC (after the key-type check), artifacts v4 | A job gets a token a cloud trust policy accepts; upload and download an artifact |
| **A7** | Schedules, dispatch, concurrency, housekeeping, retention | Cron and dispatch runs; cancel-in-progress; zombie cleanup |
| **A8** | `required_workflows` and `workflow_policy` rules; `workflow_*` webhooks; the forge-operator driver | An org's required workflow runs on every repo's PRs and blocks merge |
| **A9** | The cache, served by Hagane (§8.1) | On both runners, a trusted run restores a trusted entry but never one a fork's run wrote |

## 12. Open questions

*Decided 2026-12-21:*
- **The parser:** vendor Gitea's MIT jobparser (§1.1).
- **Blob storage:** both S3 and a plain directory, behind one interface (§1.3). Tests use the directory, and MinIO in one integration test.
- **OIDC:** federation into AWS, GCP and Azure is required. The Actions issuer signs RS256 (§5.3).

Still open:
1. **The Gitea API compat shim** (architecture open question 3) matters here: tea, forgejo-release and Renovate in jobs call the Gitea API with the job token. A4 can measure what they call.
