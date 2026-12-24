-- name: ListMyCommitKeys :many
SELECT id, kind, title, public_key, fingerprint, emails, created_at, confirmed_at FROM commit_signing_keys
WHERE principal_id = hagane_current_principal() AND deleted_at IS NULL
ORDER BY created_at, id;

-- name: AddCommitKey :one
-- A key whose proof has just checked out, so confirmed as it is added.
INSERT INTO commit_signing_keys (enterprise_id, principal_id, kind, title, public_key, fingerprint, key_ids, emails, created_at, confirmed_at)
VALUES (hagane_current_enterprise(), hagane_current_principal(), sqlc.arg(kind), sqlc.arg(title), sqlc.arg(public_key),
  sqlc.arg(fingerprint), sqlc.arg(key_ids)::text[], sqlc.arg(emails)::text[], sqlc.arg(at), sqlc.arg(at))
RETURNING id, kind, title, public_key, fingerprint, emails, created_at, confirmed_at;

-- name: GetMyCommitKey :one
SELECT id, kind, title, public_key, fingerprint, emails, created_at, confirmed_at FROM commit_signing_keys
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal() AND deleted_at IS NULL;

-- name: ConfirmCommitKey :execrows
UPDATE commit_signing_keys SET confirmed_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal() AND deleted_at IS NULL AND confirmed_at IS NULL;

-- name: ReleaseUnconfirmedCommitKey :one
-- Removes whoever's unconfirmed key has this fingerprint in the caller's
-- enterprise; the id it had, or '' when there was none.
SELECT coalesce(hagane_release_unconfirmed_commit_key(sqlc.arg(fingerprint)::text, sqlc.arg(at)::timestamptz)::text, '')::text AS released;

-- name: DropMyStaleKeyChallenges :exec
DELETE FROM signing_key_challenges
WHERE principal_id = hagane_current_principal() AND (used_at IS NOT NULL OR expires_at <= sqlc.arg(at));

-- name: CountMyLiveKeyChallenges :one
SELECT count(*)::int AS n FROM signing_key_challenges
WHERE principal_id = hagane_current_principal() AND used_at IS NULL AND expires_at > sqlc.arg(at);

-- name: CreateKeyChallenge :exec
INSERT INTO signing_key_challenges (principal_id, token, created_at, expires_at)
VALUES (hagane_current_principal(), sqlc.arg(token), sqlc.arg(at), sqlc.arg(expires_at));

-- name: UseKeyChallenge :execrows
-- Spends one of the caller's live challenges; 0 when it isn't one.
UPDATE signing_key_challenges SET used_at = sqlc.arg(at)
WHERE token = sqlc.arg(token) AND principal_id = hagane_current_principal() AND used_at IS NULL AND expires_at > sqlc.arg(at);

-- name: RemoveCommitKey :execrows
UPDATE commit_signing_keys SET deleted_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal() AND deleted_at IS NULL;

-- name: CommitKeysFor :many
-- The repo's enterprise's live keys that a signature may name.
SELECT key_id::uuid AS key_id, kind::text AS kind, public_key::text AS public_key, fingerprint::text AS fingerprint,
  login::text AS login, emails::text[] AS emails, confirmed::boolean AS confirmed
FROM hagane_commit_keys_for(sqlc.arg(repo)::uuid, sqlc.arg(ids)::text[]);

-- name: GitdbCommitKeysFor :many
-- The same by gitdb's repo id, for the policy hook.
SELECT key_id::uuid AS key_id, kind::text AS kind, public_key::text AS public_key, fingerprint::text AS fingerprint,
  login::text AS login, emails::text[] AS emails, confirmed::boolean AS confirmed
FROM hagane_gitdb_commit_keys_for(sqlc.arg(gitdb_repo)::bigint, sqlc.arg(ids)::text[]);

-- name: CommitKeysVersion :one
SELECT hagane_commit_keys_version(sqlc.arg(repo)::uuid)::text AS version;

-- name: MyCommitEmails :one
-- The emails the request's own commits verify by.
SELECT hagane_my_commit_emails()::text[] AS emails;
