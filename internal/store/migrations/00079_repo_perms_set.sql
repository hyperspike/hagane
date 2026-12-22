-- +goose Up
-- The permission function for many repos at once. hagane_effective_repo_perms
-- answers for one repo in about 150µs, so a read over every repo a request
-- can see (search, docs/design/search.md §5) paid it per repo. These give
-- the same answer for a set of repos (rids; NULL is every repo) in one
-- pass: each is the set form of the function of the same name without the
-- s, and TestRepoPermsSet checks they agree on every repo for every kind
-- of caller. A change to one must be made to the other.

-- What visibility gives p on each repo: built-in repo/read when the repo
-- is public, limited (signed in) or internal (same enterprise).
-- +goose StatementBegin
CREATE FUNCTION hagane_visibility_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH live AS (SELECT id, enterprise_id FROM principals WHERE id = p AND deleted_at IS NULL),
  readp AS (SELECT hagane_role_perms(array_agg(id)) AS perms FROM roles
            WHERE enterprise_id IS NULL AND level = 'repo' AND name = 'read')
  SELECT r.id,
         CASE WHEN r.visibility = 'public'
                OR (r.visibility = 'limited' AND live.id IS NOT NULL)
                OR (r.visibility = 'internal' AND live.enterprise_id = r.enterprise_id)
              THEN (SELECT readp.perms FROM readp) ELSE '{}'::text[] END
  FROM repos r LEFT JOIN live ON true
  WHERE rids IS NULL OR r.id = ANY(rids)
$$;
-- +goose StatementEnd

-- p's own permissions on each repo: visibility, repo grants (while an
-- org member or in one of the org's teams, or, on a personal repo, while
-- p is live: 00078), the repo role p's org role carries, and the grants
-- of p's teams and every team above them.
-- +goose StatementBegin
CREATE FUNCTION hagane_own_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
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

-- What p holds on each repo: its own permissions, and for an agent the
-- intersection with its human's.
-- +goose StatementBegin
CREATE FUNCTION hagane_principal_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pr AS (SELECT kind, on_behalf_of FROM principals WHERE id = p),
  own AS (SELECT * FROM hagane_own_repos_perms(p, rids)),
  human AS (SELECT * FROM hagane_own_repos_perms((SELECT on_behalf_of FROM pr), rids)
            WHERE (SELECT kind FROM pr) = 'agent')
  SELECT own.repo_id,
         CASE WHEN (SELECT kind FROM pr) = 'agent' THEN hagane_intersect(own.perms, coalesce(human.perms, '{}'))
              ELSE own.perms END
  FROM own LEFT JOIN human ON human.repo_id = own.repo_id
$$;
-- +goose StatementEnd

-- What a request (p with credential c) may do on each repo, as
-- hagane_effective_repo_perms says for one.
-- +goose StatementBegin
CREATE FUNCTION hagane_effective_repos_perms(p uuid, c uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  cred credentials;
  running boolean;
BEGIN
  IF c IS NULL THEN
    RETURN QUERY SELECT x.repo_id, x.perms FROM hagane_principal_repos_perms(p, rids) x;
    RETURN;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN QUERY SELECT r.id, '{}'::text[] FROM repos r WHERE rids IS NULL OR r.id = ANY(rids);
    RETURN;
  END IF;
  IF cred.task_id IS NOT NULL THEN
    running := EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running');
    RETURN QUERY SELECT v.repo_id,
      CASE WHEN v.repo_id = ANY(cred.repo_ids) AND running
           THEN ARRAY(SELECT DISTINCT unnest(v.perms || cred.permissions) ORDER BY 1) ELSE v.perms END
      FROM hagane_visibility_repos_perms(p, rids) v;
    RETURN;
  END IF;
  RETURN QUERY
  WITH pp AS (SELECT * FROM hagane_principal_repos_perms(p, rids)),
  vis AS (SELECT * FROM hagane_visibility_repos_perms(p, rids)),
  rs AS (SELECT r.id, r.org_id FROM repos r WHERE rids IS NULL OR r.id = ANY(rids)),
  sso AS (SELECT o.org_id, hagane_sso_satisfied(p, c, o.org_id) AS ok FROM (SELECT DISTINCT org_id FROM rs) o),
  narrowed AS (
    SELECT pp.repo_id,
           CASE WHEN cred.repo_ids IS NOT NULL AND NOT pp.repo_id = ANY(cred.repo_ids) THEN vis.perms ELSE pp.perms END AS perms,
           vis.perms AS vperms, rs.org_id
    FROM pp JOIN vis ON vis.repo_id = pp.repo_id JOIN rs ON rs.id = pp.repo_id
  ),
  sso_capped AS (
    SELECT n.repo_id, CASE WHEN s.ok IS FALSE THEN hagane_intersect(n.perms, n.vperms) ELSE n.perms END AS perms
    FROM narrowed n LEFT JOIN sso s ON s.org_id = n.org_id
  )
  SELECT s.repo_id, CASE WHEN cred.permissions IS NOT NULL THEN hagane_intersect(s.perms, cred.permissions) ELSE s.perms END
  FROM sso_capped s;
END $$;
-- +goose StatementEnd

-- What the request may do on each repo it may do anything on:
-- hagane_request_repo_perms, for many. Only those repos: the others'
-- rows would name every repo of every enterprise, which RLS keeps from
-- hagane_app (hagane_request_repo_perms answers only for an id the
-- caller already has).
-- +goose StatementBegin
CREATE FUNCTION hagane_request_repos_perms(rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT x.repo_id, x.perms FROM hagane_effective_repos_perms(hagane_current_principal(), hagane_current_credential(), rids) x
  WHERE cardinality(x.perms) > 0
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_visibility_repos_perms(uuid, uuid[]), hagane_own_repos_perms(uuid, uuid[]),
  hagane_principal_repos_perms(uuid, uuid[]), hagane_effective_repos_perms(uuid, uuid, uuid[]),
  hagane_request_repos_perms(uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_repos_perms(uuid[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_request_repos_perms(uuid[]);
DROP FUNCTION hagane_effective_repos_perms(uuid, uuid, uuid[]);
DROP FUNCTION hagane_principal_repos_perms(uuid, uuid[]);
DROP FUNCTION hagane_own_repos_perms(uuid, uuid[]);
DROP FUNCTION hagane_visibility_repos_perms(uuid, uuid[]);
