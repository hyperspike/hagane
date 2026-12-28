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
  coalesce(t.finished_at, 'epoch')::timestamptz AS finished_at,
  -- Its thread (CH5): its issue's, or its own.
  coalesce((SELECT x.thread FROM hagane_chat_task_of(t.id) x), t.id)::uuid AS conversation_id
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
  sqlc.arg(normalised)::text, sqlc.arg(input_tokens)::bigint, sqlc.arg(output_tokens)::bigint, sqlc.arg(cached_tokens)::bigint, sqlc.arg(cost)::bigint,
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

-- name: AgentTaskSettings :many
SELECT label::text AS label, default_agent::text AS default_agent, require_actions::boolean AS require_actions,
  review_agent::text AS review_agent, review_on_push::boolean AS review_on_push
FROM hagane_agent_task_settings(sqlc.arg(repo)::uuid);

-- name: SetAgentTaskSettings :one
SELECT hagane_set_agent_task_settings(sqlc.arg(repo)::uuid, sqlc.arg(label)::text, sqlc.arg(agent)::text,
  sqlc.narg(require_actions)::boolean, sqlc.narg(review_agent)::text, sqlc.narg(review_on_push)::boolean)::text AS problem;

-- name: AgentTaskReview :one
-- The repo's review agent's task for a pull request made ready (00470).
SELECT hagane_agent_task_review(sqlc.arg(enterprise)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(repo)::uuid, sqlc.arg(actor)::uuid,
  sqlc.arg(pull)::bigint, sqlc.arg(at)::timestamptz)::int AS made;

-- name: AgentTaskRereview :one
-- The same for a pull request's new commits, where the repo asks (00490).
SELECT hagane_agent_task_rereview(sqlc.arg(enterprise)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(repo)::uuid, sqlc.arg(actor)::uuid,
  sqlc.arg(pull)::bigint, sqlc.arg(at)::timestamptz)::int AS made;

-- name: AgentTaskNoWorkflow :one
-- Fails a queued task no workflow took, where its repo requires Actions.
SELECT hagane_agent_task_no_workflow(sqlc.arg(task)::uuid, sqlc.arg(at)::timestamptz)::boolean AS failed;

-- name: AgentTaskEvents :many
SELECT x.enterprise_id::uuid AS enterprise_id, x.seq::bigint AS seq, x.type::text AS type,
  coalesce(x.repo_id, '00000000-0000-0000-0000-000000000000')::uuid AS repo_id, coalesce(x.actor_id, '00000000-0000-0000-0000-000000000000')::uuid AS actor_id,
  coalesce(x.payload, 'null'::jsonb)::jsonb AS payload, x.at::timestamptz AS at
FROM hagane_agent_task_events(sqlc.arg(types)::text[], sqlc.arg(lim)::int) AS x;

-- name: AgentTaskAdvance :one
SELECT hagane_agent_task_advance(sqlc.arg(enterprise)::uuid, sqlc.arg(upto)::bigint)::boolean AS moved;

-- name: AgentTaskTrigger :one
SELECT hagane_agent_task_trigger(sqlc.arg(enterprise)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(repo)::uuid, sqlc.arg(actor)::uuid,
  sqlc.arg(issue)::bigint, sqlc.arg(assignees)::text[], sqlc.arg(labels)::text[], sqlc.arg(mentions)::text[], sqlc.arg(prompt)::text,
  sqlc.narg(source_id)::uuid, sqlc.arg(at)::timestamptz)::int AS made;

-- name: AgentTaskUntrigger :one
SELECT hagane_agent_task_untrigger(sqlc.arg(enterprise)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(repo)::uuid, sqlc.arg(actor)::uuid,
  sqlc.arg(issue)::bigint, sqlc.arg(source)::text, sqlc.arg(login)::text, sqlc.arg(label)::text, sqlc.arg(at)::timestamptz)::int AS cancelled;

-- name: AgentTasksReleaseAll :one
SELECT hagane_agent_tasks_release_all(sqlc.arg(now)::timestamptz)::int AS released;

-- name: AgentTasksHeld :many
SELECT reason::text AS reason, n::bigint AS n FROM hagane_agent_tasks_held();

-- name: AgentBudgets :many
SELECT monthly_cost::bigint AS monthly_cost, max_running::int AS max_running, spent::bigint AS spent
FROM hagane_agent_budgets(sqlc.arg(org)::uuid, sqlc.arg(at)::timestamptz);

-- name: SetAgentBudgets :one
SELECT hagane_set_agent_budgets(sqlc.arg(org)::uuid, sqlc.arg(monthly_cost)::bigint, sqlc.arg(max_running)::int,
  sqlc.arg(at)::timestamptz)::text AS problem;

-- name: AgentUsage :many
SELECT agent::text AS agent, cost::bigint AS cost, tasks::bigint AS tasks FROM hagane_agent_usage(sqlc.arg(org)::uuid, sqlc.arg(month)::date);

-- name: AgentTaskLimits :many
SELECT agent_id::uuid AS agent_id, monthly_cost::bigint AS monthly_cost, max_running::int AS max_running, max_cost::bigint AS max_cost
FROM hagane_agent_task_limits(sqlc.arg(agents)::uuid[]);

-- name: SetAgentTaskLimits :one
SELECT hagane_set_agent_task_limits(sqlc.arg(agent)::uuid, sqlc.narg(monthly_cost)::bigint, sqlc.narg(max_running)::int,
  sqlc.narg(max_cost)::bigint, sqlc.arg(at)::timestamptz)::text AS problem;
