-- name: CreateRunnerToken :one
SELECT hagane_create_runner_token(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(class)::text, sqlc.arg(hash)::bytea,
  sqlc.arg(now)::timestamptz, sqlc.arg(expires)::timestamptz)::uuid AS id;

-- name: DeleteRunner :one
SELECT hagane_delete_runner(sqlc.narg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(runner)::bigint, sqlc.arg(now)::timestamptz)::boolean AS ok;

-- name: ListRepoRunners :many
-- A repo's own runners (RLS: by repo.runners.write).
SELECT r.id, r.org_id, r.repo_id, r.class, r.name, r.labels, r.version, r.ephemeral, r.created_at, r.last_seen_at,
  hagane_runner_busy(r.id)::boolean AS busy
FROM runners r WHERE r.repo_id = sqlc.arg(repo)::uuid AND r.id > sqlc.arg(after)::bigint
ORDER BY r.id LIMIT sqlc.arg(lim);

-- name: ListOrgRunners :many
SELECT r.id, r.org_id, r.repo_id, r.class, r.name, r.labels, r.version, r.ephemeral, r.created_at, r.last_seen_at,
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
  token_hash::bytea AS token_hash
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
  sqlc.arg(runs_on)::text[], sqlc.arg(class)::text, sqlc.arg(needs)::text[], sqlc.arg(if_expr)::text, sqlc.arg(permissions)::text[], sqlc.arg(now)::timestamptz)::bigint AS id;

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

-- name: ActionsBotGitdb :exec
SELECT hagane_actions_bot_gitdb(sqlc.arg(bot)::uuid, sqlc.arg(gitdb_id)::bigint, sqlc.arg(issuer)::text);
