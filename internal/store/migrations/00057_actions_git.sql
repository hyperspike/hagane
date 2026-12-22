-- +goose Up
-- Actions A3: git with a job's token. Hagane serves git over HTTPS by
-- proxying to gitdb; a job token presented there is exchanged, request by
-- request, for a short git token of the Actions bot, scoped to the task's
-- repo (and to reads unless the job may push). The job never holds a token
-- gitdb accepts, so its git access ends with its task.
--
-- gitdb asks Hagane about the bot like anyone: on a repo it may do what
-- the tasks running there may (the union; each git token's scope caps its
-- own request), and nothing once none runs. A task starting or stopping
-- tells gitdb at once (hagane_authz).

-- What git may do with a job token (by its hash): its live task's bot,
-- repo and permissions; no row for any other credential.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_git(secret bytea, now_at timestamptz)
RETURNS TABLE (bot uuid, bot_login text, bot_gitdb bigint, bot_issuer text, repo_id uuid, repo_gitdb bigint, repo_path text,
               perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id, p.login, coalesce(p.gitdb_id, 0), coalesce(p.gitdb_issuer, ''), r.id, coalesce(r.gitdb_id, 0),
    o.login || '/' || r.name, c.permissions
  FROM credentials c
  JOIN job_tasks t ON t.id = c.task_id AND t.status = 'running'
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  JOIN repos r ON r.id = t.repo_id AND r.deleted_at IS NULL
  JOIN orgs o ON o.id = r.org_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND c.expires_at > now_at
$$;

-- Records the Actions bot's gitdb user, and its link to Hagane's issuer.
CREATE FUNCTION hagane_actions_bot_gitdb(bot uuid, gid bigint, issuer text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE principals SET gitdb_id = coalesce(gitdb_id, nullif(gid, 0)), gitdb_issuer = coalesce(nullif(issuer, ''), gitdb_issuer)
  WHERE id = bot AND id IN (SELECT actions_bot FROM enterprises)
$$;

-- 00029's, with the Actions bot: what its running tasks on the repo may.
CREATE OR REPLACE FUNCTION hagane_gitdb_check(gp bigint, grid bigint,
  OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p uuid;
  rid uuid;
  oid uuid;
BEGIN
  known := gp = 0;
  IF gp <> 0 THEN
    SELECT pr.id, pr.kind INTO p, kind FROM principals pr WHERE pr.gitdb_id = gp AND pr.deleted_at IS NULL;
    known := FOUND;
  END IF;
  SELECT r.id, r.default_branch, r.org_id INTO rid, default_branch, oid FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF known AND rid IS NOT NULL AND EXISTS (SELECT 1 FROM enterprises e WHERE e.actions_bot = p) THEN
    perms := ARRAY(SELECT DISTINCT x FROM credentials c JOIN job_tasks t ON t.id = c.task_id AND t.status = 'running',
                     unnest(c.permissions) x
                   WHERE c.principal_id = p AND c.revoked_at IS NULL AND rid = ANY(c.repo_ids) ORDER BY 1);
    RETURN;
  END IF;
  IF known AND rid IS NOT NULL THEN
    perms := coalesce(hagane_principal_repo_perms(p, rid), '{}');
    IF NOT hagane_sso_satisfied(p, NULL, oid) THEN
      perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
    END IF;
  END IF;
END $$;

-- A task starting or stopping changes what its bot may do in gitdb.
CREATE FUNCTION hagane_actions_task_authz() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE gid bigint;
BEGIN
  SELECT p.gitdb_id INTO gid FROM enterprises e JOIN principals p ON p.id = e.actions_bot WHERE e.id = NEW.enterprise_id;
  IF gid IS NOT NULL THEN
    PERFORM pg_notify('hagane_authz', json_build_object('principals', ARRAY[gid], 'repos', '{}'::bigint[])::text);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER job_tasks_authz AFTER INSERT OR UPDATE OF status ON job_tasks
  FOR EACH ROW EXECUTE FUNCTION hagane_actions_task_authz();

REVOKE ALL ON FUNCTION hagane_actions_git(bytea, timestamptz), hagane_actions_bot_gitdb(uuid, bigint, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_git(bytea, timestamptz), hagane_actions_bot_gitdb(uuid, bigint, text) TO hagane_app;

-- +goose Down
DROP TRIGGER job_tasks_authz ON job_tasks;
DROP FUNCTION hagane_actions_task_authz();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_gitdb_check(gp bigint, grid bigint,
  OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p uuid;
  rid uuid;
  oid uuid;
BEGIN
  known := gp = 0;
  IF gp <> 0 THEN
    SELECT pr.id, pr.kind INTO p, kind FROM principals pr WHERE pr.gitdb_id = gp AND pr.deleted_at IS NULL;
    known := FOUND;
  END IF;
  SELECT r.id, r.default_branch, r.org_id INTO rid, default_branch, oid FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF known AND rid IS NOT NULL THEN
    perms := coalesce(hagane_principal_repo_perms(p, rid), '{}');
    IF NOT hagane_sso_satisfied(p, NULL, oid) THEN
      perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
    END IF;
  END IF;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_actions_bot_gitdb(uuid, bigint, text);
DROP FUNCTION hagane_actions_git(bytea, timestamptz);
