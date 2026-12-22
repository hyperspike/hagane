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
