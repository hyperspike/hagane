-- name: CreateAgentTask :one
SELECT c.problem::text AS problem, coalesce(c.task_id, '00000000-0000-0000-0000-000000000000')::uuid AS id,
  coalesce(c.task_number, 0)::bigint AS number
FROM hagane_create_agent_task(sqlc.arg(repo)::uuid, sqlc.arg(agent)::text, sqlc.arg(issue)::bigint, sqlc.arg(prompt)::text,
  sqlc.arg(base)::text, sqlc.arg(max_cost)::bigint, sqlc.arg(source)::text, sqlc.arg(at)::timestamptz) c;

-- name: AgentTasks :many
SELECT t.id::uuid AS id, t.number::bigint AS number, t.agent::text AS agent, t.requested_by::text AS requested_by,
  t.source::text AS source, coalesce(t.issue_number, 0)::bigint AS issue_number, t.prompt::text AS prompt,
  coalesce(t.parent_number, 0)::bigint AS parent_number, t.base::text AS base, t.branch::text AS branch,
  coalesce(t.pull_number, 0)::bigint AS pull_number, t.runner::text AS runner, t.state::text AS state, t.reason::text AS reason,
  (t.cost IS NOT NULL)::boolean AS sees_cost, coalesce(t.max_cost, 0)::bigint AS max_cost, coalesce(t.cost, 0)::bigint AS cost,
  coalesce(t.usage, '[]')::jsonb AS usage, t.created_at::timestamptz AS created_at, coalesce(t.started_at, 'epoch')::timestamptz AS started_at,
  coalesce(t.finished_at, 'epoch')::timestamptz AS finished_at
FROM hagane_agent_tasks(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(state)::text, sqlc.arg(agent)::text,
  sqlc.arg(issue)::bigint, sqlc.arg(before)::bigint, sqlc.arg(lim)::int) t;

-- name: CancelAgentTask :one
SELECT hagane_cancel_agent_task(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(at)::timestamptz)::text AS problem;

-- name: ClaimAgentTask :one
SELECT c.problem::text AS problem, coalesce(c.credential, '00000000-0000-0000-0000-000000000000')::uuid AS credential,
  coalesce(c.token_expires, 'epoch')::timestamptz AS token_expires
FROM hagane_claim_agent_task(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(secret_hash)::bytea,
  sqlc.arg(expires_at)::timestamptz, sqlc.arg(at)::timestamptz) c;

-- name: ReportAgentTaskUsage :one
SELECT hagane_report_agent_task_usage(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(model)::text,
  sqlc.arg(input_tokens)::bigint, sqlc.arg(output_tokens)::bigint, sqlc.arg(cached_tokens)::bigint, sqlc.arg(cost)::bigint,
  sqlc.arg(at)::timestamptz)::text AS problem;

-- name: CompleteAgentTask :one
SELECT hagane_complete_agent_task(sqlc.arg(repo)::uuid, sqlc.arg(number)::bigint, sqlc.arg(success)::boolean,
  sqlc.arg(summary)::text, sqlc.arg(at)::timestamptz)::text AS problem;

-- name: AgentTasksExpire :one
SELECT hagane_agent_tasks_expire(sqlc.arg(now)::timestamptz, sqlc.arg(lim)::int)::int AS expired;

-- name: IsAgentTaskBranch :one
SELECT hagane_is_agent_task_branch(sqlc.arg(repo)::uuid, sqlc.arg(ref)::text)::boolean AS task_branch;

-- name: GitdbIsAgentTaskBranch :one
SELECT hagane_gitdb_is_agent_task_branch(sqlc.arg(repo)::bigint, sqlc.arg(ref)::text)::boolean AS task_branch;

-- name: AgentTaskForRun :many
SELECT repo_id::uuid AS repo_id, number::bigint AS number, agent_id::uuid AS agent_id, agent_login::text AS agent_login,
  coalesce(issue_number, 0)::bigint AS issue_number, prompt::text AS prompt, base::text AS base, branch::text AS branch,
  requested_by::text AS requested_by, confidential::boolean AS confidential
FROM hagane_agent_task_for_run(sqlc.arg(task)::uuid);

-- name: AgentTaskRunStarted :one
SELECT hagane_agent_task_run_started(sqlc.arg(task)::uuid, sqlc.arg(run)::bigint, sqlc.arg(at)::timestamptz)::boolean AS started;

-- name: AgentTaskJobToken :one
SELECT coalesce(hagane_agent_task_job_token(sqlc.arg(run)::bigint, sqlc.arg(secret_hash)::bytea, sqlc.arg(expires_at)::timestamptz,
  sqlc.arg(at)::timestamptz), '00000000-0000-0000-0000-000000000000')::uuid AS credential;

-- name: AgentTaskGit :many
SELECT repo_id::uuid AS repo_id, branch::text AS branch, agent_id::uuid AS agent_id, agent_login::text AS agent_login,
  agent_gitdb::bigint AS agent_gitdb, agent_issuer::text AS agent_issuer
FROM hagane_agent_task_git(sqlc.arg(credential)::uuid);

-- name: AgentGitdb :exec
SELECT hagane_agent_gitdb(sqlc.arg(agent)::uuid, sqlc.arg(gitdb_id)::bigint, sqlc.arg(issuer)::text);

-- name: GitdbAgentLogin :one
SELECT hagane_gitdb_agent_login(sqlc.arg(principal)::bigint)::text AS login;
