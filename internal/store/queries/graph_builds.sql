-- The code graph builder's (00074), as no one.

-- name: GraphQueue :one
SELECT hagane_graph_queue(sqlc.arg(lim)::int, sqlc.arg(now)::timestamptz)::int AS queued;

-- name: GraphClaim :many
SELECT c.repo_id::uuid AS repo_id, c.org_id::uuid AS org_id, c.gitdb_id::bigint AS gitdb_id, c.owner::text AS owner,
  c.name::text AS name, c.branch::text AS branch, c.commit_id::text AS commit_id, c.attempts::int AS attempts
FROM hagane_graph_claim(sqlc.arg(now)::timestamptz, sqlc.arg(lease)::interval) AS c;

-- name: GraphDone :exec
SELECT hagane_graph_done(sqlc.arg(repo_id)::uuid, sqlc.arg(branch)::text, sqlc.arg(commit_id)::text, sqlc.arg(err)::text,
  sqlc.arg(now)::timestamptz);

-- name: GraphBuildsOf :many
-- started_at and failed_at are the epoch when unset.
SELECT b.branch::text AS branch, b.commit_id::text AS commit_id, b.state::text AS state, b.attempts::int AS attempts,
  b.last_error::text AS last_error, b.queued_at::timestamptz AS queued_at, coalesce(b.started_at, 'epoch')::timestamptz AS started_at,
  coalesce(b.failed_at, 'epoch')::timestamptz AS failed_at
FROM hagane_graph_builds_of(sqlc.arg(repo_id)::uuid, sqlc.arg(now)::timestamptz) AS b;

-- name: GraphReposPresent :many
-- Which of ids Hagane still has, and their orgs (00100).
SELECT p.id::uuid AS id, p.org_id::uuid AS org_id FROM hagane_graph_repos_present(sqlc.arg(ids)::uuid[]) AS p;

-- name: GraphRequeue :one
SELECT hagane_graph_requeue(sqlc.arg(repo_id)::uuid, sqlc.arg(branches)::text[], sqlc.arg(commits)::text[],
  sqlc.arg(now)::timestamptz)::int AS queued;

-- Planning in the code graph (00158).

-- name: GraphPlanningClaim :many
SELECT c.repo_id::uuid AS repo_id, c.org_id::uuid AS org_id, c.gitdb_id::bigint AS gitdb_id, c.owner::text AS owner,
  c.name::text AS name, c.branch::text AS branch, c.queued_at::timestamptz AS queued_at, c.attempts::int AS attempts
FROM hagane_graph_planning_claim(sqlc.arg(now)::timestamptz, sqlc.arg(lease)::interval) AS c;

-- name: GraphPlanningDone :exec
SELECT hagane_graph_planning_done(sqlc.arg(repo_id)::uuid, sqlc.arg(queued_at)::timestamptz, sqlc.arg(err)::text,
  sqlc.arg(now)::timestamptz);

-- name: GraphPlanning :one
-- Null unless branch is the repo's default.
SELECT hagane_graph_planning(sqlc.arg(repo_id)::uuid, sqlc.arg(branch)::text)::jsonb AS planning;

-- name: GraphReadableProjects :one
-- As the request.
SELECT hagane_graph_readable_projects(sqlc.arg(repo_id)::uuid)::uuid[] AS projects;

-- name: GraphPlanningQueue :exec
-- As a worker, or a request that may change the repo.
SELECT hagane_graph_planning_queue(sqlc.arg(repo_id)::uuid, sqlc.narg(branch)::text, sqlc.arg(now)::timestamptz, sqlc.arg(delay)::interval,
  sqlc.arg(linked)::boolean);

-- name: GraphPlanningPartial :one
SELECT hagane_graph_planning_partial(sqlc.arg(repo_id)::uuid, sqlc.arg(now)::timestamptz, sqlc.arg(delay)::interval,
  sqlc.arg(most)::int, sqlc.arg(partial)::boolean)::boolean AS queued;

-- name: GraphMergeChanges :many
SELECT c.commit_id::text AS commit_id, c.paths::text[] AS paths, c.lines::jsonb AS lines
FROM hagane_graph_merge_changes(sqlc.arg(repo_id)::uuid, sqlc.arg(commits)::text[]) AS c;

-- name: GraphMergeChangePut :exec
SELECT hagane_graph_merge_change_put(sqlc.arg(repo_id)::uuid, sqlc.arg(commit_id)::text, sqlc.arg(paths)::text[],
  sqlc.arg(lines)::jsonb, sqlc.arg(now)::timestamptz);
