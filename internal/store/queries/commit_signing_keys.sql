-- name: ListMyCommitKeys :many
SELECT id, kind, title, public_key, fingerprint, emails, created_at FROM commit_signing_keys
WHERE principal_id = hagane_current_principal() AND deleted_at IS NULL
ORDER BY created_at, id;

-- name: AddCommitKey :one
INSERT INTO commit_signing_keys (enterprise_id, principal_id, kind, title, public_key, fingerprint, key_ids, emails, created_at)
VALUES (hagane_current_enterprise(), hagane_current_principal(), sqlc.arg(kind), sqlc.arg(title), sqlc.arg(public_key),
  sqlc.arg(fingerprint), sqlc.arg(key_ids)::text[], sqlc.arg(emails)::text[], sqlc.arg(at))
RETURNING id, kind, title, public_key, fingerprint, emails, created_at;

-- name: RemoveCommitKey :execrows
UPDATE commit_signing_keys SET deleted_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal() AND deleted_at IS NULL;

-- name: CommitKeysFor :many
-- The repo's enterprise's live keys that a signature may name.
SELECT key_id::uuid AS key_id, kind::text AS kind, public_key::text AS public_key, fingerprint::text AS fingerprint,
  login::text AS login, emails::text[] AS emails
FROM hagane_commit_keys_for(sqlc.arg(repo)::uuid, sqlc.arg(ids)::text[]);

-- name: GitdbCommitKeysFor :many
-- The same by gitdb's repo id, for the policy hook.
SELECT key_id::uuid AS key_id, kind::text AS kind, public_key::text AS public_key, fingerprint::text AS fingerprint,
  login::text AS login, emails::text[] AS emails
FROM hagane_gitdb_commit_keys_for(sqlc.arg(gitdb_repo)::bigint, sqlc.arg(ids)::text[]);

-- name: CommitKeysVersion :one
SELECT hagane_commit_keys_version(sqlc.arg(repo)::uuid)::text AS version;

-- name: MyCommitEmails :one
-- The emails the request's own commits verify by.
SELECT hagane_my_commit_emails()::text[] AS emails;
