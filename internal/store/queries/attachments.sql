-- name: AttachmentBytes :one
SELECT hagane_attachment_bytes(sqlc.arg(repo_id)::uuid)::bigint AS bytes;

-- name: CreateAttachment :exec
INSERT INTO attachments (id, repo_id, uploader_id, name, content_type, size, blob_key, created_at, unlinked_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id), sqlc.arg(uploader_id), sqlc.arg(name), sqlc.arg(content_type), sqlc.arg(size), sqlc.arg(blob_key),
  sqlc.arg(at)::timestamptz, sqlc.arg(at)::timestamptz);

-- name: GetAttachment :one
SELECT * FROM attachments WHERE repo_id = sqlc.arg(repo_id) AND id = sqlc.arg(id);

-- name: SeenAttachments :many
-- Those of ids the caller can read.
SELECT id FROM attachments WHERE repo_id = sqlc.arg(repo_id) AND id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SetAttachments :exec
SELECT hagane_set_attachments(sqlc.arg(issue)::uuid, sqlc.narg(comment)::uuid, sqlc.narg(review)::uuid, sqlc.narg(line)::uuid,
  sqlc.arg(named)::uuid[], sqlc.arg(seen)::uuid[]);

-- name: ExpireAttachments :one
SELECT hagane_expire_attachments(sqlc.arg(before)::timestamptz, sqlc.arg(lim)::int)::bigint AS n;
