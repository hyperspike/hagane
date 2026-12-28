-- Hiding chosen files from agents (00460).

-- name: AgentHiddenPaths :one
-- What the request's caller has hidden from it in a repo: nothing unless
-- it is an agent.
SELECT h.org_patterns::text[] AS org_patterns, h.repo_patterns::text[] AS repo_patterns
FROM hagane_agent_hidden_paths(sqlc.arg(repo)::uuid) h;

-- name: AgentHiddenSettings :one
SELECT h.ok::boolean AS ok, h.org_patterns::text[] AS org_patterns, h.patterns::text[] AS patterns,
  h.updated_by::text AS updated_by, coalesce(h.updated_at, 'epoch')::timestamptz AS updated_at
FROM hagane_agent_hidden_settings(sqlc.arg(org)::uuid, sqlc.narg(repo)::uuid) h;

-- name: SetAgentHiddenPaths :one
SELECT hagane_set_agent_hidden_paths(sqlc.arg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(patterns)::text[],
  sqlc.arg(at)::timestamptz)::text AS problem;

-- name: GitdbAgentHidden :one
SELECT h.org_patterns::text[] AS org_patterns, h.repo_patterns::text[] AS repo_patterns
FROM hagane_gitdb_agent_hidden(sqlc.arg(principal)::bigint, sqlc.arg(repo)::bigint) h;

-- name: ActionsGitHidden :one
SELECT hagane_actions_git_hidden(sqlc.arg(secret)::bytea, sqlc.arg(now)::timestamptz)::boolean AS hidden;

-- name: QueueAgentHidden :one
-- What a repo hides from whoever enqueued a queue entry, if an agent
-- (00480: by the caller then, or the principal now).
SELECT h.org_patterns::text[] AS org_patterns, h.repo_patterns::text[] AS repo_patterns
FROM hagane_queue_entry_agent_hidden(sqlc.arg(entry)::uuid) h;

-- name: AgentCIHidden :one
-- Whether an agent is refused a run's logs, summaries or artifacts
-- (00480): the run by id, or by one of its jobs or artifacts.
SELECT hagane_agent_ci_hidden(sqlc.arg(repo)::uuid, sqlc.narg(run)::bigint, sqlc.narg(job)::bigint,
  sqlc.narg(artifact)::bigint)::boolean AS hidden;

-- name: AgentChecksHidden :one
-- Of check runs, those whose output an agent is refused (00481).
SELECT hagane_agent_checks_hidden(sqlc.arg(repo)::uuid, sqlc.arg(ids)::uuid[])::uuid[] AS ids;
