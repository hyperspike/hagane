-- Org members and repo collaborators, under RLS (the request's transaction).

-- name: ListOrgMembers :many
-- The org's own members with their role, then those who are members only
-- through a live team, as member. login '' lists every one.
WITH m AS (
  SELECT om.principal_id, rl.name::text AS role, true AS direct
  FROM org_members om JOIN roles rl ON rl.id = om.role_id
  WHERE om.org_id = sqlc.arg(org_id)
  UNION
  SELECT x.principal_id, 'member'::text, false
  FROM team_membership x
  WHERE x.org_id = sqlc.arg(org_id)
    AND NOT EXISTS (SELECT 1 FROM org_members om WHERE om.org_id = sqlc.arg(org_id) AND om.principal_id = x.principal_id)
)
SELECT p.id, p.login, p.kind, p.display_name, m.role::text AS role, m.direct::boolean AS direct
FROM m JOIN principals p ON p.id = m.principal_id AND p.deleted_at IS NULL
WHERE (sqlc.arg(login)::text = '' OR lower(p.login) = lower(sqlc.arg(login)::text))
  AND p.login COLLATE "C" > sqlc.arg(after)::text
ORDER BY p.login COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: FindEnterprisePrincipal :one
-- A live principal of the org's enterprise, by login, of one of the kinds.
SELECT p.id, p.kind FROM principals p JOIN orgs o ON o.id = sqlc.arg(org_id) AND o.enterprise_id = p.enterprise_id
WHERE lower(p.login) = lower(sqlc.arg(login)) AND p.kind = ANY(sqlc.arg(kinds)::text[]) AND p.deleted_at IS NULL;

-- name: FindOrgRole :one
-- An org role the org's enterprise may give: its own, or built in (not
-- viewer, which everyone holds).
SELECT rl.id, rl.name FROM roles rl JOIN orgs o ON o.id = sqlc.arg(org_id)
WHERE rl.level = 'org' AND rl.name = sqlc.arg(name)
  AND (rl.enterprise_id = o.enterprise_id OR (rl.enterprise_id IS NULL AND rl.name <> 'viewer'))
ORDER BY rl.enterprise_id IS NULL
LIMIT 1;

-- name: OrgRoleGrantable :one
SELECT hagane_org_role_grantable(hagane_current_principal(), sqlc.arg(org_id)::uuid, sqlc.arg(role_id)::uuid)::boolean AS ok;

-- name: SetOrgMember :exec
INSERT INTO org_members (org_id, principal_id, role_id) VALUES (sqlc.arg(org_id), sqlc.arg(principal_id), sqlc.arg(role_id))
ON CONFLICT (org_id, principal_id) DO UPDATE SET role_id = EXCLUDED.role_id;

-- name: RemoveOrgMember :one
SELECT hagane_remove_org_member(sqlc.arg(org_id)::uuid, sqlc.arg(principal_id)::uuid)::text AS outcome;

-- name: IsOrgMember :one
SELECT hagane_is_org_member(sqlc.arg(principal_id)::uuid, sqlc.arg(org_id)::uuid)::boolean AS member;

-- name: ListCollaborators :many
SELECT p.id, p.login, p.kind, p.display_name, rl.name AS role,
  -- A personal repo's role counts with no membership (00074).
  (hagane_is_org_member(p.id, r.org_id)
   OR EXISTS (SELECT 1 FROM orgs o WHERE o.id = r.org_id AND o.personal_principal_id IS NOT NULL))::boolean AS active
FROM repo_grants g JOIN repos r ON r.id = g.repo_id
JOIN principals p ON p.id = g.principal_id AND p.deleted_at IS NULL
JOIN roles rl ON rl.id = g.role_id
WHERE g.repo_id = sqlc.arg(repo_id)
  AND (sqlc.arg(login)::text = '' OR lower(p.login) = lower(sqlc.arg(login)::text))
  AND p.login COLLATE "C" > sqlc.arg(after)::text
ORDER BY p.login COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: RepoRoleGrantable :one
SELECT hagane_repo_role_grantable(sqlc.arg(repo_id)::uuid, sqlc.arg(role_id)::uuid)::boolean AS ok;

-- name: SetCollaborator :exec
INSERT INTO repo_grants (repo_id, principal_id, role_id) VALUES (sqlc.arg(repo_id), sqlc.arg(principal_id), sqlc.arg(role_id))
ON CONFLICT (repo_id, principal_id) DO UPDATE SET role_id = EXCLUDED.role_id;

-- name: RemoveCollaborator :execrows
DELETE FROM repo_grants WHERE repo_id = sqlc.arg(repo_id) AND principal_id = sqlc.arg(principal_id);
