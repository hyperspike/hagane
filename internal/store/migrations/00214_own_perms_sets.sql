-- +goose Up
-- hagane_own_repos_perms and hagane_own_projects_perms, which every list of
-- what a caller can read goes through (hagane_request_repos_perms: search,
-- the activity feed, reference links, project items), did their work once a
-- repo or a project:
--   - the repo version unnested each repo's visibility permissions, put them
--     in a UNION with each granted role's, and grouped them back by repo: at
--     2,000 repos, some 20,000 rows to sort for a handful of distinct answers;
--   - the project version ran a subquery over every grant once a project;
--     and, in a generic plan, which PostgreSQL 18 caches SQL functions' plans
--     as, the org admin test (hagane_principal_org_perms) ran once a project
--     rather than once an org.
-- Now each repo's visibility permissions and granted roles, or each
-- project's granted roles, are a key; the permissions are worked out once a
-- key, and admins is materialized. The answers are the same. At 2,000 repos
-- the repo version takes 2.6 ms a call against 5.0; at 700 projects the
-- project version 3 ms against 100.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_own_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE rs AS (SELECT r.id, r.org_id, o.personal_principal_id IS NOT NULL AS personal
                        FROM repos r JOIN orgs o ON o.id = r.org_id WHERE rids IS NULL OR r.id = ANY(rids)),
  live AS (SELECT id FROM principals WHERE id = p AND deleted_at IS NULL),
  m AS (SELECT om.org_id, om.role_id FROM org_members om JOIN live ON live.id = om.principal_id),
  tm AS (SELECT DISTINCT x.org_id, x.team_id FROM team_membership x JOIN live ON live.id = x.principal_id),
  -- As hagane_own_repo_perms: the tree is at most 8 deep; the bound only
  -- guards the recursion.
  above(org_id, team_id, n) AS (
    SELECT org_id, team_id, 1 FROM tm
    UNION
    SELECT above.org_id, t.parent_id, above.n + 1 FROM above JOIN teams t ON t.id = above.team_id
    JOIN teams pt ON pt.id = t.parent_id AND pt.deleted_at IS NULL
    WHERE above.n < 16
  ),
  granted AS (
    SELECT g.repo_id, g.role_id FROM repo_grants g JOIN rs ON rs.id = g.repo_id
    WHERE g.principal_id = p
      AND (EXISTS (SELECT 1 FROM m WHERE m.org_id = rs.org_id) OR EXISTS (SELECT 1 FROM tm WHERE tm.org_id = rs.org_id)
           OR (rs.personal AND EXISTS (SELECT 1 FROM live)))
    UNION
    SELECT rs.id, o.repo_role_id FROM rs JOIN m ON m.org_id = rs.org_id JOIN roles o ON o.id = m.role_id
    WHERE o.repo_role_id IS NOT NULL
    UNION
    SELECT g.repo_id, g.role_id FROM team_repo_grants g JOIN rs ON rs.id = g.repo_id
    JOIN (SELECT DISTINCT org_id, team_id FROM above) a ON a.team_id = g.team_id AND a.org_id = rs.org_id
  ),
  -- Each repo's visibility permissions and granted roles. Repos share a
  -- handful of combinations, so each combination's permissions are worked
  -- out once, not once a repo.
  each AS (
    SELECT rs.id, coalesce(v.perms, '{}') AS vperms, coalesce(gr.role_ids, '{}') AS role_ids
    FROM rs
    LEFT JOIN hagane_visibility_repos_perms(p, rids) v ON v.repo_id = rs.id
    LEFT JOIN (SELECT granted.repo_id, array_agg(DISTINCT granted.role_id ORDER BY granted.role_id) AS role_ids
               FROM granted GROUP BY granted.repo_id) gr ON gr.repo_id = rs.id
  ),
  combo AS (
    SELECT c.vperms, c.role_ids, ARRAY(
      SELECT unnest(c.vperms)
      UNION SELECT rp.permission FROM role_permissions rp WHERE rp.role_id = ANY(c.role_ids)
      ORDER BY 1) AS perms
    FROM (SELECT DISTINCT vperms, role_ids FROM each) c
  )
  SELECT e.id, combo.perms
  FROM each e JOIN combo ON combo.vperms = e.vperms AND combo.role_ids = e.role_ids
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_own_projects_perms(p uuid, pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE pr AS (
    SELECT j.id, j.org_id, j.public, j.base_role, o.personal_principal_id AS person, o.deleted_at IS NULL AS live_org
    FROM projects j JOIN orgs o ON o.id = j.org_id WHERE pids IS NULL OR j.id = ANY(pids)
  ),
  live AS (SELECT id FROM principals WHERE id = p AND deleted_at IS NULL),
  tm AS (SELECT DISTINCT x.team_id, x.org_id FROM team_membership x JOIN live ON live.id = x.principal_id
         WHERE x.org_id IN (SELECT org_id FROM pr)),
  above(team_id, n) AS (
    SELECT team_id, 1 FROM tm
    UNION
    SELECT t.parent_id, above.n + 1 FROM above JOIN teams t ON t.id = above.team_id
    JOIN teams pt ON pt.id = t.parent_id AND pt.deleted_at IS NULL
    WHERE above.n < 16
  ),
  member AS (
    SELECT om.org_id FROM org_members om JOIN live ON live.id = om.principal_id WHERE om.org_id IN (SELECT org_id FROM pr)
    UNION SELECT org_id FROM tm
  ),
  -- Materialized, so hagane_principal_org_perms runs once an org, not once
  -- a project: inlined, a generic plan made it a join filter.
  admins AS MATERIALIZED (
    SELECT o.org_id FROM (SELECT DISTINCT org_id FROM pr WHERE person IS NULL) o CROSS JOIN live
    WHERE 'org.projects.admin' = ANY(hagane_principal_org_perms(live.id, o.org_id))
  ),
  granted AS (
    SELECT pr.id, 'read' AS role FROM pr WHERE pr.public
    UNION SELECT pr.id, 'admin' FROM pr JOIN live ON live.id = pr.person
    UNION SELECT pr.id, 'admin' FROM pr JOIN admins a ON a.org_id = pr.org_id WHERE pr.person IS NULL
    UNION SELECT pr.id, pr.base_role FROM pr JOIN member m ON m.org_id = pr.org_id WHERE pr.person IS NULL AND pr.base_role <> 'none'
    UNION SELECT c.project_id, c.role FROM project_collaborators c JOIN live ON live.id = c.principal_id JOIN pr ON pr.id = c.project_id
    UNION SELECT g.project_id, g.role FROM project_teams g JOIN (SELECT DISTINCT team_id FROM above) a ON a.team_id = g.team_id
      JOIN pr ON pr.id = g.project_id
  ),
  rp AS (SELECT r.name, rp.permission FROM roles r JOIN role_permissions rp ON rp.role_id = r.id
         WHERE r.enterprise_id IS NULL AND r.level = 'project'),
  -- Each project's granted roles; projects share a handful of combinations,
  -- so each combination's permissions are worked out once.
  each AS (
    SELECT pr.id, pr.live_org, coalesce(g.roles, '{}') AS roles
    FROM pr LEFT JOIN (SELECT granted.id, array_agg(DISTINCT granted.role ORDER BY granted.role) AS roles
                       FROM granted GROUP BY granted.id) g ON g.id = pr.id
  ),
  combo AS (
    SELECT c.roles, ARRAY(SELECT DISTINCT rp.permission FROM rp WHERE rp.name = ANY(c.roles) ORDER BY 1) AS perms
    FROM (SELECT DISTINCT roles FROM each) c
  )
  SELECT e.id, CASE WHEN NOT e.live_org THEN '{}'::text[] ELSE combo.perms END
  FROM each e JOIN combo ON combo.roles = e.roles
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_own_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE rs AS (SELECT r.id, r.org_id, o.personal_principal_id IS NOT NULL AS personal
                        FROM repos r JOIN orgs o ON o.id = r.org_id WHERE rids IS NULL OR r.id = ANY(rids)),
  live AS (SELECT id FROM principals WHERE id = p AND deleted_at IS NULL),
  m AS (SELECT om.org_id, om.role_id FROM org_members om JOIN live ON live.id = om.principal_id),
  tm AS (SELECT DISTINCT x.org_id, x.team_id FROM team_membership x JOIN live ON live.id = x.principal_id),
  -- As hagane_own_repo_perms: the tree is at most 8 deep; the bound only
  -- guards the recursion.
  above(org_id, team_id, n) AS (
    SELECT org_id, team_id, 1 FROM tm
    UNION
    SELECT above.org_id, t.parent_id, above.n + 1 FROM above JOIN teams t ON t.id = above.team_id
    JOIN teams pt ON pt.id = t.parent_id AND pt.deleted_at IS NULL
    WHERE above.n < 16
  ),
  granted AS (
    SELECT g.repo_id, g.role_id FROM repo_grants g JOIN rs ON rs.id = g.repo_id
    WHERE g.principal_id = p
      AND (EXISTS (SELECT 1 FROM m WHERE m.org_id = rs.org_id) OR EXISTS (SELECT 1 FROM tm WHERE tm.org_id = rs.org_id)
           OR (rs.personal AND EXISTS (SELECT 1 FROM live)))
    UNION
    SELECT rs.id, o.repo_role_id FROM rs JOIN m ON m.org_id = rs.org_id JOIN roles o ON o.id = m.role_id
    WHERE o.repo_role_id IS NOT NULL
    UNION
    SELECT g.repo_id, g.role_id FROM team_repo_grants g JOIN rs ON rs.id = g.repo_id
    JOIN (SELECT DISTINCT org_id, team_id FROM above) a ON a.team_id = g.team_id AND a.org_id = rs.org_id
  ),
  perm AS (
    SELECT v.repo_id, unnest(v.perms) AS perm FROM hagane_visibility_repos_perms(p, rids) v
    UNION
    SELECT gr.repo_id, rp.permission FROM granted gr JOIN role_permissions rp ON rp.role_id = gr.role_id
  )
  SELECT rs.id, coalesce(array_agg(perm.perm ORDER BY perm.perm) FILTER (WHERE perm.perm IS NOT NULL), '{}')
  FROM rs LEFT JOIN perm ON perm.repo_id = rs.id
  GROUP BY rs.id
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_own_projects_perms(p uuid, pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE pr AS (
    SELECT j.id, j.org_id, j.public, j.base_role, o.personal_principal_id AS person, o.deleted_at IS NULL AS live_org
    FROM projects j JOIN orgs o ON o.id = j.org_id WHERE pids IS NULL OR j.id = ANY(pids)
  ),
  live AS (SELECT id FROM principals WHERE id = p AND deleted_at IS NULL),
  tm AS (SELECT DISTINCT x.team_id, x.org_id FROM team_membership x JOIN live ON live.id = x.principal_id
         WHERE x.org_id IN (SELECT org_id FROM pr)),
  above(team_id, n) AS (
    SELECT team_id, 1 FROM tm
    UNION
    SELECT t.parent_id, above.n + 1 FROM above JOIN teams t ON t.id = above.team_id
    JOIN teams pt ON pt.id = t.parent_id AND pt.deleted_at IS NULL
    WHERE above.n < 16
  ),
  member AS (
    SELECT om.org_id FROM org_members om JOIN live ON live.id = om.principal_id WHERE om.org_id IN (SELECT org_id FROM pr)
    UNION SELECT org_id FROM tm
  ),
  admins AS (
    SELECT o.org_id FROM (SELECT DISTINCT org_id FROM pr WHERE person IS NULL) o CROSS JOIN live
    WHERE 'org.projects.admin' = ANY(hagane_principal_org_perms(live.id, o.org_id))
  ),
  granted AS (
    SELECT pr.id, 'read' AS role FROM pr WHERE pr.public
    UNION SELECT pr.id, 'admin' FROM pr JOIN live ON live.id = pr.person
    UNION SELECT pr.id, 'admin' FROM pr JOIN admins a ON a.org_id = pr.org_id WHERE pr.person IS NULL
    UNION SELECT pr.id, pr.base_role FROM pr JOIN member m ON m.org_id = pr.org_id WHERE pr.person IS NULL AND pr.base_role <> 'none'
    UNION SELECT c.project_id, c.role FROM project_collaborators c JOIN live ON live.id = c.principal_id JOIN pr ON pr.id = c.project_id
    UNION SELECT g.project_id, g.role FROM project_teams g JOIN (SELECT DISTINCT team_id FROM above) a ON a.team_id = g.team_id
      JOIN pr ON pr.id = g.project_id
  ),
  rp AS (SELECT r.name, rp.permission FROM roles r JOIN role_permissions rp ON rp.role_id = r.id
         WHERE r.enterprise_id IS NULL AND r.level = 'project')
  SELECT pr.id, CASE WHEN NOT pr.live_org THEN '{}'::text[] ELSE ARRAY(
    SELECT DISTINCT rp.permission FROM granted g JOIN rp ON rp.name = g.role WHERE g.id = pr.id ORDER BY 1) END
  FROM pr
$$;
-- +goose StatementEnd
