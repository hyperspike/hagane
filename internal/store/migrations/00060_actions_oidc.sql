-- +goose Up
-- S4 A6: OIDC for Actions (docs/design/s4-actions.md §5.3). The Actions
-- issuer (<url>/api/actions) signs RS256 with keys of its own: Transit's
-- rsa-2048 key, or signing_keys with purpose 'actions' in development.
-- A job gets a token when its permissions: grant id-token: write and its
-- run may hold writes (trusted, default); hagane_actions_add_job refuses
-- it otherwise, and each token issued is audited.

ALTER TABLE signing_keys ADD COLUMN purpose text NOT NULL DEFAULT 'hagane' CHECK (purpose IN ('hagane', 'actions'));
ALTER TABLE workflow_jobs ADD COLUMN id_token boolean NOT NULL DEFAULT false;
GRANT SELECT (id_token) ON workflow_jobs TO hagane_app;

DROP FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], timestamptz);
-- 00059's, with id_token.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
                                       needs_ text[], if_ text, perms text[], id_token_ boolean, now_at timestamptz)
RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; jid bigint; ready boolean;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM workflow_runs WHERE id = run;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such run' USING ERRCODE = 'no_data_found';
  END IF;
  IF w.trust = 'agent' AND class_ <> 'agent' THEN
    RAISE EXCEPTION 'an agent run''s jobs run on agent runners' USING ERRCODE = 'check_violation';
  END IF;
  IF w.trust NOT IN ('trusted', 'default') AND EXISTS (SELECT 1 FROM unnest(perms) x WHERE x NOT LIKE '%.read') THEN
    RAISE EXCEPTION 'only a trusted run''s jobs may write' USING ERRCODE = 'check_violation';
  END IF;
  IF id_token_ AND w.trust NOT IN ('trusted', 'default') THEN
    RAISE EXCEPTION 'only a trusted run''s jobs get OIDC tokens' USING ERRCODE = 'check_violation';
  END IF;
  ready := cardinality(needs_) = 0 AND w.status <> 'waiting';
  INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, needs, if_expr, permissions,
                             id_token, status, created_at, queued_at)
  VALUES (run, w.enterprise_id, w.repo_id, key_, name_, payload_, runs_on_, class_, needs_, left(if_, 4096), perms, id_token_,
          CASE WHEN w.status = 'waiting' THEN 'waiting' WHEN ready THEN 'queued' ELSE 'blocked' END, now_at,
          CASE WHEN ready THEN now_at END)
  RETURNING id INTO jid;
  PERFORM hagane_actions_status(jid, now_at);
  IF ready THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN jid;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], boolean, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], boolean, timestamptz) TO hagane_app;

-- Says runner's running task may ask for OIDC tokens.
CREATE FUNCTION hagane_task_id_token(runner bigint, task bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT j.id_token AND w.trust IN ('trusted', 'default')
    FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id JOIN workflow_runs w ON w.id = j.run_id
    WHERE t.id = task AND t.runner_id = runner AND t.status = 'running'), false)
$$;

-- A job token's OIDC claims, for run (the URL's), when its task is
-- running and may have one; nothing otherwise. Audits the token's issue,
-- as the run's bot with the job token.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_oidc(secret bytea, run bigint, audience text, now_at timestamptz)
RETURNS TABLE (sub text, repository text, repository_owner text, repository_id uuid, repository_owner_id uuid,
               repository_visibility text, run_id bigint, run_number bigint, run_attempt int, workflow text, workflow_path text,
               event_name text, ref text, sha text, source_sha text, actor text, actor_id uuid, job text, trust text,
               default_branch text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c credentials; t job_tasks; j workflow_jobs; w workflow_runs; r repos; o orgs; a principals; b principals; s text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO c FROM credentials x WHERE x.secret_hash = secret AND x.task_id IS NOT NULL AND x.revoked_at IS NULL
    AND x.expires_at > now_at;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO t FROM job_tasks x WHERE x.id = c.task_id AND x.status = 'running';
  SELECT * INTO j FROM workflow_jobs x WHERE x.id = t.job_id;
  SELECT * INTO w FROM workflow_runs x WHERE x.id = j.run_id;
  IF t.id IS NULL OR NOT j.id_token OR w.trust NOT IN ('trusted', 'default') OR w.id <> run THEN
    RETURN;
  END IF;
  SELECT * INTO r FROM repos x WHERE x.id = w.repo_id AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO o FROM orgs x WHERE x.id = r.org_id;
  SELECT * INTO a FROM principals x WHERE x.id = w.actor_id;
  SELECT * INTO b FROM principals x WHERE x.id = c.principal_id;
  s := 'repo:' || o.login || '/' || r.name || ':' ||
    CASE WHEN w.event IN ('pull_request', 'pull_request_target') THEN 'pull_request' ELSE 'ref:' || w.ref END;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
  VALUES (r.enterprise_id, r.org_id, now_at, 'actions.oidc.issued', 'IDToken', b.id, b.login, b.kind, c.id, 'task:' || t.id,
    jsonb_build_object('audience', audience, 'sub', s, 'run_id', w.id, 'job', j.job_key, 'job_id', j.id, 'attempt', t.attempt));
  RETURN QUERY SELECT s, o.login || '/' || r.name, o.login, r.id, o.id, r.visibility, w.id, w.number, w.attempt, coalesce(nullif(w.name, ''), w.workflow),
    w.workflow, w.event, w.ref, w.sha, w.source_sha, coalesce(a.login, ''), a.id, j.job_key, w.trust, r.default_branch;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_task_id_token(bigint, bigint), hagane_actions_oidc(bytea, bigint, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_task_id_token(bigint, bigint), hagane_actions_oidc(bytea, bigint, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_oidc(bytea, bigint, text, timestamptz);
DROP FUNCTION hagane_task_id_token(bigint, bigint);
DROP FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], boolean, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
                                       needs_ text[], if_ text, perms text[], now_at timestamptz)
RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; jid bigint; ready boolean;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM workflow_runs WHERE id = run;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such run' USING ERRCODE = 'no_data_found';
  END IF;
  IF w.trust = 'agent' AND class_ <> 'agent' THEN
    RAISE EXCEPTION 'an agent run''s jobs run on agent runners' USING ERRCODE = 'check_violation';
  END IF;
  IF w.trust NOT IN ('trusted', 'default') AND EXISTS (SELECT 1 FROM unnest(perms) x WHERE x NOT LIKE '%.read') THEN
    RAISE EXCEPTION 'only a trusted run''s jobs may write' USING ERRCODE = 'check_violation';
  END IF;
  ready := cardinality(needs_) = 0 AND w.status <> 'waiting';
  INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, needs, if_expr, permissions,
                             status, created_at, queued_at)
  VALUES (run, w.enterprise_id, w.repo_id, key_, name_, payload_, runs_on_, class_, needs_, left(if_, 4096), perms,
          CASE WHEN w.status = 'waiting' THEN 'waiting' WHEN ready THEN 'queued' ELSE 'blocked' END, now_at,
          CASE WHEN ready THEN now_at END)
  RETURNING id INTO jid;
  PERFORM hagane_actions_status(jid, now_at);
  IF ready THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN jid;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], timestamptz) TO hagane_app;
REVOKE SELECT (id_token) ON workflow_jobs FROM hagane_app;
ALTER TABLE workflow_jobs DROP COLUMN id_token;
DELETE FROM signing_keys WHERE purpose <> 'hagane';
ALTER TABLE signing_keys DROP COLUMN purpose;
