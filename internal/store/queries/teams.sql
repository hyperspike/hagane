-- Teams, under RLS (the request's transaction).

-- name: ListTeams :many
SELECT t.id, t.slug, t.name, t.description, t.created_at, t.updated_at, o.login AS org_login,
  coalesce(pt.slug, '')::text AS parent_slug,
  coalesce(t.idp_group_id, '00000000-0000-0000-0000-000000000000')::uuid AS idp_group_id,
  coalesce(g.display_name, '')::text AS group_name, coalesce(hagane_idp_slug(g.provider_id), '')::text AS group_idp,
  (SELECT count(*) FROM team_membership x JOIN principals p ON p.id = x.principal_id AND p.deleted_at IS NULL
   WHERE x.team_id = t.id)::bigint AS members_count,
  (SELECT count(*) FROM idp_group_members gm JOIN principals p ON p.id = gm.principal_id AND p.deleted_at IS NULL
   WHERE gm.group_id = g.id)::bigint AS group_members_count
FROM teams t JOIN orgs o ON o.id = t.org_id LEFT JOIN idp_groups g ON g.id = t.idp_group_id
LEFT JOIN teams pt ON pt.id = t.parent_id
WHERE t.org_id = sqlc.arg(org_id) AND t.deleted_at IS NULL
  AND (sqlc.arg(slug)::text = '' OR t.slug = sqlc.arg(slug)::text)
  AND t.slug > sqlc.arg(after)::text
ORDER BY t.slug
LIMIT sqlc.arg(lim);

-- name: CreateTeam :one
INSERT INTO teams (enterprise_id, org_id, slug, name, description, parent_id, created_at, updated_at)
SELECT o.enterprise_id, o.id, sqlc.arg(slug), sqlc.arg(name), sqlc.arg(description), sqlc.narg(parent_id)::uuid, sqlc.arg(now), sqlc.arg(now)
FROM orgs o WHERE o.id = sqlc.arg(org_id)
RETURNING id;

-- name: UpdateTeam :one
UPDATE teams SET name = coalesce(sqlc.narg(name), name), description = coalesce(sqlc.narg(description), description),
  updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL
RETURNING id;

-- name: DeleteTeam :exec
UPDATE teams SET deleted_at = sqlc.arg(now)::timestamptz WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: ListTeamMembers :many
SELECT p.id, p.login, p.kind, p.display_name, x.role::text AS role
FROM team_membership x JOIN principals p ON p.id = x.principal_id AND p.deleted_at IS NULL
WHERE x.team_id = sqlc.arg(team_id) AND p.login COLLATE "C" > sqlc.arg(after)::text
ORDER BY p.login COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: FindTeamCandidate :one
-- A user or bot of the team's enterprise, by login.
SELECT p.id FROM principals p JOIN teams t ON t.id = sqlc.arg(team_id) AND t.enterprise_id = p.enterprise_id
WHERE lower(p.login) = lower(sqlc.arg(login)) AND p.kind IN ('user', 'bot') AND p.deleted_at IS NULL;

-- name: AddTeamMember :one
-- added is false when they were on the team already.
INSERT INTO team_members (team_id, principal_id, role) VALUES (sqlc.arg(team_id), sqlc.arg(principal_id), sqlc.arg(role))
ON CONFLICT (team_id, principal_id) DO UPDATE SET role = EXCLUDED.role
RETURNING (xmax = 0)::boolean AS added;

-- name: RemoveTeamMember :execrows
DELETE FROM team_members WHERE team_id = sqlc.arg(team_id) AND principal_id = sqlc.arg(principal_id);

-- name: ListTeamRepos :many
SELECT r.name, rl.name AS role
-- A repo since transferred out of the team's org isn't the team's (the
-- permission function ignores the grant too).
FROM team_repo_grants g JOIN teams t ON t.id = g.team_id
JOIN repos r ON r.id = g.repo_id AND r.deleted_at IS NULL AND r.org_id = t.org_id
JOIN roles rl ON rl.id = g.role_id
WHERE g.team_id = sqlc.arg(team_id) AND r.name COLLATE "C" > sqlc.arg(after)::text
ORDER BY r.name COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: FindOrgRepo :one
SELECT r.id FROM repos r WHERE r.org_id = sqlc.arg(org_id) AND lower(r.name) = lower(sqlc.arg(name)) AND r.deleted_at IS NULL;

-- name: FindRepoRole :one
-- A repo role the org's enterprise may use: its own, or built in.
SELECT rl.id, rl.name FROM roles rl JOIN orgs o ON o.id = sqlc.arg(org_id)
WHERE rl.level = 'repo' AND rl.name = sqlc.arg(name)
  AND (rl.enterprise_id IS NULL OR rl.enterprise_id = o.enterprise_id)
ORDER BY rl.enterprise_id IS NULL
LIMIT 1;

-- name: SetTeamRepo :exec
INSERT INTO team_repo_grants (team_id, repo_id, role_id) VALUES (sqlc.arg(team_id), sqlc.arg(repo_id), sqlc.arg(role_id))
ON CONFLICT (team_id, repo_id) DO UPDATE SET role_id = EXCLUDED.role_id;

-- name: RemoveTeamRepo :exec
DELETE FROM team_repo_grants WHERE team_id = sqlc.arg(team_id) AND repo_id = sqlc.arg(repo_id);

-- name: LinkTeamGroup :one
-- The group must be a live one of the team's enterprise.
UPDATE teams t SET idp_group_id = g.id, updated_at = sqlc.arg(now)
FROM idp_groups g
WHERE t.id = sqlc.arg(team_id) AND t.deleted_at IS NULL
  AND g.id = sqlc.arg(group_id) AND g.deleted_at IS NULL AND g.enterprise_id = t.enterprise_id
RETURNING t.id;

-- name: ClearTeamMembers :exec
DELETE FROM team_members WHERE team_id = sqlc.arg(team_id);

-- name: UnlinkTeamGroup :exec
UPDATE teams SET idp_group_id = NULL, updated_at = sqlc.arg(now) WHERE id = sqlc.arg(team_id) AND deleted_at IS NULL;

-- name: ListIdpGroups :many
SELECT g.id, g.display_name, coalesce(hagane_idp_slug(g.provider_id), '')::text AS idp,
  (SELECT count(*) FROM idp_group_members gm JOIN principals p ON p.id = gm.principal_id AND p.deleted_at IS NULL
   WHERE gm.group_id = g.id)::bigint AS members_count
FROM idp_groups g JOIN orgs o ON o.id = sqlc.arg(org_id) AND o.enterprise_id = g.enterprise_id
WHERE g.deleted_at IS NULL
  AND (g.display_name COLLATE "C", g.id::text) > (sqlc.arg(after_name)::text, sqlc.arg(after_id)::text)
ORDER BY g.display_name COLLATE "C", g.id::text
LIMIT sqlc.arg(lim);

-- name: AuthorizeTeam :one
SELECT team_id::uuid AS team_id, effective::text[] AS effective, held::text[] AS held, sso::text AS sso
FROM hagane_authorize_team(sqlc.arg(org_login)::text, sqlc.arg(slug)::text);

-- name: SetTeamParent :exec
UPDATE teams SET parent_id = sqlc.narg(parent_id)::uuid, updated_at = sqlc.arg(now) WHERE id = sqlc.arg(id) AND deleted_at IS NULL;
