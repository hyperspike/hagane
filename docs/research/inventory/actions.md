# Inventory: Actions (Forgejo v17.0.4)

Paths are relative to Forgejo v17.0.4. The proto is `code.forgejo.org/forgejo/actions-proto` v0.8.0. Items marked **[SEC]** are security-relevant.

## Behaviour to replicate

### Workflow parsing
- **Parsing is the runner's own act fork**, imported as a library: `code.forgejo.org/forgejo/runner/v13` (`act/jobparser`, `act/model`, `act/workflowpattern`), pinned at v13.3.0.
  - **Recommendation:** import the same library rather than reimplement it. *Superseded:* the runner is GPL-3.0-or-later, so the S4 design vendors Gitea's MIT jobparser instead ([design §1.1](../../design/s4-actions.md)). It handles matrix expansion, reusable workflows, `SupportIncompleteRunsOn`, job namespaces and expressions.
  - Refs: `modules/actions/{workflows.go,job_parser.go,github.go}`, `services/actions/{workflows.go,reusable_workflows.go}`.
- **Workflow files:** `*.yml`/`*.yaml` in `.forgejo/workflows`, `.gitea/workflows` or `.github/workflows`. Only the first of these directories that exists is used.
- **Events:** push, create, delete, fork, issues, issue_comment, pull_request_comment, pull_request, pull_request_target, pull_request_review, pull_request_review_comment, release, registry_package, gollum, schedule, workflow_dispatch.
- **Filters:** branches, branches-ignore, tags, tags-ignore, paths, paths-ignore, types. create, delete, fork, gollum, schedule and workflow_dispatch ignore arguments.
- **Parse errors** still create a run, with a PreExecutionError and a failure status.
- **[SEC] `permissions:` is not enforced.** It only produces a warning (`services/actions/notifier.go:836`).

### Triggering (`services/actions/notifier_helper.go`)
- **[SEC]** Events caused by the Actions bot user don't trigger workflows, except that a push to the default branch still refreshes schedules.
- Nothing runs for empty or archived repos, or when the Actions unit is disabled. Workflows can be disabled per repo.
- Skip-CI strings in the commit message or PR title skip the run.
- `pull_request_sync` is skipped if a `pull_request` run already exists for the same SHA.
- **Default-branch workflows** (`IsDefaultBranchWorkflow`): delete, fork, issue_comment, pull_request_comment, gollum, schedule, workflow_dispatch and issues*.
- **[SEC]** `pull_request_target` workflows come from the base commit, and `WorkflowSourceCommit` is set.

### Fork-PR trust and approval (`services/actions/trust.go`)
- Non-fork PRs never need approval.
- **Implicit trust:** the PR isn't from a fork, or the user has write on the Actions unit.
- **Explicit trust:** an `ActionUser` row with `TrustedWithPullRequests`.
- Restricted users are never trusted.
- **Which workflows run:**
  - Trusted poster: the head commit, with no approval.
  - Only the doer trusted: `pull_request_sync` uses the head commit. **[SEC]** Any other event uses **base-commit** workflows.
  - Neither trusted: `NeedApproval`.
- **Trust actions:** deny, once, always (stores the trust and approves pending runs), revoke (deletes it and cancels runs). Inactive rows are revoked by `CleanupActionUser`.
- Approval needs write on the Actions unit (`routers/web/repo/actions/view.go:302`).

### Secrets and variables
- **Secrets** (`services/actions/secret.go`, `models/actions/run_job.go:217`):
  - Scoped to owner plus repo; the repo overrides the owner. There are no global secrets.
  - **[SEC] `CanAccessSecrets`** is true when the run isn't a fork PR, or when `WorkflowSourceCommit` is set (base workflow).
- **`GITHUB_TOKEN`, `GITEA_TOKEN` and `FORGEJO_TOKEN`** all equal the task token.
- **Reusable workflows** get `secrets: inherit` or mapped secrets.
- **Variables** (`models/actions/variable.go:110`) merge global, then owner, then repo. **[SEC] Fork PRs get variables too**, ungated.

### Tokens
- **Automatic job token** (`models/perm/access/repo_permission.go:143`):
  - **[SEC]** On its own repo it gets **Write** across all units (Read for fork PRs).
  - On other repos it acts as the `ActionsUser` pseudo-user (public reads).
  - It is accepted only while the task is Running (`models/actions/task.go:204`).
  - Format: 40 hex characters, stored as a salted hash, looked up by the last 8 characters (`models/actions/utils.go`).
  - Accepted as Bearer, Token, a form field or the Basic password.
- **Runtime JWT** (`services/actions/auth.go`):
  - HS256, signed with the instance secret, valid 24h, accepted only while the task is running.
  - Claims: `scp: "Actions.Results:<run>:<job>"`, TaskID, RunID, JobID, `ac` (cache scope), `oidc_extra`, `oidc_sub`.
- **OIDC ID token** (`routers/api/actions/{id_token,oidc}.go`):
  - Endpoint: `GET /api/actions/_apis/pipelines/workflows/{run_id}/idtoken?audience=`, returning `{"value": jwt}`.
  - Default audience: `AppURL+owner`.
  - Issuer: `AppURL/api/actions`. Signed RS256. GitHub-style claims.
  - `sub` is `repo:owner-ownerID/name-repoID:ref:<ref>`, or `:pull_request`. A legacy v15 format also exists.
  - Discovery at `/api/actions/.well-known/openid-configuration`; keys at `/.well-known/keys`.
  - **[SEC]** OIDC is forced off for fork PRs unless the event is `pull_request_target`.

### Scheduling and runners
- **Runner scope** comes from its registration token: instance, owner or repo.
- **Queue order:** priority descending, then updated time, then id.
- **Label matching:** the job's `runs-on` must be a **subset** of the runner's labels. If either side is empty, nothing matches.
- **Assignment:** a CAS on `task_id=0`.
- **Concurrency:** unlimited, queue-behind (toggled by `CONCURRENCY_GROUP_QUEUE_ENABLED`), or cancel-in-progress.
- **Attempts:** each job attempt gets a UUID handle, which `FetchSingleTask` can target. Reruns go through `services/actions/rerun.go`.
- **Reusable workflows:** outer jobs resolve as placeholder tasks.
- **tasks_version** is kept per scope, and 0 is bumped to 1.
- **Ephemeral runners** get at most one task and are deleted when it ends (`services/actions/cleanup.go:145,170`).
- **Registration tokens:** one active per scope, stored **in plaintext**, reusable. Runner secrets are 40 hex characters, salted-hashed and compared in constant time (`routers/api/actions/runner/interceptor.go`).

### Commit statuses (`services/actions/commit_status.go`)
- One status per job, with context `"<workflow> / <job> (<event>)"`.
- Descriptions read "Successful in X" or "Failing after X". A status isn't re-posted if unchanged.
- **Cron runs post no statuses.**

### Logs, summaries, outputs, artifacts
- **Logs** (`modules/actions/log.go`):
  - While the task runs, logs live in dbfs as `<RFC3339Nano> <content>` lines, with a varint offset index.
  - `UpdateLog`: ack = stored line count. Duplicates are ignored, and a gap returns the ack.
  - On `no_more`, logs move to object storage at `<owner>/<repo>/<id%256 hex>/<taskID>.log[.zst]`. Later writes return `AlreadyExists`.
  - Retention is 365 days.
- **Step summaries:** 1 MiB cap per step.
- **Outputs:** keys over 255 characters or values over 1 MiB are dropped. Inserts are idempotent.
- **Artifacts v3:** `/api/actions_pipeline/_apis/pipelines/workflows/{run_id}/artifacts`, chunked PUT.
- **Artifacts v4:**
  - Twirp at `/twirp/github.actions.results.api.v1.ArtifactService/`: Create, Finalize, List, GetSignedArtifactURL, Delete, Upload (`comp=block|appendBlock|blockList`), Download.
  - **[SEC]** URLs are signed with HMAC-SHA256 over length-prefixed fields, last 60 minutes, and work only while the task is running.
  - Owner quota is enforced. Retention is 90 days, or the per-upload retention.
- **Cache:** **runner-side** (forgejo-runner's cache server or proxy). The forge only puts the `ac` claim in the JWT.

### Dispatch, schedules, timeouts, badges, UI
- **workflow_dispatch:**
  - Web: `POST /{repo}/actions/manual`, needing Actions write.
  - API: `POST /repos/{o}/{r}/actions/workflows/{id}/dispatches`.
  - Inputs are strings, with booleans coerced. The count is capped by `LIMIT_DISPATCH_INPUTS`, and required inputs are validated.
- **Schedules** (`services/actions/schedule_tasks.go`):
  - Re-detected only on default-branch pushes.
  - Uses `gdgvda/cron` with next = `Next(now+1min)`. Runs are created as the Actions user.
  - A spec that fails to parse isn't retried. Specs are cleared when Actions is disabled.
- **Timeouts:** zombie tasks after 10 minutes, endless tasks after 3 hours, abandoned jobs after 24 hours. Offline runners are cleaned up.
- **Badges:** `/{repo}/actions/workflows/{workflow}/badge.svg` and `/{repo}/badge.svg`.
- **Web UI:**
  - Run views: `routers/web/repo/actions/{actions,view,manual}.go` (list, view, log polling, rerun, cancel, approve, enable or disable a workflow).
  - Runner admin: `routers/web/shared/actions`.

## Compatibility surface for runners
- **Connect-RPC** under `/api/actions`:
  - `ping.v1.PingService/Ping`
  - `runner.v1.RunnerService/{Register, Declare, FetchTask, FetchSingleTask, UpdateTask, UpdateLog, UpdateStepSummary}`
  - Schema: actions-proto v0.8.0 `proto/runner/v1/{services,messages}.proto`.
  - **gitea-runner uses Gitea's `actions-proto-go`.** It probably shares `runner.v1` and the field numbers, but `FetchSingleTask`, `task_capacity`/`additional_tasks` and `UpdateStepSummary` are Forgejo additions. **Diff the protos** (spike 5).
- **Headers:** `x-runner-uuid` and `x-runner-token`, plus an optional `x-runner-request-key` for task recovery:
  - A fresh task token is re-issued on recovery.
  - Recovery is bound to runner plus key.
  - A per-key lock makes a concurrent duplicate fail with `Internal`.
- **Fields:**
  - `labels`; `agent_labels` and `custom_labels` are deprecated.
  - `tasks_version` long-poll: return a task only when the version differs.
  - The `Result` and `RunnerStatus` enums.
  - `Task.{id, workflow_payload (single-job YAML), context (Struct), secrets, needs, vars}`.
- **Task context keys:**
  - The GitHub context fields.
  - Tokens and URLs: `token`, `gitea_runtime_token`, `forgejo_runtime_token`, `forgejo_actions_id_token_request_token`, `forgejo_actions_id_token_request_url`, `gitea_default_actions_url`, `forgejo_default_actions_url`, `server_url`.
  - Run metadata: `forgejo_server_version`, `run_id`, `run_attempt`, `secret_source`, `ref_protected`.
  - Built in `services/actions/context.go` and `task.go:generateTaskContext`.
- **HTTP endpoints:** artifacts v3 and v4, the ID token endpoint, and OIDC discovery and keys.
- **Token formats:** as above. The v4 artifact URL query is `sig`, `expires` (Go layout `2006-01-02 15:04:05.999999999 -0700 MST`), `artifactName`, `taskID`, `artifactID`.
- **The job token must work against our git (gitdb router) and REST API**, for checkout and for tea/forgejo-release.

## Decisions for Hagane
- **Don't copy:**
  - `permissions:` going unenforced. **Enforce it.**
  - The repo-wide Write job token. **Default to read**, and widen it only through `permissions:`.
  - Variables reaching fork PRs. **Gate them like secrets.**
  - Plaintext registration tokens. **Hash them.**
- **Keep:**
  - No triggering from bot-caused events.
  - Base-commit workflows for untrusted fork PRs.
  - OIDC off for fork PRs.
  - Tokens valid only while the task runs.
  - Constant-time secret comparison.
  - Request-key recovery bound to the runner.
  - Length-prefixed HMAC artifact URLs.
- **Add** the trusted-workflow policy (architecture §5, ForgeAgent): bot-authored pushes and PRs run only default-branch workflows, on agent runners, with no secrets.
