-- Local accounts' passwords with TOTP (00629, docs/design/local-accounts.md
-- §2): enrolling and signing in before there is a principal, Settings for
-- the account itself, and the enterprise's local_credentials; each a
-- SECURITY DEFINER function.

-- name: LocalEnrolPassword :one
SELECT outcome::text AS outcome,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(login, '')::text AS login, coalesce(is_owner, false)::boolean AS is_owner,
  coalesce(is_reset, false)::boolean AS is_reset
FROM hagane_local_enrol_password(sqlc.arg(token_hash)::bytea, sqlc.arg(provider_id)::uuid, sqlc.arg(hash)::text,
  sqlc.arg(totp)::text, sqlc.arg(step)::bigint, sqlc.arg(codes)::bytea[], sqlc.arg(at)::timestamptz);

-- name: LocalInvitationPassword :one
SELECT hagane_local_invitation_password(sqlc.arg(token_hash)::bytea, sqlc.arg(provider_id)::uuid)::boolean AS password;

-- name: LocalSignInMethods :many
SELECT slug::text AS slug, credentials::text AS credentials FROM hagane_local_sign_in_methods();

-- name: LocalPasswordAccount :one
SELECT outcome::text AS outcome,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(login, '')::text AS login, coalesce(display_name, '')::text AS display_name,
  coalesce(email, '')::text AS email, coalesce(hash, '')::text AS hash, coalesce(totp, '')::text AS totp,
  coalesce(last_step, 0)::bigint AS last_step, coalesce(wait_until, 'epoch')::timestamptz AS wait_until,
  coalesce(credentials, '')::text AS credentials, coalesce(owner, false)::boolean AS owner
FROM hagane_local_password_account(sqlc.arg(provider_id)::uuid, sqlc.arg(login)::text, sqlc.arg(at)::timestamptz);

-- name: LocalSignInFailed :one
SELECT coalesce(failures, 0)::int AS failures, coalesce(until, 'epoch')::timestamptz AS until
FROM hagane_local_sign_in_failed(sqlc.arg(provider_id)::uuid, sqlc.arg(principal_id)::uuid, sqlc.arg(at)::timestamptz);

-- name: LocalPasswordUsed :one
SELECT hagane_local_password_used(sqlc.arg(provider_id)::uuid, sqlc.arg(principal_id)::uuid,
  sqlc.narg(step)::bigint, sqlc.narg(recovery)::bytea, sqlc.arg(rehash)::text, sqlc.arg(at)::timestamptz)::text AS outcome;

-- name: LocalRecoveryUnused :one
SELECT hagane_local_recovery_unused(sqlc.arg(provider_id)::uuid, sqlc.arg(principal_id)::uuid, sqlc.arg(recovery)::bytea)::boolean AS unused;

-- name: LocalMyCredentials :one
SELECT coalesce(local, false)::boolean AS local, coalesce(owner, false)::boolean AS owner,
  coalesce(credentials, '')::text AS credentials, coalesce(password, false)::boolean AS password,
  coalesce(changed_at, 'epoch')::timestamptz AS changed_at, coalesce(totp, false)::boolean AS totp,
  coalesce(pending, false)::boolean AS pending, coalesce(recovery_codes, 0)::int AS recovery_codes,
  coalesce(passkeys, 0)::int AS passkeys, coalesce(login, '')::text AS login
FROM hagane_local_my_credentials(sqlc.arg(at)::timestamptz);

-- name: LocalMySecrets :one
SELECT coalesce(hash, '')::text AS hash, coalesce(history, '{}')::text[] AS history, coalesce(totp, '')::text AS totp,
  coalesce(last_step, 0)::bigint AS last_step, coalesce(pending, '')::text AS pending
FROM hagane_local_my_secrets(sqlc.arg(at)::timestamptz);

-- name: LocalTotpBegin :one
SELECT hagane_local_totp_begin(sqlc.arg(pending)::text, sqlc.arg(pending_until)::timestamptz, sqlc.arg(at)::timestamptz)::text AS outcome;

-- name: LocalSetPassword :one
SELECT hagane_local_set_password(sqlc.arg(hash)::text, sqlc.arg(history)::text[], sqlc.narg(step)::bigint,
  sqlc.arg(codes)::bytea[], sqlc.arg(at)::timestamptz)::text AS outcome;

-- name: LocalConfirmTotp :one
SELECT hagane_local_confirm_totp(sqlc.arg(step)::bigint, sqlc.arg(at)::timestamptz)::text AS outcome;

-- name: LocalSetRecoveryCodes :one
SELECT hagane_local_set_recovery_codes(sqlc.arg(codes)::bytea[], sqlc.arg(at)::timestamptz)::text AS outcome;

-- name: LocalDeletePassword :one
SELECT hagane_local_delete_password()::text AS outcome;

-- name: LocalCredentialsPolicy :one
SELECT hagane_local_credentials_policy(sqlc.arg(enterprise_id)::uuid)::text AS local_credentials;

-- name: SetLocalCredentials :one
SELECT hagane_local_set_credentials(sqlc.arg(enterprise_id)::uuid, sqlc.arg(mode)::text)::text AS was;
