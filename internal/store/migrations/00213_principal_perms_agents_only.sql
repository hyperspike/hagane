-- +goose Up
-- hagane_principal_repos_perms and hagane_principal_projects_perms
-- intersect an agent's permissions with those of the person it acts for.
-- They worked those out for every caller, though, and threw them away for
-- anyone but an agent: the kind test was a join filter, applied after the
-- second hagane_own_repos_perms had run (over every repo, as no one). Every
-- request that lists what its caller can read (search, the activity feed,
-- reference links, project items: hagane_request_repos_perms) paid for it
-- twice. Now the second pass runs only for an agent. Same answers.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_principal_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pr AS (SELECT kind, on_behalf_of FROM principals WHERE id = p),
  own AS (SELECT * FROM hagane_own_repos_perms(p, rids)),
  human AS (SELECT h.* FROM pr CROSS JOIN LATERAL hagane_own_repos_perms(pr.on_behalf_of, rids) h
            WHERE pr.kind = 'agent'),
  held AS (
    SELECT own.repo_id,
           CASE WHEN (SELECT kind FROM pr) = 'agent' THEN hagane_intersect(own.perms, coalesce(human.perms, '{}'))
                ELSE own.perms END AS perms
    FROM own LEFT JOIN human ON human.repo_id = own.repo_id
  )
  SELECT held.repo_id, CASE WHEN r.importing THEN hagane_importing_perms(p, r.id, held.perms) ELSE held.perms END
  FROM held JOIN repos r ON r.id = held.repo_id
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_principal_projects_perms(p uuid, pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pr AS (SELECT kind, on_behalf_of FROM principals WHERE id = p),
  own AS (SELECT * FROM hagane_own_projects_perms(p, pids)),
  human AS (SELECT h.* FROM pr CROSS JOIN LATERAL hagane_own_projects_perms(pr.on_behalf_of, pids) h WHERE pr.kind = 'agent')
  SELECT own.project_id, CASE WHEN (SELECT kind FROM pr) = 'agent' THEN hagane_intersect(own.perms, coalesce(human.perms, '{}'))
    ELSE own.perms END
  FROM own LEFT JOIN human ON human.project_id = own.project_id
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_principal_repos_perms(p uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pr AS (SELECT kind, on_behalf_of FROM principals WHERE id = p),
  own AS (SELECT * FROM hagane_own_repos_perms(p, rids)),
  human AS (SELECT * FROM hagane_own_repos_perms((SELECT on_behalf_of FROM pr), rids)
            WHERE (SELECT kind FROM pr) = 'agent'),
  held AS (
    SELECT own.repo_id,
           CASE WHEN (SELECT kind FROM pr) = 'agent' THEN hagane_intersect(own.perms, coalesce(human.perms, '{}'))
                ELSE own.perms END AS perms
    FROM own LEFT JOIN human ON human.repo_id = own.repo_id
  )
  SELECT held.repo_id, CASE WHEN r.importing THEN hagane_importing_perms(p, r.id, held.perms) ELSE held.perms END
  FROM held JOIN repos r ON r.id = held.repo_id
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_principal_projects_perms(p uuid, pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pr AS (SELECT kind, on_behalf_of FROM principals WHERE id = p),
  own AS (SELECT * FROM hagane_own_projects_perms(p, pids)),
  human AS (SELECT * FROM hagane_own_projects_perms((SELECT on_behalf_of FROM pr), pids) WHERE (SELECT kind FROM pr) = 'agent')
  SELECT own.project_id, CASE WHEN (SELECT kind FROM pr) = 'agent' THEN hagane_intersect(own.perms, coalesce(human.perms, '{}'))
    ELSE own.perms END
  FROM own LEFT JOIN human ON human.project_id = own.project_id
$$;
-- +goose StatementEnd
