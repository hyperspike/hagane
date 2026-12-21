-- name: SetPrincipalAvatar :exec
-- The caller's own; RLS checks it is theirs.
INSERT INTO avatars (principal_id, enterprise_id, hash, image)
VALUES (hagane_current_principal(), hagane_current_enterprise(), sqlc.arg(hash), sqlc.arg(image))
ON CONFLICT (principal_id) DO UPDATE SET hash = EXCLUDED.hash, image = EXCLUDED.image, updated_at = now();

-- name: DeletePrincipalAvatar :exec
DELETE FROM avatars WHERE principal_id = hagane_current_principal();

-- name: SetOrgAvatar :exec
-- RLS checks org.profile.write on the org.
INSERT INTO avatars (org_id, enterprise_id, hash, image)
SELECT o.id, o.enterprise_id, sqlc.arg(hash), sqlc.arg(image) FROM orgs o WHERE o.id = sqlc.arg(org_id)::uuid
ON CONFLICT (org_id) DO UPDATE SET hash = EXCLUDED.hash, image = EXCLUDED.image, updated_at = now();

-- name: DeleteOrgAvatar :exec
DELETE FROM avatars WHERE org_id = sqlc.arg(org_id)::uuid;

-- name: GetPrincipalAvatar :one
SELECT a.hash, a.image FROM avatars a
JOIN principals p ON p.id = a.principal_id
WHERE lower(p.login) = lower(sqlc.arg(login)) AND p.deleted_at IS NULL;

-- name: GetOrgAvatar :one
SELECT hash, image FROM avatars WHERE org_id = sqlc.arg(org_id)::uuid;

-- name: OrgAvatarHash :one
SELECT coalesce((SELECT hash FROM avatars WHERE org_id = sqlc.arg(org_id)::uuid), '')::text;
