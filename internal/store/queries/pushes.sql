-- The push consumer's (00044), as no one.

-- name: PushCursor :one
SELECT hagane_push_cursor(sqlc.arg(name)::text)::text AS cursor;

-- name: PushSetCursor :exec
SELECT hagane_push_set_cursor(sqlc.arg(name)::text, sqlc.arg(cursor)::text, sqlc.arg(at)::timestamptz);

-- name: PushBegin :many
SELECT b.id::uuid AS id, b.enterprise_id::uuid AS enterprise_id, b.org_id::uuid AS org_id, coalesce(b.gitdb_id, 0)::bigint AS gitdb_id,
  b.full_name::text AS full_name
FROM hagane_push_begin(sqlc.narg(repo_id)::uuid, sqlc.arg(gitdb_id)::bigint, sqlc.arg(generation)::bigint, sqlc.arg(at)::timestamptz) AS b;

-- name: PushActor :many
SELECT a.id::uuid AS id, a.login::text AS login, a.kind::text AS kind, a.on_behalf_of::uuid AS on_behalf_of, a.on_behalf_login::text AS on_behalf_login
FROM hagane_push_actor(sqlc.arg(principal)::bigint, sqlc.arg(acting_for)::bigint) AS a;

-- name: PushEvent :exec
SELECT hagane_push_event(sqlc.arg(repo_id)::uuid, sqlc.arg(type)::text, sqlc.arg(perm)::text, sqlc.narg(actor)::uuid,
  sqlc.arg(payload)::jsonb, sqlc.arg(at)::timestamptz);

-- name: PushPulls :many
SELECT x.issue_id::uuid AS issue_id, x.number::bigint AS number, x.base_repo::uuid AS base_repo, coalesce(x.base_gitdb, 0)::bigint AS base_gitdb,
  x.side::text AS side, x.cross_repo::boolean AS cross_repo, x.head_ref::text AS head_ref, x.base_ref::text AS base_ref,
  x.head_sha::text AS head_sha, x.base_sha::text AS base_sha
FROM hagane_push_pulls(sqlc.arg(repo_id)::uuid, sqlc.arg(ref)::text) AS x;

-- name: PullSynchronize :one
SELECT hagane_pull_synchronize(sqlc.arg(issue_id)::uuid, sqlc.arg(after)::text, sqlc.narg(actor)::uuid, sqlc.arg(payload)::jsonb,
  sqlc.arg(at)::timestamptz)::boolean AS changed;

-- name: PullBaseMoved :exec
SELECT hagane_pull_base_moved(sqlc.arg(issue_id)::uuid, sqlc.arg(after)::text);

-- name: PullMergedOutside :one
SELECT hagane_pull_merged_outside(sqlc.arg(issue_id)::uuid, sqlc.arg(sha)::text, sqlc.narg(actor)::uuid, sqlc.arg(payload)::jsonb,
  sqlc.arg(at)::timestamptz)::boolean AS changed;

-- name: PushPrune :one
SELECT hagane_push_prune(sqlc.arg(before)::timestamptz)::bigint AS pruned;
