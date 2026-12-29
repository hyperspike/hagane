-- Passkeys (00540, docs/design/passkey-admin-approval.md). Your own
-- passkeys and checks are your rows (row-level security); others' are read
-- and changed only through the SECURITY DEFINER functions.

-- name: MyPasskeys :many
SELECT id, name, credential_id, record, synced, created_at, last_used_at
FROM passkeys WHERE principal_id = hagane_current_principal()
ORDER BY created_at, id;

-- name: CreatePasskey :one
INSERT INTO passkeys (enterprise_id, principal_id, name, credential_id, record, synced, created_at)
VALUES (hagane_current_enterprise(), hagane_current_principal(), sqlc.arg(name), sqlc.arg(credential_id), sqlc.arg(record),
  sqlc.arg(synced), sqlc.arg(at))
RETURNING id, name, credential_id, record, synced, created_at, last_used_at;

-- name: RenamePasskey :one
UPDATE passkeys SET name = sqlc.arg(name) WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal()
RETURNING id, name, credential_id, record, synced, created_at, last_used_at;

-- name: DeletePasskey :execrows
DELETE FROM passkeys WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal();

-- name: UsePasskey :exec
UPDATE passkeys SET record = sqlc.arg(record), last_used_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal();

-- name: PasskeyNotice :exec
SELECT hagane_passkey_notice(sqlc.arg(event)::text, sqlc.arg(at)::timestamptz);

-- name: CreatePasskeyCheck :one
INSERT INTO passkey_checks (enterprise_id, principal_id, credential_id, kind, operation, method, path, request_digest, body,
  permission, resource_kind, resource_id, session_data, two_person, created_at, expires_at)
VALUES (hagane_current_enterprise(), hagane_current_principal(), hagane_current_credential(), sqlc.arg(kind), sqlc.arg(operation),
  sqlc.arg(method), sqlc.arg(path), sqlc.arg(request_digest), sqlc.narg(body), sqlc.arg(permission), sqlc.arg(resource_kind),
  sqlc.narg(resource_id), sqlc.arg(session_data), sqlc.arg(two_person), sqlc.arg(at), sqlc.arg(expires_at))
RETURNING id;

-- name: GetPasskeyCheck :one
SELECT id, credential_id, kind, operation, method, path, request_digest, session_data, two_person, state, created_at, expires_at,
  answered_at, passkey_id, decided_at, reason, used_at
FROM passkey_checks WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal();

-- name: AnswerPasskeyCheck :execrows
UPDATE passkey_checks SET state = sqlc.arg(state), answered_at = sqlc.arg(at)::timestamptz, passkey_id = sqlc.narg(passkey_id),
  expires_at = sqlc.arg(expires_at)
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal() AND credential_id = hagane_current_credential()
  AND state = 'open' AND expires_at > sqlc.arg(at);

-- name: UsePasskeyCheck :one
-- Takes a check for this request: once, by the session asked, in time.
UPDATE passkey_checks SET state = 'used', used_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal() AND credential_id = hagane_current_credential()
  AND kind = sqlc.arg(kind) AND operation = sqlc.arg(operation) AND request_digest = sqlc.arg(request_digest)
  AND state IN ('answered', 'approved') AND expires_at > sqlc.arg(at)
RETURNING id, passkey_id, two_person, decided_by;

-- name: ServiceAccount :one
-- Whether the caller is a service account: an enterprise's own bot, not
-- an org's (passkey-admin-approval.md, Service accounts).
SELECT EXISTS (SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND p.kind = 'bot'
  AND p.org_id IS NULL AND p.deleted_at IS NULL)::boolean AS service_account;

-- name: PasskeyState :one
SELECT mode::text AS mode, grace_days::int AS grace_days, two_person::boolean AS two_person,
  coalesce(required_since, 'epoch')::timestamptz AS required_since, passkeys::int AS passkeys, admin::boolean AS admin
FROM hagane_passkey_state();

-- name: PasskeyPolicy :one
SELECT coalesce(pp.mode, 'off')::text AS mode, coalesce(pp.grace_days, 14)::int AS grace_days,
  coalesce(pp.two_person, false)::boolean AS two_person, pp.required_since, pp.updated_at
FROM (SELECT sqlc.arg(enterprise_id)::uuid AS eid) e LEFT JOIN passkey_policies pp ON pp.enterprise_id = e.eid;

-- name: SetPasskeyPolicy :one
INSERT INTO passkey_policies (enterprise_id, mode, grace_days, two_person, required_since, updated_at)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(mode), sqlc.arg(grace_days), sqlc.arg(two_person),
  CASE WHEN sqlc.arg(mode)::text = 'required' THEN sqlc.arg(at)::timestamptz END, sqlc.arg(at))
ON CONFLICT (enterprise_id) DO UPDATE SET mode = EXCLUDED.mode, grace_days = EXCLUDED.grace_days, two_person = EXCLUDED.two_person,
  required_since = CASE WHEN EXCLUDED.mode = 'required' THEN coalesce(passkey_policies.required_since, EXCLUDED.required_since) END,
  updated_at = EXCLUDED.updated_at
RETURNING mode, grace_days, two_person, required_since, updated_at;

-- name: PasskeyApprovals :many
SELECT id::uuid AS id, login::text AS login, operation::text AS operation, method::text AS method, path::text AS path,
  coalesce(body, '{}')::jsonb AS body, answered_at::timestamptz AS answered_at, expires_at::timestamptz AS expires_at
FROM hagane_passkey_approvals(sqlc.arg(at)::timestamptz);

-- name: DecidePasskeyCheck :one
SELECT coalesce(hagane_passkey_decide(sqlc.arg(id)::uuid, sqlc.arg(approve)::boolean, sqlc.narg(passkey_id)::uuid,
  sqlc.arg(reason)::text, sqlc.arg(at)::timestamptz), '')::text AS login;

-- name: PasskeyDecider :one
SELECT coalesce(d.login, '')::text AS login, d.id FROM hagane_passkey_decider(sqlc.arg(id)::uuid) d;

-- name: PasskeyEnrolment :many
SELECT principal_id::uuid AS principal_id, login::text AS login, enterprise_owner::boolean AS enterprise_owner,
  org_owner::int AS org_owner, passkeys::int AS passkeys, coalesce(last_used_at, 'epoch')::timestamptz AS last_used_at
FROM hagane_passkey_enrolment();

-- name: MemberPasskeys :many
SELECT id::uuid AS id, name::text AS name, synced::boolean AS synced, created_at::timestamptz AS created_at,
  coalesce(last_used_at, 'epoch')::timestamptz AS last_used_at
FROM hagane_member_passkeys(sqlc.arg(login)::text);

-- name: ResetPasskeys :many
SELECT principal_id::uuid AS principal_id, removed::int AS removed
FROM hagane_reset_passkeys(sqlc.arg(login)::text, sqlc.arg(at)::timestamptz);

-- name: UsePasskeyRegistration :one
-- Takes a registration's challenge: once, by the session that began it, in time.
UPDATE passkey_checks SET state = 'used', used_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND principal_id = hagane_current_principal() AND credential_id = hagane_current_credential()
  AND kind = 'register' AND state = 'open' AND expires_at > sqlc.arg(at)
RETURNING session_data;
