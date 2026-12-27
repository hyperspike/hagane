-- name: RepoMirrors :many
SELECT id, direction, url, username, (secret <> '')::boolean AS has_secret, known_hosts, extract(epoch FROM every)::int AS every_secs, prune, enabled, created_at, next_at,
  last_at, last_status, last_error, failures
FROM repo_mirrors WHERE repo_id = sqlc.arg(repo_id) ORDER BY direction, created_at, id;

-- name: CreateRepoMirror :one
INSERT INTO repo_mirrors (id, repo_id, direction, url, username, secret, known_hosts, every, prune, created_by, created_at, next_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id), sqlc.arg(direction), sqlc.arg(url), sqlc.arg(username), sqlc.arg(secret), sqlc.arg(known_hosts)::text[],
  make_interval(secs => sqlc.arg(every_secs)::int), sqlc.arg(prune), hagane_current_principal(), sqlc.arg(at), sqlc.arg(at))
RETURNING id;

-- name: UpdateRepoMirror :execrows
UPDATE repo_mirrors SET
  enabled = coalesce(sqlc.narg(enabled), enabled), every = coalesce(make_interval(secs => sqlc.narg(every_secs)::int), every), prune = coalesce(sqlc.narg(prune), prune),
  known_hosts = coalesce(sqlc.narg(known_hosts)::text[], known_hosts), username = coalesce(sqlc.narg(username), username),
  secret = coalesce(sqlc.narg(secret), secret)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id);

-- name: SyncRepoMirror :execrows
UPDATE repo_mirrors SET next_at = sqlc.arg(at) WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id) AND enabled;

-- name: DeleteRepoMirror :execrows
DELETE FROM repo_mirrors WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id);

-- name: MirroredFrom :one
SELECT hagane_mirrored_from(sqlc.arg(repo_id)::uuid)::text;

-- name: GitdbPullMirror :one
SELECT hagane_gitdb_pull_mirror(sqlc.arg(grid)::bigint)::boolean;

-- name: MirrorClaim :many
SELECT m.id::uuid AS id, m.repo_id::uuid AS repo_id, m.gitdb_id::bigint AS gitdb_id, m.direction::text AS direction, m.url::text AS url,
  m.username::text AS username, m.secret::text AS secret, m.known_hosts::text[] AS known_hosts, m.prune::boolean AS prune,
  extract(epoch FROM m.every)::int AS every_secs, m.failures::int AS failures
FROM hagane_mirror_claim(sqlc.arg(now)::timestamptz, sqlc.arg(until)::timestamptz, sqlc.arg(lease)::uuid, sqlc.arg(lim)::integer) m;

-- name: MirrorDone :one
SELECT coalesce(hagane_mirror_done(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(at)::timestamptz, sqlc.arg(status)::text,
  sqlc.arg(error)::text, sqlc.arg(next)::timestamptz), false)::boolean;

-- name: MirrorPushed :exec
SELECT hagane_mirror_pushed(sqlc.arg(repo_id)::uuid, sqlc.arg(now)::timestamptz);
