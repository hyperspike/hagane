-- name: RequestTokenApproval :many
-- A request for a credential in an org (or a repo's), made outside the
-- refused request's transaction: its id and state, or none.
SELECT r.id::uuid AS id, r.state::text AS state
FROM hagane_request_token_approval(sqlc.arg(credential)::uuid, sqlc.narg(org_id)::uuid, sqlc.narg(repo_id)::uuid, sqlc.arg(at)::timestamptz) r;

-- name: RequestTokenApprovalNamed :one
-- The caller's new token names an org: pending, '' (none needed) or unknown.
SELECT hagane_request_token_approval_named(sqlc.arg(credential)::uuid, sqlc.arg(org_login)::text, sqlc.arg(at)::timestamptz)::text AS result;

-- name: TokenApprovals :many
-- An org's requests, for its owners; state '' for all. One row with found
-- false when the caller may not see them.
SELECT a.found::boolean AS found, coalesce(a.id, '00000000-0000-0000-0000-000000000000')::uuid AS id,
  coalesce(a.token_id, '00000000-0000-0000-0000-000000000000')::uuid AS token_id, a.token_name::text AS token_name,
  a.owner_login::text AS owner_login, a.permissions::text[] AS permissions,
  coalesce(a.expires_at, 'epoch')::timestamptz AS expires_at, a.state::text AS state, a.reason::text AS reason,
  coalesce(a.requested_at, 'epoch')::timestamptz AS requested_at, a.decided_by::text AS decided_by,
  coalesce(a.decided_at, 'epoch')::timestamptz AS decided_at
FROM hagane_token_approvals(sqlc.arg(org_login)::text, sqlc.arg(state)::text) a;

-- name: DecideTokenApproval :one
-- approve, deny or revoke: '' when done, not_found or state.
SELECT d.result::text AS result, d.owner_login::text AS owner_login,
  coalesce(d.token_id, '00000000-0000-0000-0000-000000000000')::uuid AS token_id
FROM hagane_decide_token_approval(sqlc.arg(org_login)::text, sqlc.arg(id)::uuid, sqlc.arg(decision)::text,
  sqlc.arg(reason)::text, sqlc.arg(at)::timestamptz) d;

-- name: MyTokenApprovals :many
-- The caller's own tokens' requests.
SELECT a.credential_id::uuid AS credential_id, a.id::uuid AS id, a.org_login::text AS org_login, a.state::text AS state,
  a.reason::text AS reason
FROM hagane_my_token_approvals() a;
