-- name: CreateRunnerToken :one
SELECT hagane_create_runner_token(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(class)::text, sqlc.arg(hash)::bytea,
  sqlc.arg(now)::timestamptz, sqlc.arg(expires)::timestamptz)::uuid AS id;

-- name: DeleteRunner :one
SELECT hagane_delete_runner(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(runner)::bigint, sqlc.arg(now)::timestamptz)::boolean AS ok;

-- name: ListRepoRunners :many
-- A repo's own runners (RLS: by repo.runners.write).
SELECT r.id, r.org_id, r.repo_id, r.class, r.name, r.labels, r.version, r.ephemeral, r.created_at, r.last_seen_at, r.jit,
  hagane_runner_busy(r.id)::boolean AS busy
FROM runners r WHERE r.repo_id = sqlc.arg(repo)::uuid AND r.id > sqlc.arg(after)::bigint
ORDER BY r.id LIMIT sqlc.arg(lim);

-- name: ListOrgRunners :many
SELECT r.id, r.org_id, r.repo_id, r.class, r.name, r.labels, r.version, r.ephemeral, r.created_at, r.last_seen_at, r.jit,
  hagane_runner_busy(r.id)::boolean AS busy
FROM runners r WHERE r.org_id = sqlc.arg(org)::uuid AND r.id > sqlc.arg(after)::bigint
ORDER BY r.id LIMIT sqlc.arg(lim);

-- name: RunnerRegister :one
SELECT id::bigint AS id, uuid::uuid AS uuid FROM hagane_runner_register(sqlc.arg(reg)::bytea, sqlc.arg(name)::text,
  sqlc.arg(labels)::text[], sqlc.arg(version)::text, sqlc.arg(capabilities)::text[], sqlc.arg(ephemeral)::boolean,
  sqlc.arg(token_hash)::bytea, sqlc.arg(now)::timestamptz);

-- name: RunnerByUUID :one
SELECT id::bigint AS id, enterprise_id::uuid AS enterprise_id, org_id::uuid AS org_id, repo_id::uuid AS repo_id,
  class::text AS class, name::text AS name, labels::text[] AS labels, version::text AS version, ephemeral::boolean AS ephemeral,
  token_hash::bytea AS token_hash,
  -- A just-in-time runner that didn't start in time.
  (start_by IS NOT NULL AND last_seen_at IS NULL AND start_by < sqlc.arg(now)::timestamptz)::boolean AS late
FROM hagane_runner_by_uuid(sqlc.arg(uuid)::uuid);

-- name: RunnerSeen :exec
SELECT hagane_runner_seen(sqlc.arg(runner)::bigint, sqlc.arg(now)::timestamptz);

-- name: RunnerDeclare :exec
SELECT hagane_runner_declare(sqlc.arg(runner)::bigint, sqlc.arg(version)::text, sqlc.arg(labels)::text[], sqlc.arg(capabilities)::text[]);

-- name: ActionsVersion :one
SELECT hagane_actions_version(sqlc.arg(enterprise)::uuid)::bigint AS version;

-- name: ActionsCreateRun :many
SELECT id::bigint AS id, number::bigint AS number FROM hagane_actions_create_run(sqlc.arg(repo)::uuid, sqlc.arg(workflow)::text,
  sqlc.arg(name)::text, sqlc.arg(event)::text, sqlc.arg(ref)::text, sqlc.arg(sha)::text, sqlc.arg(source)::text,
  sqlc.narg(actor)::uuid, sqlc.arg(trust)::text, sqlc.arg(trigger_key)::text, sqlc.arg(error)::text, sqlc.arg(now)::timestamptz);

-- name: ActionsAddJob :one
SELECT hagane_actions_add_job(sqlc.arg(run)::bigint, sqlc.arg(key)::text, sqlc.arg(name)::text, sqlc.arg(payload)::bytea,
  sqlc.arg(runs_on)::text[], sqlc.arg(class)::text, sqlc.arg(needs)::text[], sqlc.arg(if_expr)::text, sqlc.arg(permissions)::text[],
  sqlc.arg(id_token)::boolean, sqlc.arg(now)::timestamptz, sqlc.narg(parent)::bigint, sqlc.arg(uses)::text, sqlc.narg(source_repo)::uuid,
  sqlc.arg(source_sha)::text, sqlc.arg(workflow_ref)::text, sqlc.narg(secret_names)::jsonb)::bigint AS id;

-- name: RunnerTake :many
SELECT task_id::bigint AS task_id, job_id::bigint AS job_id, attempt::int AS attempt
FROM hagane_runner_take(sqlc.arg(runner)::bigint, sqlc.arg(now)::timestamptz);

-- name: RunnerTask :one
SELECT task_id::bigint AS task_id, status::text AS status, log_lines::bigint AS log_lines, log_sealed::boolean AS log_sealed,
  attempt::int AS attempt, job_key::text AS job_key, job_name::text AS job_name, payload::bytea AS payload,
  run_id::bigint AS run_id, run_number::bigint AS run_number, workflow::text AS workflow, run_name::text AS run_name,
  event::text AS event, ref::text AS ref, sha::text AS sha, repo_id::uuid AS repo_id, repo_name::text AS repo_name,
  org_login::text AS org_login, default_branch::text AS default_branch, actor_login::text AS actor_login
FROM hagane_runner_task(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint);

-- name: RunnerUpdateTask :one
SELECT hagane_runner_update_task(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint, sqlc.arg(result)::text,
  sqlc.arg(steps)::jsonb, sqlc.arg(outputs)::jsonb, sqlc.arg(now)::timestamptz)::text AS status;

-- name: RunnerLog :one
SELECT hagane_runner_log(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint, sqlc.arg(idx)::bigint,
  sqlc.arg(ats)::timestamptz[], sqlc.arg(lines)::text[], sqlc.arg(no_more)::boolean)::bigint AS ack;

-- name: RunnerSummary :exec
SELECT hagane_runner_summary(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint, sqlc.arg(step)::int, sqlc.arg(content)::text);

-- name: TaskLog :many
SELECT idx::bigint AS idx, at::timestamptz AS at, content::text AS content
FROM hagane_task_log(sqlc.arg(task)::bigint, sqlc.arg(from_idx)::bigint, sqlc.arg(lim)::int);

-- name: ActionsEvents :many
SELECT enterprise_id::uuid AS enterprise_id, seq::bigint AS seq, type::text AS type, repo_id::uuid AS repo_id,
  actor_id::uuid AS actor_id, actor_kind::text AS actor_kind, payload::jsonb AS payload, at::timestamptz AS at,
  gitdb_id::bigint AS gitdb_id, default_branch::text AS default_branch
FROM hagane_actions_events(sqlc.arg(lim)::int);

-- name: ActionsAdvance :exec
SELECT hagane_actions_advance(sqlc.arg(enterprise)::uuid, sqlc.arg(upto)::bigint);

-- name: TaskNeeds :many
SELECT job_key::text AS job_key, status::text AS status, outputs::jsonb AS outputs
FROM hagane_task_needs(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint);

-- name: ActionsJobToken :one
SELECT hagane_actions_job_token(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint, sqlc.arg(secret)::bytea, sqlc.arg(now)::timestamptz)::uuid AS id;

-- name: ActionsGit :one
SELECT bot::uuid AS bot, bot_login::text AS bot_login, bot_gitdb::bigint AS bot_gitdb, bot_issuer::text AS bot_issuer,
  repo_id::uuid AS repo_id, repo_gitdb::bigint AS repo_gitdb, repo_path::text AS repo_path, perms::text[] AS perms
FROM hagane_actions_git(sqlc.arg(secret)::bytea, sqlc.arg(now)::timestamptz);

-- name: ActionsGitCross :one
-- A job's token on another repo's git URL (00007).
SELECT credential_id::uuid AS credential_id, repo_id::uuid AS repo_id, repo_gitdb::bigint AS repo_gitdb, perms::text[] AS perms
FROM hagane_actions_git_cross(sqlc.arg(secret)::bytea, sqlc.arg(owner)::text, sqlc.arg(name)::text, sqlc.arg(now)::timestamptz);

-- name: ActionsCrossRead :one
-- Audits a job's token's read of another repo (00007).
SELECT hagane_actions_cross_read(sqlc.arg(credential)::uuid, sqlc.arg(repo)::uuid, sqlc.arg(via)::text, sqlc.arg(operation)::text,
  sqlc.arg(source_ip)::text, sqlc.arg(user_agent)::text, sqlc.arg(at)::timestamptz)::boolean AS recorded;

-- name: ActionsAccess :many
SELECT access_level::text AS access_level, agents::boolean AS agents FROM hagane_actions_access(sqlc.arg(repo)::uuid);

-- name: SetActionsAccess :one
SELECT hagane_set_actions_access(sqlc.arg(repo)::uuid, sqlc.arg(level)::text, sqlc.narg(agents)::boolean)::text AS problem;

-- name: ActionsBotGitdb :exec
SELECT hagane_actions_bot_gitdb(sqlc.arg(bot)::uuid, sqlc.arg(gitdb_id)::bigint, sqlc.arg(issuer)::text);

-- name: ListWorkflowRuns :many
SELECT id, number, workflow, name, event, ref, sha, source_sha, actor_id, trust, status, error, attempt, created_at, started_at, finished_at,
  approval, approval_by, approval_at
FROM workflow_runs
WHERE repo_id = sqlc.arg(repo)::uuid AND (sqlc.arg(before)::bigint = 0 OR number < sqlc.arg(before)::bigint)
  AND (sqlc.arg(status)::text = '' OR status = sqlc.arg(status)::text)
  AND (sqlc.arg(event)::text = '' OR event = sqlc.arg(event)::text)
  AND (sqlc.arg(sha)::text = '' OR sha = sqlc.arg(sha)::text)
  AND (sqlc.arg(workflow)::text = '' OR workflow = sqlc.arg(workflow)::text
       OR (position('/' in sqlc.arg(workflow)::text) = 0 AND substring(workflow from '[^/]+$') = sqlc.arg(workflow)::text))
ORDER BY number DESC LIMIT sqlc.arg(lim)::int;

-- name: GetWorkflowRun :one
SELECT id, number, workflow, name, event, ref, sha, source_sha, actor_id, trust, status, error, attempt, created_at, started_at, finished_at,
  approval, approval_by, approval_at
FROM workflow_runs WHERE repo_id = sqlc.arg(repo)::uuid AND number = sqlc.arg(number)::bigint;

-- name: ListRunJobs :many
-- Each job with its latest task's runner, times and steps.
SELECT j.id, j.job_key, j.name, j.status, j.runs_on, j.needs, j.attempts, j.parent_id, j.uses, j.error, j.step_names,
  coalesce(t.runner_id, 0)::bigint AS runner_id, t.started_at, t.stopped_at, coalesce(t.steps, '[]')::jsonb AS steps,
  coalesce(d.id, 0)::bigint AS deployment_id, coalesce(d.environment, '')::text AS environment,
  coalesce(d.state, '')::text AS deployment_state, coalesce(t.secrets, '{}')::text[] AS secrets
FROM workflow_jobs j
LEFT JOIN job_tasks t ON t.job_id = j.id AND t.attempt = (SELECT max(x.attempt) FROM job_tasks x WHERE x.job_id = j.id)
LEFT JOIN deployments d ON d.id = j.deployment_id
WHERE j.run_id = sqlc.arg(run)::bigint ORDER BY j.id;

-- name: JobTaskFor :one
-- A job's task, the latest or attempt's, for its log.
SELECT t.id, t.log_sealed FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
WHERE j.id = sqlc.arg(job)::bigint AND j.repo_id = sqlc.arg(repo)::uuid
  AND (sqlc.arg(attempt)::int = 0 OR t.attempt = sqlc.arg(attempt)::int)
ORDER BY t.attempt DESC LIMIT 1;

-- name: JobExists :one
SELECT EXISTS (SELECT 1 FROM workflow_jobs WHERE id = sqlc.arg(job)::bigint AND repo_id = sqlc.arg(repo)::uuid)::boolean;

-- name: JobLogLines :many
SELECT idx, at, content FROM job_log_lines
WHERE task_id = sqlc.arg(task)::bigint AND idx >= sqlc.arg(from_idx)::bigint ORDER BY idx LIMIT sqlc.arg(lim)::int;

-- name: ActionsCancel :one
SELECT coalesce(hagane_actions_cancel(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(now)::timestamptz), '')::text AS result;

-- name: ActionsRerun :one
SELECT coalesce(hagane_actions_rerun(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(failed_only)::boolean,
  sqlc.arg(now)::timestamptz), '')::text AS result;

-- name: ListActionsSecrets :many
SELECT name, created_at, updated_at FROM actions_secrets
WHERE org_id = sqlc.arg(org)::uuid AND repo_id IS NOT DISTINCT FROM sqlc.narg(repo)::uuid ORDER BY name;

-- name: ListActionsVariables :many
SELECT name, value, created_at, updated_at FROM actions_variables
WHERE org_id = sqlc.arg(org)::uuid AND repo_id IS NOT DISTINCT FROM sqlc.narg(repo)::uuid ORDER BY name;

-- name: ActionsPut :one
-- true (made), false (replaced), or '' (the caller may not).
SELECT coalesce(hagane_actions_put(sqlc.arg(kind)::text, sqlc.arg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(name)::text,
  sqlc.arg(value)::text, sqlc.arg(now)::timestamptz)::text, '')::text AS made;

-- name: ActionsDelete :one
SELECT coalesce(hagane_actions_delete(sqlc.arg(kind)::text, sqlc.arg(org)::uuid, sqlc.narg(repo)::uuid,
  sqlc.arg(name)::text)::text, '')::text AS deleted;

-- name: TaskInputs :many
SELECT kind::text AS kind, name::text AS name, value::text AS value, scope::uuid AS scope, environment::boolean AS environment
FROM hagane_task_inputs(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint);

-- name: ActionsDelivered :exec
SELECT hagane_actions_delivered(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint, sqlc.arg(names)::text[], sqlc.arg(now)::timestamptz);

-- name: ActionsActor :one
SELECT writes::boolean AS writes, trusted::boolean AS trusted, fork::boolean AS fork
FROM hagane_actions_actor(sqlc.arg(repo)::uuid, sqlc.arg(actor)::uuid, sqlc.arg(number)::bigint);

-- name: ActionsApprove :one
SELECT coalesce(hagane_actions_approve(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(always)::boolean,
  sqlc.arg(now)::timestamptz), '')::text AS result;

-- name: ActionsDeny :one
SELECT coalesce(hagane_actions_deny(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(now)::timestamptz), '')::text AS result;

-- name: ListActionsTrust :many
SELECT principal_id, granted_by, created_at FROM actions_trust WHERE repo_id = sqlc.arg(repo)::uuid ORDER BY created_at, principal_id;

-- name: ActionsUntrust :one
SELECT coalesce(hagane_actions_untrust(sqlc.arg(repo)::uuid, sqlc.arg(login)::text)::text, '')::text AS result;

-- name: TaskIDToken :one
SELECT hagane_task_id_token(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint)::boolean AS ok;

-- name: ActionsOIDC :many
SELECT sub::text AS sub, repository::text AS repository, repository_owner::text AS repository_owner,
  repository_id::uuid AS repository_id, repository_owner_id::uuid AS repository_owner_id,
  repository_visibility::text AS repository_visibility, run_id::bigint AS run_id, run_number::bigint AS run_number,
  run_attempt::int AS run_attempt, workflow::text AS workflow, workflow_path::text AS workflow_path, event_name::text AS event_name,
  ref::text AS ref, sha::text AS sha, source_sha::text AS source_sha, actor::text AS actor, coalesce(actor_id, '00000000-0000-0000-0000-000000000000')::uuid AS actor_id, job::text AS job,
  trust::text AS trust, default_branch::text AS default_branch, job_workflow_ref::text AS job_workflow_ref,
  job_workflow_sha::text AS job_workflow_sha, environment::text AS environment
FROM hagane_actions_oidc(sqlc.arg(secret)::bytea, sqlc.arg(run)::bigint, sqlc.arg(audience)::text, sqlc.arg(now)::timestamptz);

-- name: RunnerTaskJob :one
SELECT coalesce(hagane_runner_task_job(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint), 0)::bigint AS job_id;

-- name: ActionsRuntimeSet :exec
SELECT hagane_actions_runtime_set(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint, sqlc.arg(hash)::bytea);

-- name: ActionsRuntime :many
SELECT task_id::bigint AS task_id, run_id::bigint AS run_id, job_id::bigint AS job_id, attempt::int AS attempt,
  repo_id::uuid AS repo_id, org_id::uuid AS org_id, key::bytea AS key
FROM hagane_actions_runtime(sqlc.narg(hash)::bytea, sqlc.arg(task)::bigint);

-- name: ArtifactCreate :one
SELECT id::bigint AS id, problem::text AS problem, stale::text[] AS stale
FROM hagane_artifact_create(sqlc.arg(task)::bigint, sqlc.arg(name)::text, sqlc.arg(content_type)::text,
  sqlc.arg(expires)::timestamptz, sqlc.arg(now)::timestamptz);

-- name: ArtifactBlock :one
SELECT problem::text AS problem, stale::text AS stale
FROM hagane_artifact_block(sqlc.arg(task)::bigint, sqlc.arg(artifact)::bigint, sqlc.arg(block_id)::text,
  sqlc.arg(size)::bigint, sqlc.arg(blob_key)::text, sqlc.arg(quota)::bigint);

-- name: ArtifactBlocklist :one
SELECT hagane_artifact_blocklist(sqlc.arg(task)::bigint, sqlc.arg(artifact)::bigint, sqlc.arg(ids)::text[])::boolean AS ok;

-- name: ArtifactPending :one
SELECT coalesce(hagane_artifact_pending(sqlc.arg(task)::bigint, sqlc.arg(name)::text), 0)::bigint AS id;

-- name: ArtifactFinalize :one
SELECT problem::text AS problem, stale::text[] AS stale
FROM hagane_artifact_finalize(sqlc.arg(task)::bigint, sqlc.arg(artifact)::bigint, sqlc.arg(size)::bigint,
  sqlc.arg(hash)::text, sqlc.arg(now)::timestamptz);

-- name: ArtifactList :many
SELECT id::bigint AS id, run_id::bigint AS run_id, job_id::bigint AS job_id, name::text AS name, size::bigint AS size,
  content_type::text AS content_type, created_at::timestamptz AS created_at, keys::text[] AS keys, sizes::bigint[] AS sizes
FROM hagane_artifact_list(sqlc.arg(task)::bigint, sqlc.arg(name)::text, sqlc.arg(id)::bigint, sqlc.arg(now)::timestamptz);

-- name: ArtifactDelete :many
SELECT id::bigint AS id, keys::text[] AS keys FROM hagane_artifact_delete(sqlc.arg(task)::bigint, sqlc.arg(name)::text);

-- name: RunArtifacts :many
SELECT id, name, size, content_type, attempt, job_id, hash, created_at, expires_at FROM workflow_artifacts
WHERE run_id = sqlc.arg(run) AND status = 'uploaded' AND expires_at > sqlc.arg(now)
ORDER BY id;

-- name: RepoArtifact :one
SELECT a.id, a.name, a.size, a.content_type,
  coalesce((SELECT array_agg(b.blob_key ORDER BY o.n) FROM unnest(a.blocks) WITH ORDINALITY o(bid, n)
            JOIN artifact_blocks b ON b.artifact_id = a.id AND b.block_id = o.bid), '{}')::text[] AS keys
FROM workflow_artifacts a
WHERE a.id = sqlc.arg(id) AND a.repo_id = sqlc.arg(repo) AND a.status = 'uploaded' AND a.expires_at > sqlc.arg(now);

-- name: ArtifactRemove :one
SELECT hagane_artifact_remove(sqlc.arg(repo)::uuid, sqlc.arg(id)::bigint)::text[] AS keys;

-- name: ActionsJobStepNames :exec
SELECT hagane_actions_job_step_names(sqlc.arg(job)::bigint, sqlc.arg(names)::text[]);

-- name: ActionsJobFailFast :exec
SELECT hagane_actions_job_fail_fast(sqlc.arg(job)::bigint);

-- name: ActionsJobTimeout :exec
SELECT hagane_actions_job_timeout(sqlc.arg(job)::bigint, sqlc.arg(minutes)::int);

-- name: ActionsHousekeep :many
SELECT zombies::int AS zombies, timed_out::int AS timed_out, abandoned::int AS abandoned, runners::int AS runners,
  artifacts::int AS artifacts, runs::int AS runs
FROM hagane_actions_housekeep(sqlc.arg(now)::timestamptz, sqlc.arg(lim)::int);

-- name: BlobGarbage :many
SELECT key::text AS key FROM hagane_blob_garbage(sqlc.arg(lim)::int, sqlc.arg(before)::timestamptz);

-- name: BlobGarbageDone :exec
SELECT hagane_blob_garbage_done(sqlc.arg(keys)::text[]);

-- name: ActionsRunConcurrency :exec
SELECT hagane_actions_run_concurrency(sqlc.arg(run)::bigint, sqlc.arg(grp)::text, sqlc.arg(cancel)::boolean, sqlc.arg(now)::timestamptz);

-- name: ActionsJobConcurrency :exec
SELECT hagane_actions_job_concurrency(sqlc.arg(job)::bigint, sqlc.arg(grp)::text, sqlc.arg(cancel)::boolean, sqlc.arg(now)::timestamptz);

-- name: ActionsRunPayload :exec
SELECT hagane_actions_run_payload(sqlc.arg(run)::bigint, sqlc.arg(payload)::jsonb);

-- name: TaskEvent :one
SELECT coalesce(hagane_task_event(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint), '{}')::jsonb AS payload;

-- name: ActionsDisabled :one
SELECT hagane_actions_disabled(sqlc.arg(repo)::uuid)::text[] AS workflows;

-- name: ActionsSetDisabled :one
SELECT hagane_actions_set_disabled(sqlc.arg(repo)::uuid, sqlc.arg(workflow)::text, sqlc.arg(disabled)::boolean,
  sqlc.arg(now)::timestamptz)::text AS changed;

-- name: ActionsSchedulesSet :one
SELECT hagane_actions_schedules_set(sqlc.arg(repo)::uuid, sqlc.arg(sha)::text, sqlc.narg(actor)::uuid,
  sqlc.arg(workflows)::text[], sqlc.arg(crons)::text[], sqlc.arg(nexts)::timestamptz[])::int AS n;

-- name: ActionsSchedulesDue :many
SELECT id::bigint AS id, repo_id::uuid AS repo_id, workflow::text AS workflow, cron::text AS cron, sha::text AS sha,
  coalesce(actor_id, '00000000-0000-0000-0000-000000000000')::uuid AS actor_id, actor_kind::text AS actor_kind,
  next_at::timestamptz AS next_at, coalesce(gitdb_id, 0)::bigint AS gitdb_id, default_branch::text AS default_branch
FROM hagane_actions_schedules_due(sqlc.arg(now)::timestamptz, sqlc.arg(lim)::int);

-- name: ActionsScheduleClaim :one
SELECT hagane_actions_schedule_claim(sqlc.arg(id)::bigint, sqlc.arg(at)::timestamptz, sqlc.arg(next)::timestamptz)::boolean AS ok;

-- name: RepoSchedules :many
SELECT workflow, cron, next_at FROM workflow_schedules WHERE repo_id = sqlc.arg(repo) ORDER BY workflow, cron;

-- name: RepoDisabledWorkflows :many
SELECT workflow, disabled_at FROM workflow_settings WHERE repo_id = sqlc.arg(repo) ORDER BY workflow;

-- name: ActionsRunPolicy :exec
SELECT hagane_actions_run_policy(sqlc.arg(run)::bigint, sqlc.arg(approval)::boolean, sqlc.arg(grants)::text[], sqlc.arg(oidc)::boolean);

-- name: ActionsRunAgentInputs :exec
SELECT hagane_actions_run_agent_inputs(sqlc.arg(run)::bigint, sqlc.arg(inputs)::jsonb);

-- name: ActionsContributed :one
SELECT hagane_actions_contributed(sqlc.arg(repo)::uuid, sqlc.arg(actor)::uuid)::boolean;

-- name: ActionsRepoName :one
SELECT coalesce(hagane_actions_repo_name(sqlc.arg(repo)::uuid), '')::text;

-- name: ActionsRequiredSource :many
SELECT id::uuid AS id, gitdb_id::bigint AS gitdb_id FROM hagane_actions_required_source(sqlc.arg(repo)::uuid, sqlc.arg(owner)::text, sqlc.arg(name)::text);

-- name: ActionsRequiredState :many
SELECT workflow::text AS workflow, status::text AS status FROM hagane_actions_required_state(sqlc.arg(repo)::uuid, sqlc.arg(sha)::text, sqlc.arg(workflows)::text[]);

-- name: OrgPolicyRepoSet :one
SELECT coalesce(hagane_org_policy_repo_set(sqlc.arg(org)::uuid, sqlc.narg(repo)::uuid)::text, '')::text;

-- name: OrgPolicyRepo :one
SELECT coalesce(o.actions_policy_repo, '00000000-0000-0000-0000-000000000000')::uuid AS repo_id FROM orgs o WHERE o.id = sqlc.arg(org)::uuid;

-- name: ActionsPolicyRepo :many
SELECT id::uuid AS id, gitdb_id::bigint AS gitdb_id, name::text AS name, default_branch::text AS default_branch
FROM hagane_actions_policy_repo(sqlc.arg(repo)::uuid);

-- name: ActionsPolicyGuards :one
SELECT hagane_actions_policy_guards(sqlc.arg(repo)::uuid)::uuid[] AS guards;

-- name: ActionsCacheFind :many
SELECT id::bigint AS id, key::text AS key, size::bigint AS size
FROM hagane_actions_cache_find(sqlc.arg(task)::bigint, sqlc.arg(keys)::text[], sqlc.arg(version)::text, sqlc.arg(now)::timestamptz);

-- name: ActionsCacheReserve :one
SELECT id::bigint AS id, problem::text AS problem
FROM hagane_actions_cache_reserve(sqlc.arg(task)::bigint, sqlc.arg(key)::text, sqlc.arg(version)::text, sqlc.arg(size)::bigint,
  sqlc.arg(quota)::bigint, sqlc.arg(now)::timestamptz);

-- name: ActionsCacheChunk :one
SELECT hagane_actions_cache_chunk(sqlc.arg(task)::bigint, sqlc.arg(cache)::bigint, sqlc.arg(start)::bigint, sqlc.arg(size)::bigint,
  sqlc.arg(blob_key)::text, sqlc.arg(quota)::bigint)::text AS problem;

-- name: ActionsCacheCommit :one
SELECT problem::text AS problem, evicted::int AS evicted
FROM hagane_actions_cache_commit_within(sqlc.arg(task)::bigint, sqlc.arg(cache)::bigint, sqlc.arg(size)::bigint,
  sqlc.arg(quota)::bigint, sqlc.arg(now)::timestamptz);

-- name: ActionsCacheChunks :many
SELECT size::bigint AS size, starts::bigint[] AS starts, sizes::bigint[] AS sizes, keys::text[] AS keys
FROM hagane_actions_cache_chunks(sqlc.arg(task)::bigint, sqlc.arg(cache)::bigint);

-- name: ActionsCacheHousekeep :many
SELECT abandoned::int AS abandoned, unused::int AS unused, evicted::int AS evicted
FROM hagane_actions_cache_housekeep(sqlc.arg(quota)::bigint, sqlc.arg(unused_before)::timestamptz, sqlc.arg(lim)::int);

-- name: ListActionsCaches :many
SELECT id, key, version, ref, tier, size, created_at, used_at FROM actions_caches
WHERE repo_id = sqlc.arg(repo) AND (sqlc.arg(before)::bigint = 0 OR id < sqlc.arg(before)::bigint)
  AND (sqlc.arg(key_prefix)::text = '' OR starts_with(key, sqlc.arg(key_prefix)::text))
  AND (sqlc.arg(ref)::text = '' OR ref = sqlc.arg(ref)::text)
ORDER BY id DESC LIMIT sqlc.arg(lim);

-- name: RemoveActionsCaches :many
SELECT id::bigint AS id, key::text AS key, version::text AS version, ref::text AS ref, tier::text AS tier, size::bigint AS size,
  created_at::timestamptz AS created_at, used_at::timestamptz AS used_at
FROM hagane_actions_cache_remove(sqlc.arg(repo)::uuid, sqlc.narg(id)::bigint, sqlc.narg(key)::text, sqlc.narg(ref)::text);

-- name: ActionsMergeGroup :many
SELECT number::bigint AS number, sha::text AS sha, ref::text AS ref, actor_id::uuid AS actor_id, actor_kind::text AS actor_kind
FROM hagane_actions_merge_group(sqlc.arg(repo)::uuid, sqlc.arg(base)::text, sqlc.arg(shas)::text[]);

-- name: QueueRequired :many
SELECT sha::text AS sha, workflow::text AS workflow, status::text AS status
FROM hagane_queue_required(sqlc.arg(repo)::uuid, sqlc.arg(shas)::text[], sqlc.arg(workflows)::text[]);

-- name: TaskSecretNames :one
SELECT coalesce(hagane_task_secret_names(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint), 'null')::jsonb AS names;

-- name: ActionsCalls :many
SELECT what::text AS what, job_id::bigint AS job_id, attempts::int AS attempts, job_key::text AS job_key, job_name::text AS job_name,
  payload::bytea AS payload, class::text AS class, if_expr::text AS if_expr, permissions::text[] AS permissions, id_token::boolean AS id_token,
  uses::text AS uses, coalesce(source_repo, '00000000-0000-0000-0000-000000000000')::uuid AS source_repo, source_sha::text AS source_sha,
  workflow_ref::text AS workflow_ref, coalesce(secret_names, 'null')::jsonb AS secret_names, call_outputs::jsonb AS call_outputs,
  depth::int AS depth, own_group::text AS own_group, groups::text[] AS groups, run_id::bigint AS run_id, run_number::bigint AS run_number, run_attempt::int AS run_attempt,
  workflow::text AS workflow, run_name::text AS run_name, event::text AS event, ref::text AS ref, sha::text AS sha,
  run_source_sha::text AS run_source_sha, trust::text AS trust, event_payload::jsonb AS event_payload, agent_grants::text[] AS agent_grants,
  agent_oidc::boolean AS agent_oidc, repo_id::uuid AS repo_id, gitdb_id::bigint AS gitdb_id, repo_name::text AS repo_name,
  org_login::text AS org_login, visibility::text AS visibility, default_branch::text AS default_branch, actor_login::text AS actor_login
FROM hagane_actions_calls(sqlc.arg(lim)::int);

-- name: ActionsCallJobs :many
SELECT job_key::text AS job_key, status::text AS status, outputs::jsonb AS outputs
FROM hagane_actions_call_jobs(sqlc.arg(job)::bigint, sqlc.arg(called)::boolean);

-- name: ActionsRunVars :many
SELECT name::text AS name, value::text AS value FROM hagane_actions_run_vars(sqlc.arg(run)::bigint);

-- name: ActionsCalledRepo :many
SELECT id::uuid AS id, gitdb_id::bigint AS gitdb_id, owner::text AS owner, name::text AS name, visibility::text AS visibility
FROM hagane_actions_called_repo(sqlc.arg(repo)::uuid, sqlc.arg(owner)::text, sqlc.arg(name)::text, sqlc.narg(id)::uuid);

-- name: ActionsCallStart :one
SELECT hagane_actions_call_start(sqlc.arg(job)::bigint, sqlc.arg(outputs)::jsonb, sqlc.arg(now)::timestamptz)::boolean AS ok;

-- name: ActionsCallStarted :exec
SELECT hagane_actions_call_started(sqlc.arg(job)::bigint, sqlc.arg(keep)::bigint[], sqlc.arg(now)::timestamptz);

-- name: ActionsCallFinish :one
SELECT hagane_actions_call_finish(sqlc.arg(job)::bigint, sqlc.arg(from_status)::text, sqlc.arg(result)::text, sqlc.arg(outputs)::jsonb,
  sqlc.arg(error)::text, sqlc.arg(now)::timestamptz)::boolean AS ok;

-- name: ListRunSummaries :many
-- Each job's latest task's step summaries.
SELECT j.id AS job_id, j.name AS job_name, s.step, s.content
FROM workflow_jobs j
JOIN job_tasks t ON t.job_id = j.id AND t.attempt = (SELECT max(x.attempt) FROM job_tasks x WHERE x.job_id = j.id)
JOIN job_step_summaries s ON s.task_id = t.id
WHERE j.run_id = sqlc.arg(run)::bigint AND s.content <> '' ORDER BY j.id, s.step LIMIT 200;

-- name: ActionsRunChain :exec
SELECT hagane_actions_run_chain(sqlc.arg(run)::bigint, sqlc.arg(chain)::int);

-- name: ActionsRunCause :many
SELECT actor_id::uuid AS actor_id, actor_kind::text AS actor_kind, trust::text AS trust, chain::int AS chain, head_ref::text AS head_ref
FROM hagane_actions_run_cause(sqlc.arg(repo)::uuid, sqlc.arg(run)::bigint);

-- name: ActionsIssue :one
SELECT coalesce(hagane_actions_issue(sqlc.arg(enterprise)::uuid, sqlc.arg(seq)::bigint), 'null')::jsonb AS issue;

-- name: ActionsPull :one
-- A pull request, for its pull_request runs' github.event (00005).
SELECT coalesce(hagane_actions_pull(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(actor)::uuid), 'null')::jsonb AS pull;

-- name: ActionsRepoPath :one
SELECT coalesce(hagane_actions_repo_path(sqlc.arg(repo)::uuid), '')::text;

-- name: NotifyJobLog :exec
-- Tells the servers following task's log that it has more, at commit.
SELECT pg_notify('hagane_job_log', sqlc.arg(task)::bigint::text);

-- name: ActionsByJob :one
SELECT coalesce(hagane_actions_by_job(sqlc.arg(enterprise)::uuid, sqlc.arg(actor)::uuid), false)::boolean AS by_job;

-- name: ActionsRepoJSON :one
SELECT coalesce(hagane_actions_repo_json(sqlc.arg(repo)::uuid), 'null')::jsonb AS repo;

-- name: ActionsForkSource :many
SELECT repo_id::uuid AS repo_id, gitdb_id::bigint AS gitdb_id, default_branch::text AS default_branch
FROM hagane_actions_fork_source(sqlc.arg(enterprise)::uuid, sqlc.arg(fork)::uuid);

-- name: ActionsShaPulls :many
SELECT number::bigint AS number, head_ref::text AS head_ref, base_ref::text AS base_ref, base_sha::text AS base_sha
FROM hagane_actions_sha_pulls(sqlc.arg(repo)::uuid, sqlc.arg(sha)::text);

-- name: RunnerDemand :many
SELECT runs_on::text[] AS runs_on, queued::bigint AS queued, held::bigint AS held, running::bigint AS running,
  coalesce(oldest_queued_at, 'epoch')::timestamptz AS oldest_queued_at, -- epoch when none is queued
  ceded::bigint AS ceded
FROM hagane_runner_demand(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(class)::text, sqlc.narg(labels)::text[],
  sqlc.narg(scale_set)::bigint, sqlc.arg(at)::timestamptz, sqlc.narg(frozen_at)::timestamptz, sqlc.narg(resumed_at)::timestamptz);

-- name: RunnerScaleSets :many
-- A scope's registered scale sets (00550), by its runners permission.
SELECT id::bigint AS id, name::text AS name, class::text AS class, labels::text[] AS labels,
  lease_seconds::int AS lease_seconds, lease_expires_at::timestamptz AS lease_expires_at,
  heartbeat_at::timestamptz AS heartbeat_at, created_at::timestamptz AS created_at, updated_at::timestamptz AS updated_at,
  live::boolean AS live, manager::text AS manager, credential_name::text AS credential_name,
  managed_by_caller::boolean AS managed_by_caller
FROM hagane_runner_scale_sets(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(at)::timestamptz,
  sqlc.narg(frozen_at)::timestamptz, sqlc.narg(resumed_at)::timestamptz);

-- name: RegisterScaleSet :one
SELECT outcome::text AS outcome, coalesce(id, 0)::bigint AS id,
  coalesce(previous, '00000000-0000-0000-0000-000000000000')::uuid AS previous
FROM hagane_register_scale_set(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(name)::text, sqlc.arg(class)::text,
  sqlc.arg(labels)::text[], sqlc.arg(lease)::int, sqlc.arg(at)::timestamptz, sqlc.narg(frozen_at)::timestamptz,
  sqlc.narg(resumed_at)::timestamptz);

-- name: ScaleSetCheck :one
SELECT hagane_scale_set_check(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(id)::bigint)::text AS outcome;

-- name: ScaleSetHeartbeat :one
SELECT hagane_scale_set_heartbeat(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(id)::bigint, sqlc.narg(lease)::int,
  sqlc.arg(at)::timestamptz, sqlc.narg(frozen_at)::timestamptz, sqlc.narg(resumed_at)::timestamptz)::text AS outcome;

-- name: DeleteScaleSet :many
SELECT name::text AS name, managed::boolean AS managed
FROM hagane_delete_scale_set(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(id)::bigint);

-- name: RunnerSupply :one
SELECT busy::bigint AS busy, idle::bigint AS idle, offline::bigint AS offline, unstarted::bigint AS unstarted
FROM hagane_runner_supply(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(class)::text, sqlc.narg(labels)::text[],
  sqlc.arg(online_since)::timestamptz);

-- name: CreateJitRunner :one
SELECT id::bigint AS id, uuid::uuid AS uuid FROM hagane_create_jit_runner(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid,
  sqlc.arg(class)::text, sqlc.arg(name)::text, sqlc.arg(labels)::text[], sqlc.arg(token_hash)::bytea, sqlc.arg(now)::timestamptz,
  sqlc.arg(start_by)::timestamptz);

-- name: DeleteIdleRunner :one
SELECT hagane_delete_idle_runner(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(runner)::bigint,
  sqlc.arg(now)::timestamptz)::text AS result;

-- name: ActionsLockfileEvaluated :exec
SELECT hagane_actions_lockfile_evaluated(sqlc.arg(run)::bigint, sqlc.arg(ruleset)::uuid, sqlc.arg(workflow)::text, sqlc.arg(why)::text,
  sqlc.arg(now)::timestamptz);

-- name: ScalerToken :one
-- The caller's bot token, by the scope's runners permission.
SELECT id::uuid AS id, name::text AS name, permissions::text[] AS permissions, repo_ids::uuid[] AS repo_ids,
  created_at::timestamptz AS created_at, expires_at::timestamptz AS expires_at,
  extract(epoch FROM lifetime)::bigint AS lifetime_seconds
FROM hagane_scaler_token(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(at)::timestamptz);

-- name: RotateScalerToken :one
SELECT outcome::text AS outcome, coalesce(new_id, '00000000-0000-0000-0000-000000000000')::uuid AS new_id,
  coalesce(old_id, '00000000-0000-0000-0000-000000000000')::uuid AS old_id,
  coalesce(old_expires_at, 'epoch')::timestamptz AS old_expires_at,
  coalesce(replaced, '00000000-0000-0000-0000-000000000000')::uuid AS replaced
FROM hagane_rotate_scaler_token(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(token_hash)::bytea,
  sqlc.arg(expires)::timestamptz, sqlc.arg(overlap_until)::timestamptz, sqlc.arg(at)::timestamptz);

-- name: RevokeRotatedToken :one
SELECT coalesce(hagane_revoke_rotated_token(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(at)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;
