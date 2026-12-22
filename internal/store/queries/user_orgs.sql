-- name: ListMyOrgs :many
-- The caller's orgs by login, with its effective permissions in each, as
-- getOrganization gives them (a credential's narrowing and unmet SSO
-- applied).
SELECT o.id, o.login, o.name, o.created_at,
       (SELECT effective FROM hagane_authorize_org(o.login))::text[] AS effective,
       coalesce((SELECT hash FROM avatars WHERE org_id = o.id), '')::text AS avatar_hash
FROM orgs o
WHERE o.enterprise_id = hagane_current_enterprise()
  AND o.deleted_at IS NULL
  AND o.personal_principal_id IS NULL
  AND hagane_is_org_member(hagane_current_principal(), o.id)
  AND o.login COLLATE "C" > sqlc.arg(after)::text
ORDER BY o.login COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: CreateOrg :one
SELECT hagane_create_org(sqlc.arg(enterprise_id)::uuid, sqlc.arg(login)::text, sqlc.arg(name)::text, sqlc.arg(at)::timestamptz)::uuid AS id;

-- name: MyOrgPerms :one
SELECT hagane_principal_org_perms(hagane_current_principal(), sqlc.arg(org_id)::uuid)::text[] AS perms;

-- name: UpdateOrgName :one
SELECT hagane_update_org_name(sqlc.arg(org_id)::uuid, sqlc.arg(name)::text)::text AS was;
