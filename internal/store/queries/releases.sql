-- name: ListReleases :many
-- Drafts, for those who see them, then the newest.
SELECT * FROM releases WHERE repo_id = sqlc.arg(repo_id)
ORDER BY published_at DESC NULLS FIRST, id LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: GetRelease :one
SELECT * FROM releases WHERE repo_id = sqlc.arg(repo_id) AND id = sqlc.arg(id);

-- name: LockRelease :one
SELECT * FROM releases WHERE repo_id = sqlc.arg(repo_id) AND id = sqlc.arg(id) FOR UPDATE;

-- name: GetReleaseByTag :one
SELECT * FROM releases WHERE repo_id = sqlc.arg(repo_id) AND tag = sqlc.arg(tag);

-- name: LatestRelease :one
SELECT * FROM releases WHERE repo_id = sqlc.arg(repo_id) AND NOT draft AND NOT prerelease AND latest
ORDER BY published_at DESC, id LIMIT 1;

-- name: ReleasesByID :many
SELECT r.id, r.tag, r.title, r.prerelease FROM releases r WHERE r.id = ANY(sqlc.arg(ids)::uuid[]) AND NOT r.draft;

-- name: CreateRelease :one
INSERT INTO releases (repo_id, tag, target, title, body, draft, prerelease, latest, commit_sha, author_id, created_at, updated_at, published_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(tag), sqlc.arg(target), sqlc.arg(title), sqlc.arg(body), sqlc.arg(draft), sqlc.arg(prerelease),
  sqlc.arg(latest), sqlc.narg(commit_sha), sqlc.arg(author_id), sqlc.arg(at), sqlc.arg(at), sqlc.narg(published_at))
RETURNING *;

-- name: UpdateRelease :one
UPDATE releases SET tag = sqlc.arg(tag), target = sqlc.arg(target), title = sqlc.arg(title), body = sqlc.arg(body),
  draft = sqlc.arg(draft), prerelease = sqlc.arg(prerelease), latest = sqlc.arg(latest), commit_sha = sqlc.narg(commit_sha),
  published_at = sqlc.narg(published_at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id)
RETURNING *;

-- name: DeleteRelease :execrows
DELETE FROM releases WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id);

-- name: ReleaseAssets :many
SELECT * FROM release_assets WHERE release_id = ANY(sqlc.arg(releases)::uuid[]) ORDER BY release_id, name;

-- name: ReleaseAssetByName :one
SELECT a.* FROM release_assets a JOIN releases r ON r.id = a.release_id
WHERE r.repo_id = sqlc.arg(repo_id) AND r.tag = sqlc.arg(tag) AND a.name = sqlc.arg(name);

-- name: CreateReleaseAsset :one
INSERT INTO release_assets (id, release_id, repo_id, uploader_id, name, size, sha256, blob_key, created_at)
VALUES (sqlc.arg(id), sqlc.arg(release_id), sqlc.arg(repo_id), sqlc.arg(uploader_id), sqlc.arg(name), sqlc.arg(size), sqlc.arg(sha256),
  sqlc.arg(blob_key), sqlc.arg(at))
RETURNING *;

-- name: DeleteReleaseAsset :one
DELETE FROM release_assets WHERE id = sqlc.arg(id) AND release_id = sqlc.arg(release_id) AND repo_id = sqlc.arg(repo_id)
RETURNING name;

-- name: ReleaseBytes :one
SELECT hagane_release_bytes(sqlc.arg(repo_id)::uuid)::bigint AS bytes;

-- name: PullsMergedAs :many
-- The pull requests whose merge made one of shas.
SELECT i.number, i.title, i.author_id, p.merged_at FROM pulls p JOIN issues i ON i.id = p.issue_id
WHERE i.repo_id = sqlc.arg(repo_id) AND i.deleted_at IS NULL AND p.merge_commit_sha = ANY(sqlc.arg(shas)::text[])
ORDER BY p.merged_at, i.number;
