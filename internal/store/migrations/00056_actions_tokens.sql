-- +goose Up
-- Actions A3: job tokens. Each task gets a credential of its enterprise's
-- Actions bot (a bot principal Hagane makes on first use), bound to the
-- task (credentials.task_id): scoped to the run's repo, with the
-- permissions its permissions: asked for as the run's trust allows
-- (workflow_jobs.permissions, from actions.JobPermissions), and good only
-- while the task runs. The task stopping revokes it.
--
-- The bot is granted nothing: a task-bound credential's permissions on
-- its repo are its own, while the task runs; elsewhere it sees what
-- anyone in the enterprise sees.

ALTER TABLE enterprises ADD COLUMN actions_bot uuid REFERENCES principals ON DELETE SET NULL;
ALTER TABLE workflow_jobs ADD COLUMN permissions text[] NOT NULL DEFAULT '{}';
ALTER TABLE credentials ADD COLUMN task_id bigint REFERENCES job_tasks ON DELETE SET NULL;
CREATE UNIQUE INDEX credentials_task ON credentials (task_id) WHERE task_id IS NOT NULL;

-- The enterprise's Actions bot, made the first time it's needed. Its
-- login is actions-<slug>, or with a suffix when that's taken.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_bot(eid uuid) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE e enterprises; bot uuid; login_ text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO e FROM enterprises WHERE id = eid FOR UPDATE;
  IF e.actions_bot IS NOT NULL THEN
    RETURN e.actions_bot;
  END IF;
  login_ := left('actions-' || lower(regexp_replace(e.slug, '[^A-Za-z0-9._-]', '-', 'g')), 90);
  IF EXISTS (SELECT 1 FROM namespaces WHERE name = login_) THEN
    login_ := login_ || '-' || substr(md5(random()::text), 1, 6);
  END IF;
  INSERT INTO principals (id, enterprise_id, login, kind, display_name)
  VALUES (gen_random_uuid(), eid, login_, 'bot', 'Actions') RETURNING id INTO bot;
  UPDATE enterprises SET actions_bot = bot WHERE id = eid;
  RETURN bot;
END $$;

-- Mints the token of runner's running task: secret is its hash.
CREATE FUNCTION hagane_actions_job_token(runner bigint, task bigint, secret bytea, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t job_tasks; j workflow_jobs; cid uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM job_tasks WHERE id = task AND runner_id = runner AND status = 'running';
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such task' USING ERRCODE = 'no_data_found';
  END IF;
  SELECT * INTO j FROM workflow_jobs WHERE id = t.job_id;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, created_at, expires_at, name, run, task_id)
  VALUES (hagane_actions_bot(t.enterprise_id), 'token', secret, j.permissions, ARRAY[t.repo_id], now_at, now_at + interval '24 hours',
          'actions', 'actions:' || j.run_id || '/' || j.id || '/' || t.attempt, task)
  RETURNING id INTO cid;
  RETURN cid;
END $$;

-- A task that stops, its token with it.
CREATE FUNCTION hagane_actions_task_stopped() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE credentials SET revoked_at = coalesce(NEW.stopped_at, now()) WHERE task_id = NEW.id AND revoked_at IS NULL;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER job_tasks_stopped AFTER UPDATE OF status ON job_tasks
  FOR EACH ROW WHEN (OLD.status = 'running' AND NEW.status <> 'running') EXECUTE FUNCTION hagane_actions_task_stopped();

-- 00054's, recording its event itself: a job's status changes on a
-- caller's request too (removing a runner cancels its jobs), where
-- hagane_push_event, the workers', is refused.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_event(rid uuid, typ text, perm_ text, payload_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
  SELECT r.enterprise_id, typ, r.org_id, r.id, perm_, NULL, 'hagane', 'bot', NULL, '', payload_, now_at FROM repos r WHERE r.id = rid
$$;

CREATE OR REPLACE FUNCTION hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; w workflow_runs; t job_tasks; secs int := 0; took text; st text; d text; ctx text; last record;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  SELECT * INTO w FROM workflow_runs WHERE id = j.run_id;
  IF w.event = 'schedule' OR w.sha !~ '^[0-9a-f]{40}([0-9a-f]{24})?$' THEN
    RETURN;
  END IF;
  SELECT * INTO t FROM job_tasks WHERE job_id = job ORDER BY attempt DESC LIMIT 1;
  IF t.id IS NOT NULL THEN
    secs := greatest(0, extract(epoch FROM coalesce(t.stopped_at, now_at) - t.started_at)::int);
  END IF;
  took := CASE WHEN secs >= 60 THEN (secs / 60) || 'm' || (secs % 60) || 's' ELSE secs || 's' END;
  SELECT x.s, x.d INTO st, d FROM (VALUES
    ('blocked', 'pending', 'Waiting for its needs'), ('queued', 'pending', 'Waiting to run'), ('running', 'pending', 'Running'),
    ('success', 'success', 'Successful in ' || took), ('failure', 'failure', 'Failing after ' || took),
    ('cancelled', 'error', 'Cancelled after ' || took), ('skipped', 'success', 'Skipped')) AS x(k, s, d)
  WHERE x.k = j.status;
  ctx := left(coalesce(nullif(w.name, ''), w.workflow) || ' / ' || j.name || ' (' || w.event || ')', 255);
  SELECT c.state, c.description INTO last FROM commit_statuses c
  WHERE c.repo_id = w.repo_id AND c.sha = w.sha AND c.context = ctx ORDER BY c.seq DESC LIMIT 1;
  IF FOUND AND last.state = st AND last.description = d THEN
    RETURN;
  END IF;
  INSERT INTO commit_statuses (repo_id, sha, context, state, description, created_at)
  VALUES (w.repo_id, w.sha, ctx, st, d, now_at);
  IF st = 'success' THEN
    PERFORM hagane_auto_merge_nudge(w.repo_id, w.sha, now_at);
  END IF;
  PERFORM hagane_actions_event(w.repo_id, 'status.created', 'repo.contents.read',
    jsonb_build_object('sha', w.sha, 'status', jsonb_build_object('context', ctx, 'state', st, 'description', d,
      'target_url', '', 'created_at', now_at)), now_at);
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_event(uuid, text, text, jsonb, timestamptz) FROM PUBLIC;

-- 00029's, with task-bound credentials.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[];
  cred credentials;
BEGIN
  IF c IS NULL THEN
    RETURN hagane_principal_repo_perms(p, rid);
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL THEN
    perms := coalesce(hagane_visibility_repo_perms(p, rid), '{}');
    IF rid = ANY(cred.repo_ids) AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running') THEN
      perms := ARRAY(SELECT DISTINCT unnest(perms || cred.permissions) ORDER BY 1);
    END IF;
    RETURN perms;
  END IF;
  perms := hagane_principal_repo_perms(p, rid);
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM repos WHERE id = rid)) THEN
    perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, timestamptz);
-- 00054's, with the job's token permissions.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
                                       needs_ text[], if_ text, perms text[], now_at timestamptz)
RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; jid bigint; ready boolean := cardinality(needs_) = 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM workflow_runs WHERE id = run;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such run' USING ERRCODE = 'no_data_found';
  END IF;
  IF w.trust = 'agent' AND class_ <> 'agent' THEN
    RAISE EXCEPTION 'an agent run''s jobs run on agent runners' USING ERRCODE = 'check_violation';
  END IF;
  IF w.trust <> 'trusted' AND EXISTS (SELECT 1 FROM unnest(perms) x WHERE x NOT LIKE '%.read') THEN
    RAISE EXCEPTION 'only a trusted run''s jobs may write' USING ERRCODE = 'check_violation';
  END IF;
  INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, needs, if_expr, permissions,
                             status, created_at, queued_at)
  VALUES (run, w.enterprise_id, w.repo_id, key_, name_, payload_, runs_on_, class_, needs_, left(if_, 4096), perms,
          CASE WHEN ready THEN 'queued' ELSE 'blocked' END, now_at, CASE WHEN ready THEN now_at END)
  RETURNING id INTO jid;
  PERFORM hagane_actions_status(jid, now_at);
  IF ready THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN jid;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_bot(uuid), hagane_actions_job_token(bigint, bigint, bytea, timestamptz),
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_job_token(bigint, bigint, bytea, timestamptz),
  hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, text[], timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
                                       needs_ text[], if_ text, now_at timestamptz)
RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; jid bigint; ready boolean := cardinality(needs_) = 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM workflow_runs WHERE id = run;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such run' USING ERRCODE = 'no_data_found';
  END IF;
  IF w.trust = 'agent' AND class_ <> 'agent' THEN
    RAISE EXCEPTION 'an agent run''s jobs run on agent runners' USING ERRCODE = 'check_violation';
  END IF;
  INSERT INTO workflow_jobs (run_id, enterprise_id, repo_id, job_key, name, payload, runs_on, class, needs, if_expr, status, created_at, queued_at)
  VALUES (run, w.enterprise_id, w.repo_id, key_, name_, payload_, runs_on_, class_, needs_, left(if_, 4096),
          CASE WHEN ready THEN 'queued' ELSE 'blocked' END, now_at, CASE WHEN ready THEN now_at END)
  RETURNING id INTO jid;
  PERFORM hagane_actions_status(jid, now_at);
  IF ready THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN jid;
END $$;

CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[] := hagane_principal_repo_perms(p, rid);
  cred credentials;
BEGIN
  IF c IS NULL THEN
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM repos WHERE id = rid)) THEN
    perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_add_job(bigint, text, text, bytea, text[], text, text[], text, timestamptz) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; w workflow_runs; t job_tasks; secs int := 0; took text; st text; d text; ctx text; last record;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  SELECT * INTO w FROM workflow_runs WHERE id = j.run_id;
  IF w.event = 'schedule' OR w.sha !~ '^[0-9a-f]{40}([0-9a-f]{24})?$' THEN
    RETURN;
  END IF;
  SELECT * INTO t FROM job_tasks WHERE job_id = job ORDER BY attempt DESC LIMIT 1;
  IF t.id IS NOT NULL THEN
    secs := greatest(0, extract(epoch FROM coalesce(t.stopped_at, now_at) - t.started_at)::int);
  END IF;
  took := CASE WHEN secs >= 60 THEN (secs / 60) || 'm' || (secs % 60) || 's' ELSE secs || 's' END;
  SELECT x.s, x.d INTO st, d FROM (VALUES
    ('blocked', 'pending', 'Waiting for its needs'), ('queued', 'pending', 'Waiting to run'), ('running', 'pending', 'Running'),
    ('success', 'success', 'Successful in ' || took), ('failure', 'failure', 'Failing after ' || took),
    ('cancelled', 'error', 'Cancelled after ' || took), ('skipped', 'success', 'Skipped')) AS x(k, s, d)
  WHERE x.k = j.status;
  ctx := left(coalesce(nullif(w.name, ''), w.workflow) || ' / ' || j.name || ' (' || w.event || ')', 255);
  SELECT c.state, c.description INTO last FROM commit_statuses c
  WHERE c.repo_id = w.repo_id AND c.sha = w.sha AND c.context = ctx ORDER BY c.seq DESC LIMIT 1;
  IF FOUND AND last.state = st AND last.description = d THEN
    RETURN;
  END IF;
  INSERT INTO commit_statuses (repo_id, sha, context, state, description, created_at)
  VALUES (w.repo_id, w.sha, ctx, st, d, now_at);
  IF st = 'success' THEN
    PERFORM hagane_auto_merge_nudge(w.repo_id, w.sha, now_at);
  END IF;
  PERFORM hagane_push_event(w.repo_id, 'status.created', 'repo.contents.read', NULL,
    jsonb_build_object('sha', w.sha, 'status', jsonb_build_object('context', ctx, 'state', st, 'description', d,
      'target_url', '', 'created_at', now_at)), now_at);
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_actions_event(uuid, text, text, jsonb, timestamptz);
DROP TRIGGER job_tasks_stopped ON job_tasks;
DROP FUNCTION hagane_actions_task_stopped();
DROP FUNCTION hagane_actions_job_token(bigint, bigint, bytea, timestamptz);
DROP FUNCTION hagane_actions_bot(uuid);
DROP INDEX credentials_task;
ALTER TABLE credentials DROP COLUMN task_id;
ALTER TABLE workflow_jobs DROP COLUMN permissions;
ALTER TABLE enterprises DROP COLUMN actions_bot;
