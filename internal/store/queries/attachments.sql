-- name: AttachmentBytes :one
SELECT hagane_attachment_bytes(sqlc.arg(repo_id)::uuid)::bigint AS bytes;

-- name: CreateAttachment :exec
INSERT INTO attachments (id, repo_id, uploader_id, name, content_type, size, blob_key, created_at, unlinked_at)
VALUES (sqlc.arg(id), sqlc.arg(repo_id)::uuid, sqlc.arg(uploader_id), sqlc.arg(name), sqlc.arg(content_type), sqlc.arg(size), sqlc.arg(blob_key),
  sqlc.arg(at)::timestamptz, sqlc.arg(at)::timestamptz);

-- name: GetAttachment :one
SELECT * FROM attachments WHERE repo_id = sqlc.arg(repo_id)::uuid AND id = sqlc.arg(id);

-- name: SeenAttachments :many
-- Those of ids the caller can read.
SELECT id FROM attachments WHERE repo_id = sqlc.arg(repo_id)::uuid AND id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SetAttachments :exec
SELECT hagane_set_attachments(sqlc.arg(issue)::uuid, sqlc.narg(comment)::uuid, sqlc.narg(review)::uuid, sqlc.narg(line)::uuid,
  sqlc.arg(named)::uuid[], sqlc.arg(seen)::uuid[]);

-- name: ExpireAttachments :one
SELECT hagane_expire_attachments(sqlc.arg(before)::timestamptz, sqlc.arg(lim)::int)::bigint AS n;

-- name: ChatAttachmentBytes :one
-- What conversation c's attachments count toward (quota: org or
-- uploader), for one who may write there.
SELECT used::bigint AS used, quota::text AS quota FROM hagane_chat_attachment_bytes(sqlc.arg(conversation_id)::uuid);

-- name: CreateChatAttachment :exec
INSERT INTO attachments (id, conversation_id, uploader_id, name, content_type, size, blob_key, created_at, unlinked_at)
VALUES (sqlc.arg(id), sqlc.arg(conversation_id)::uuid, sqlc.arg(uploader_id), sqlc.arg(name), sqlc.arg(content_type), sqlc.arg(size),
  sqlc.arg(blob_key), sqlc.arg(at)::timestamptz, sqlc.arg(at)::timestamptz);

-- name: GetChatAttachment :one
SELECT * FROM attachments WHERE conversation_id = sqlc.arg(conversation_id)::uuid AND id = sqlc.arg(id);

-- name: SeenChatAttachments :many
-- Those of ids, conversation c's, the caller can read.
SELECT id FROM attachments WHERE conversation_id = sqlc.arg(conversation_id)::uuid AND id = ANY(sqlc.arg(ids)::uuid[]);
