-- Local accounts (00628, docs/design/local-accounts.md): invitations and
-- the policy for the enterprise's owners; enrolment and passkey sign-in
-- before there is a principal, each a SECURITY DEFINER function.

-- name: LocalInvite :one
SELECT outcome::text AS outcome,
  coalesce(invitation_id, '00000000-0000-0000-0000-000000000000')::uuid AS invitation_id,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(login, '')::text AS login, coalesce(provider_slug, '')::text AS provider_slug,
  coalesce(email, '')::text AS email, coalesce(is_owner, false)::boolean AS is_owner,
  coalesce(expires_at, 'epoch')::timestamptz AS expires_at
FROM hagane_local_invite(sqlc.arg(enterprise_id)::uuid, sqlc.arg(login)::text, sqlc.arg(display_name)::text,
  sqlc.arg(email)::text, sqlc.arg(owner)::boolean, sqlc.arg(reset)::boolean, sqlc.arg(token_hash)::bytea,
  sqlc.arg(ttl)::interval, sqlc.arg(at)::timestamptz);

-- name: LocalInvitation :one
SELECT outcome::text AS outcome,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(login, '')::text AS login, coalesce(display_name, '')::text AS display_name,
  coalesce(is_owner, false)::boolean AS is_owner, coalesce(is_reset, false)::boolean AS is_reset,
  coalesce(expires_at, 'epoch')::timestamptz AS expires_at
FROM hagane_local_invitation(sqlc.arg(token_hash)::bytea, sqlc.arg(provider_id)::uuid, sqlc.arg(at)::timestamptz);

-- name: LocalEnrol :one
SELECT outcome::text AS outcome,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(login, '')::text AS login, coalesce(is_owner, false)::boolean AS is_owner,
  coalesce(is_reset, false)::boolean AS is_reset
FROM hagane_local_enrol(sqlc.arg(token_hash)::bytea, sqlc.arg(provider_id)::uuid, sqlc.arg(name)::text,
  sqlc.arg(credential_id)::bytea, sqlc.arg(record)::jsonb, sqlc.arg(synced)::boolean, sqlc.arg(at)::timestamptz);

-- name: LocalAccount :one
SELECT outcome::text AS outcome, coalesce(login, '')::text AS login, coalesce(display_name, '')::text AS display_name,
  coalesce(email, '')::text AS email, coalesce(break_glass, false)::boolean AS break_glass
FROM hagane_local_account(sqlc.arg(provider_id)::uuid, sqlc.arg(principal_id)::uuid);

-- name: LocalPasskeys :many
SELECT id::uuid AS id, credential_id::bytea AS credential_id, record::jsonb AS record
FROM hagane_local_passkeys(sqlc.arg(provider_id)::uuid, sqlc.arg(principal_id)::uuid);

-- name: LocalPasskeyUsed :exec
SELECT hagane_local_passkey_used(sqlc.arg(provider_id)::uuid, sqlc.arg(principal_id)::uuid, sqlc.arg(passkey_id)::uuid,
  sqlc.arg(record)::jsonb, sqlc.arg(at)::timestamptz);

-- name: LocalMe :one
SELECT hagane_local_me()::boolean AS local;

-- name: LocalPolicy :one
SELECT local_accounts::text AS local_accounts, provider_slug::text AS provider_slug,
  break_glass::boolean AS break_glass, owner_accounts::int AS owner_accounts
FROM hagane_local_policy(sqlc.arg(enterprise_id)::uuid, sqlc.arg(at)::timestamptz);

-- name: SetLocalPolicy :one
SELECT hagane_local_set_policy(sqlc.arg(enterprise_id)::uuid, sqlc.arg(mode)::text, sqlc.arg(at)::timestamptz)::text AS was;

-- LA5 (00631): the People list, disabling, enabling and deleting local
-- accounts, revoking invitations, and the inactivity sweep.
-- name: LocalAccounts :many
SELECT principal_id::uuid AS principal_id, login::text AS login, display_name::text AS display_name, email::text AS email,
  owner::boolean AS owner, coalesce(disabled_at, 'epoch')::timestamptz AS disabled_at, created_at::timestamptz AS created_at,
  coalesce(last_sign_in_at, 'epoch')::timestamptz AS last_sign_in_at, last_used_at::timestamptz AS last_used_at,
  passkeys::int AS passkeys, inactive::boolean AS inactive, password::boolean AS password, totp::boolean AS totp
FROM hagane_local_accounts(sqlc.arg(enterprise_id)::uuid, sqlc.arg(at)::timestamptz, sqlc.arg(idle)::interval);

-- name: LocalInvitations :many
SELECT id::uuid AS id, login::text AS login, display_name::text AS display_name, email::text AS email, owner::boolean AS owner,
  reset::boolean AS reset, created_at::timestamptz AS created_at, expires_at::timestamptz AS expires_at, created_by::text AS created_by
FROM hagane_local_invitations(sqlc.arg(enterprise_id)::uuid);

-- name: LocalChange :one
SELECT outcome::text AS outcome,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(login, '')::text AS login, coalesce(is_owner, false)::boolean AS is_owner, coalesce(changed, false)::boolean AS changed
FROM hagane_local_change(sqlc.arg(enterprise_id)::uuid, sqlc.arg(login)::text, sqlc.arg(action)::text, sqlc.arg(at)::timestamptz);

-- name: LocalRevokeInvitation :one
SELECT outcome::text AS outcome,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(login, '')::text AS login, coalesce(is_reset, false)::boolean AS is_reset
FROM hagane_local_revoke_invitation(sqlc.arg(enterprise_id)::uuid, sqlc.arg(invitation_id)::uuid, sqlc.arg(at)::timestamptz);

-- name: LocalInactiveNotices :one
SELECT hagane_local_inactive_notices(sqlc.arg(at)::timestamptz, sqlc.arg(idle)::interval)::int AS notices;

-- name: SecurityNoticeEnterprise :one
SELECT coalesce(hagane_security_notice_enterprise(sqlc.arg(notice_id)::uuid), '')::text AS slug;
