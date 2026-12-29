-- name: SCIMAuthenticate :one
SELECT provider_id::uuid AS provider_id, enterprise_id::uuid AS enterprise_id, slug::text AS slug
FROM hagane_scim_authenticate(sqlc.arg(secret_hash)::bytea, sqlc.arg(at)::timestamptz);

-- name: SCIMUsers :many
SELECT id::uuid AS id, user_name::text AS user_name, external_id::text AS external_id,
  display_name::text AS display_name, name::jsonb AS name, emails::jsonb AS emails, active::boolean AS active,
  login::text AS login, version::bigint AS version, created_at::timestamptz AS created_at,
  updated_at::timestamptz AS updated_at, gitdb_id::bigint AS gitdb_id, gitdb_issuer::text AS gitdb_issuer
FROM hagane_scim_users(sqlc.arg(provider)::uuid, sqlc.arg(attr)::text, sqlc.arg(val)::text,
  sqlc.arg(off)::int, sqlc.arg(lim)::int);

-- name: SCIMUsersCount :one
SELECT hagane_scim_users_count(sqlc.arg(provider)::uuid, sqlc.arg(attr)::text, sqlc.arg(val)::text)::bigint AS n;

-- name: SCIMCreateUser :one
SELECT outcome::text AS outcome, coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id
FROM hagane_scim_create_user(sqlc.arg(provider)::uuid, sqlc.arg(login)::text, sqlc.arg(user_name)::text,
  sqlc.arg(external_id)::text, sqlc.arg(display_name)::text, sqlc.arg(name)::jsonb, sqlc.arg(emails)::jsonb,
  sqlc.arg(active)::boolean, sqlc.arg(at)::timestamptz);

-- name: SCIMReplaceUser :one
SELECT outcome::text AS outcome, change::text AS change
FROM hagane_scim_replace_user(sqlc.arg(provider)::uuid, sqlc.arg(id)::uuid, sqlc.arg(version)::bigint,
  sqlc.arg(user_name)::text, sqlc.arg(external_id)::text, sqlc.arg(display_name)::text, sqlc.arg(name)::jsonb,
  sqlc.arg(emails)::jsonb, sqlc.arg(active)::boolean, sqlc.arg(at)::timestamptz);

-- name: SCIMDeleteUser :one
SELECT hagane_scim_delete_user(sqlc.arg(provider)::uuid, sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS deleted;

-- name: SCIMSetGitdb :exec
SELECT hagane_scim_set_gitdb(sqlc.arg(provider)::uuid, sqlc.arg(id)::uuid, sqlc.arg(gitdb_id)::bigint, sqlc.arg(issuer)::text);

-- name: SCIMGroups :many
SELECT id::uuid AS id, display_name::text AS display_name, external_id::text AS external_id,
  members::jsonb AS members, version::bigint AS version, created_at::timestamptz AS created_at,
  updated_at::timestamptz AS updated_at
FROM hagane_scim_groups(sqlc.arg(provider)::uuid, sqlc.arg(attr)::text, sqlc.arg(val)::text,
  sqlc.arg(with_members)::boolean, sqlc.arg(off)::int, sqlc.arg(lim)::int);

-- name: SCIMGroupsCount :one
SELECT hagane_scim_groups_count(sqlc.arg(provider)::uuid, sqlc.arg(attr)::text, sqlc.arg(val)::text)::bigint AS n;

-- name: SCIMCreateGroup :one
SELECT outcome::text AS outcome, coalesce(group_id, '00000000-0000-0000-0000-000000000000')::uuid AS group_id
FROM hagane_scim_create_group(sqlc.arg(provider)::uuid, sqlc.arg(display_name)::text, sqlc.arg(external_id)::text,
  sqlc.arg(members)::uuid[], sqlc.arg(at)::timestamptz);

-- name: SCIMUpdateGroup :one
SELECT hagane_scim_update_group(sqlc.arg(provider)::uuid, sqlc.arg(id)::uuid, sqlc.arg(version)::bigint,
  sqlc.narg(display_name)::text, sqlc.narg(external_id)::text, sqlc.arg(set_members)::boolean,
  sqlc.arg(set_to)::uuid[], sqlc.arg(add_members)::uuid[], sqlc.arg(remove_members)::uuid[],
  sqlc.arg(at)::timestamptz)::text AS outcome;

-- name: SCIMDeleteGroup :one
SELECT hagane_scim_delete_group(sqlc.arg(provider)::uuid, sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::boolean AS deleted;

-- The schema owner's (hagane scim-token), not the server's.

-- name: SCIMProvider :one
-- Never the local provider (00628): SCIM can't touch local accounts.
SELECT id, enterprise_id FROM identity_providers WHERE slug = sqlc.arg(slug) AND disabled_at IS NULL AND kind <> 'local';

-- name: SCIMRetireTokens :exec
-- A newer token of the same holder replaces these; they work a day more,
-- so the holder can be given the new one.
UPDATE scim_tokens SET expires_at = least(coalesce(expires_at, sqlc.arg(until)::timestamptz), sqlc.arg(until)::timestamptz)
WHERE provider_id = sqlc.arg(provider_id) AND holder = sqlc.arg(holder)::text;

-- name: SCIMInsertToken :one
INSERT INTO scim_tokens (provider_id, secret_hash, created_at, holder)
VALUES (sqlc.arg(provider_id), sqlc.arg(secret_hash), sqlc.arg(at), sqlc.arg(holder)::text)
RETURNING id;
