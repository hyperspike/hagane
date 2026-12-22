-- +goose Up
-- S4 A5: the trust table (docs/design/s4-actions.md §4). A fork pull
-- request's run from someone the repo doesn't trust waits for approval:
-- its run and jobs are 'waiting', which nothing releases but approval
-- (hagane_actions_release only moves 'blocked' jobs). Approving "always"
-- trusts its poster in the repo (actions_trust), for their later fork
-- pull requests. pull_request_target's runs ('default') may write.

ALTER TABLE workflow_runs DROP CONSTRAINT workflow_runs_status_check,
  ADD CONSTRAINT workflow_runs_status_check
    CHECK (status IN ('waiting', 'queued', 'running', 'success', 'failure', 'cancelled', 'skipped')),
  ADD COLUMN approval text NOT NULL DEFAULT '' CHECK (approval IN ('', 'approved', 'denied')),
  ADD COLUMN approval_by uuid REFERENCES principals(id) ON DELETE SET NULL,
  ADD COLUMN approval_at timestamptz;
ALTER TABLE workflow_jobs DROP CONSTRAINT workflow_jobs_status_check,
  ADD CONSTRAINT workflow_jobs_status_check
    CHECK (status IN ('waiting', 'blocked', 'queued', 'running', 'success', 'failure', 'cancelled', 'skipped'));
GRANT SELECT (approval, approval_by, approval_at) ON workflow_runs TO hagane_app;

-- Whom a repo trusts with fork pull requests' runs (run without approval,
-- from the head commit, still with no secrets and a read token).
CREATE TABLE actions_trust (
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  granted_by   uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at   timestamptz NOT NULL,
  PRIMARY KEY (repo_id, principal_id)
);
ALTER TABLE actions_trust ENABLE ROW LEVEL SECURITY;
CREATE POLICY actions_trust_read ON actions_trust FOR SELECT TO hagane_app
  USING ('repo.actions.approve' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT ON actions_trust TO hagane_app;

-- What the trigger worker asks of an event in repo rid: may its actor
-- write there, does the repo trust them with fork runs, and is pull
-- request number_ (0 for none) from a fork? Read from the pull request,
-- not the event's payload.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_actor(rid uuid, actor uuid, number_ bigint)
RETURNS TABLE (writes boolean, trusted boolean, fork boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT coalesce('repo.branches.write' = ANY(hagane_principal_repo_perms(actor, rid)), false),
    EXISTS (SELECT 1 FROM actions_trust t WHERE t.repo_id = rid AND t.principal_id = actor),
    coalesce((SELECT p.cross_repo FROM pulls p JOIN issues i ON i.id = p.issue_id WHERE i.repo_id = rid AND i.number = number_), false);
END $$;
-- +goose StatementEnd

-- 00054's, with an untrusted run made waiting.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_create_run(rid uuid, workflow_ text, name_ text, event_ text, ref_ text, sha_ text,
                                          source text, actor uuid, trust_ text, key_ text, error_ text, now_at timestamptz)
RETURNS TABLE (id bigint, number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT r.enterprise_id INTO eid FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL FOR UPDATE;
  IF eid IS NULL THEN
    RAISE EXCEPTION 'no such repo' USING ERRCODE = 'no_data_found';
  END IF;
  IF key_ <> '' AND EXISTS (SELECT 1 FROM workflow_runs w WHERE w.repo_id = rid AND w.trigger_key = key_) THEN
    RETURN;
  END IF;
  SELECT coalesce(max(w.number), 0) + 1 INTO n FROM workflow_runs w WHERE w.repo_id = rid;
  RETURN QUERY INSERT INTO workflow_runs (enterprise_id, repo_id, number, workflow, name, event, ref, sha, source_sha, actor_id, trust,
                                          trigger_key, error, status, created_at, finished_at)
  VALUES (eid, rid, n, workflow_, name_, event_, ref_, sha_, source, actor, trust_, key_, left(error_, 4096),
          CASE WHEN error_ <> '' THEN 'failure' WHEN trust_ = 'untrusted' THEN 'waiting' ELSE 'queued' END, now_at,
          CASE WHEN error_ <> '' THEN now_at END)
  RETURNING workflow_runs.id, workflow_runs.number;
END $$;
-- +goose StatementEnd

-- 00056's: a waiting run's jobs wait too, and pull_request_target's
-- ('default') may write as asked.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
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

-- 00056's, with waiting jobs, and denied ones.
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
    ('waiting', 'pending', 'Waiting for approval to run'), ('blocked', 'pending', 'Waiting for its needs'), ('queued', 'pending', 'Waiting to run'), ('running', 'pending', 'Running'),
    ('success', 'success', 'Successful in ' || took), ('failure', 'failure', 'Failing after ' || took),
    ('cancelled', 'error', 'Cancelled after ' || took), ('skipped', 'success', 'Skipped')) AS x(k, s, d)
  WHERE x.k = j.status;
  IF w.approval = 'denied' AND j.status = 'cancelled' THEN
    d := 'Not approved to run';
  END IF;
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

-- 00058's, with waiting runs: cancelling one cancels its jobs.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_cancel(rid uuid, number_ bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs;
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status NOT IN ('waiting', 'queued', 'running') THEN
    RETURN 'finished';
  END IF;
  FOR j IN UPDATE workflow_jobs SET status = 'cancelled' WHERE run_id = w.id AND status IN ('waiting', 'blocked', 'queued', 'running')
           RETURNING * LOOP
    UPDATE job_tasks SET status = 'cancelled', stopped_at = now_at, updated_at = now_at WHERE job_id = j.id AND status = 'running';
    PERFORM hagane_actions_status(j.id, now_at);
  END LOOP;
  PERFORM hagane_actions_release(w.id, now_at);
  UPDATE workflow_runs SET status = 'cancelled', finished_at = now_at WHERE id = w.id AND status = 'waiting';
  RETURN 'cancelled';
END $$;
-- +goose StatementEnd

-- 00058's: a waiting run is still running; an untrusted run not approved
-- waits again.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_rerun(rid uuid, number_ bigint, failed_only boolean, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs; keys text[]; queued boolean := false; waits boolean;
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status IN ('waiting', 'queued', 'running') THEN
    RETURN 'running';
  END IF;
  IF failed_only THEN
    WITH RECURSIVE again(k) AS (
      SELECT job_key FROM workflow_jobs WHERE run_id = w.id AND status IN ('failure', 'cancelled')
      UNION
      SELECT n.job_key FROM workflow_jobs n, again WHERE n.run_id = w.id AND again.k = ANY(n.needs))
    SELECT array_agg(DISTINCT k) INTO keys FROM again;
  ELSE
    SELECT array_agg(DISTINCT job_key) INTO keys FROM workflow_jobs WHERE run_id = w.id;
  END IF;
  IF keys IS NULL THEN
    RETURN 'nothing';
  END IF;
  waits := w.trust = 'untrusted' AND w.approval <> 'approved';
  UPDATE workflow_runs SET status = CASE WHEN waits THEN 'waiting' ELSE 'queued' END, attempt = attempt + 1, finished_at = NULL,
    approval = CASE WHEN waits THEN '' ELSE approval END, approval_by = CASE WHEN waits THEN NULL ELSE approval_by END,
    approval_at = CASE WHEN waits THEN NULL ELSE approval_at END WHERE id = w.id;
  FOR j IN UPDATE workflow_jobs SET status = CASE WHEN waits THEN 'waiting' WHEN cardinality(needs) = 0 THEN 'queued' ELSE 'blocked' END,
             outputs = '{}', queued_at = CASE WHEN NOT waits AND cardinality(needs) = 0 THEN now_at END
           WHERE run_id = w.id AND job_key = ANY(keys) RETURNING * LOOP
    queued := queued OR j.status = 'queued';
    PERFORM hagane_actions_status(j.id, now_at);
  END LOOP;
  PERFORM hagane_actions_release(w.id, now_at);
  IF queued THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN 'rerun';
END $$;
-- +goose StatementEnd

-- Approves waiting run number of repo rid: its jobs queue. always also
-- trusts its actor in the repo, and approves their other waiting runs.
-- 'approved', 'not_waiting', 'no_actor' (always, for a run with no
-- actor); NULL when the caller may not or there's none.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_approve(rid uuid, number_ bigint, always boolean, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs; me uuid := hagane_current_principal(); r bigint; queued boolean := false;
BEGIN
  IF NOT 'repo.actions.approve' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status <> 'waiting' THEN
    RETURN 'not_waiting';
  END IF;
  IF always THEN
    IF w.actor_id IS NULL THEN
      RETURN 'no_actor';
    END IF;
    INSERT INTO actions_trust (repo_id, principal_id, granted_by, created_at) VALUES (rid, w.actor_id, me, now_at)
    ON CONFLICT DO NOTHING;
  END IF;
  FOR r IN SELECT x.id FROM workflow_runs x WHERE x.repo_id = rid AND x.status = 'waiting'
             AND (x.id = w.id OR always AND x.actor_id = w.actor_id) ORDER BY x.id FOR UPDATE LOOP
    UPDATE workflow_runs SET status = 'queued', approval = 'approved', approval_by = me, approval_at = now_at WHERE id = r;
    FOR j IN UPDATE workflow_jobs SET status = CASE WHEN cardinality(needs) = 0 THEN 'queued' ELSE 'blocked' END,
               queued_at = CASE WHEN cardinality(needs) = 0 THEN now_at END
             WHERE run_id = r AND status = 'waiting' RETURNING * LOOP
      queued := queued OR j.status = 'queued';
      PERFORM hagane_actions_status(j.id, now_at);
    END LOOP;
  END LOOP;
  IF queued THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN 'approved';
END $$;
-- +goose StatementEnd

-- Denies waiting run number of repo rid: it's cancelled, unrun.
-- 'denied', 'not_waiting'; NULL when the caller may not or there's none.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_deny(rid uuid, number_ bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs;
BEGIN
  IF NOT 'repo.actions.approve' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status <> 'waiting' THEN
    RETURN 'not_waiting';
  END IF;
  UPDATE workflow_runs SET approval = 'denied', approval_by = hagane_current_principal(), approval_at = now_at,
    status = 'cancelled', finished_at = now_at WHERE id = w.id;
  FOR j IN UPDATE workflow_jobs SET status = 'cancelled' WHERE run_id = w.id AND status = 'waiting' RETURNING * LOOP
    PERFORM hagane_actions_status(j.id, now_at);
  END LOOP;
  RETURN 'denied';
END $$;
-- +goose StatementEnd

-- Stops trusting login in repo rid: true when it did, false when it
-- didn't; NULL when the caller may not.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_untrust(rid uuid, login_ text) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  IF NOT 'repo.actions.approve' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  DELETE FROM actions_trust t USING principals p WHERE t.repo_id = rid AND p.id = t.principal_id AND lower(p.login) = lower(login_);
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n > 0;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_actor(uuid, uuid, bigint), hagane_actions_approve(uuid, bigint, boolean, timestamptz),
  hagane_actions_deny(uuid, bigint, timestamptz), hagane_actions_untrust(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_actor(uuid, uuid, bigint), hagane_actions_approve(uuid, bigint, boolean, timestamptz),
  hagane_actions_deny(uuid, bigint, timestamptz), hagane_actions_untrust(uuid, text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_untrust(uuid, text);
DROP FUNCTION hagane_actions_deny(uuid, bigint, timestamptz);
DROP FUNCTION hagane_actions_approve(uuid, bigint, boolean, timestamptz);
DROP FUNCTION hagane_actions_actor(uuid, uuid, bigint);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_rerun(rid uuid, number_ bigint, failed_only boolean, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs; keys text[]; queued boolean := false;
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status IN ('queued', 'running') THEN
    RETURN 'running';
  END IF;
  IF failed_only THEN
    WITH RECURSIVE again(k) AS (
      SELECT job_key FROM workflow_jobs WHERE run_id = w.id AND status IN ('failure', 'cancelled')
      UNION
      SELECT n.job_key FROM workflow_jobs n, again WHERE n.run_id = w.id AND again.k = ANY(n.needs))
    SELECT array_agg(DISTINCT k) INTO keys FROM again;
  ELSE
    SELECT array_agg(DISTINCT job_key) INTO keys FROM workflow_jobs WHERE run_id = w.id;
  END IF;
  IF keys IS NULL THEN
    RETURN 'nothing';
  END IF;
  UPDATE workflow_runs SET status = 'queued', attempt = attempt + 1, finished_at = NULL WHERE id = w.id;
  FOR j IN UPDATE workflow_jobs SET status = CASE WHEN cardinality(needs) = 0 THEN 'queued' ELSE 'blocked' END,
             outputs = '{}', queued_at = CASE WHEN cardinality(needs) = 0 THEN now_at END
           WHERE run_id = w.id AND job_key = ANY(keys) RETURNING * LOOP
    queued := queued OR j.status = 'queued';
    PERFORM hagane_actions_status(j.id, now_at);
  END LOOP;
  PERFORM hagane_actions_release(w.id, now_at);
  IF queued THEN
    PERFORM hagane_actions_bump(w.enterprise_id);
  END IF;
  RETURN 'rerun';
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_cancel(rid uuid, number_ bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w workflow_runs; j workflow_jobs;
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE repo_id = rid AND number = number_ FOR UPDATE;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  IF w.status NOT IN ('queued', 'running') THEN
    RETURN 'finished';
  END IF;
  FOR j IN UPDATE workflow_jobs SET status = 'cancelled' WHERE run_id = w.id AND status IN ('blocked', 'queued', 'running')
           RETURNING * LOOP
    UPDATE job_tasks SET status = 'cancelled', stopped_at = now_at, updated_at = now_at WHERE job_id = j.id AND status = 'running';
    PERFORM hagane_actions_status(j.id, now_at);
  END LOOP;
  PERFORM hagane_actions_release(w.id, now_at);
  RETURN 'cancelled';
END $$;
-- +goose StatementEnd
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
  PERFORM hagane_actions_event(w.repo_id, 'status.created', 'repo.contents.read',
    jsonb_build_object('sha', w.sha, 'status', jsonb_build_object('context', ctx, 'state', st, 'description', d,
      'target_url', '', 'created_at', now_at)), now_at);
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_add_job(run bigint, key_ text, name_ text, payload_ bytea, runs_on_ text[], class_ text,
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_create_run(rid uuid, workflow_ text, name_ text, event_ text, ref_ text, sha_ text,
                                          source text, actor uuid, trust_ text, key_ text, error_ text, now_at timestamptz)
RETURNS TABLE (id bigint, number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT r.enterprise_id INTO eid FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL FOR UPDATE;
  IF eid IS NULL THEN
    RAISE EXCEPTION 'no such repo' USING ERRCODE = 'no_data_found';
  END IF;
  IF key_ <> '' AND EXISTS (SELECT 1 FROM workflow_runs w WHERE w.repo_id = rid AND w.trigger_key = key_) THEN
    RETURN;
  END IF;
  SELECT coalesce(max(w.number), 0) + 1 INTO n FROM workflow_runs w WHERE w.repo_id = rid;
  RETURN QUERY INSERT INTO workflow_runs (enterprise_id, repo_id, number, workflow, name, event, ref, sha, source_sha, actor_id, trust,
                                          trigger_key, error, status, created_at, finished_at)
  VALUES (eid, rid, n, workflow_, name_, event_, ref_, sha_, source, actor, trust_, key_, left(error_, 4096),
          CASE WHEN error_ <> '' THEN 'failure' ELSE 'queued' END, now_at, CASE WHEN error_ <> '' THEN now_at END)
  RETURNING workflow_runs.id, workflow_runs.number;
END $$;
-- +goose StatementEnd
DROP TABLE actions_trust;
UPDATE workflow_jobs SET status = 'cancelled' WHERE status = 'waiting';
UPDATE workflow_runs SET status = 'cancelled', finished_at = coalesce(finished_at, now()) WHERE status = 'waiting';
REVOKE SELECT (approval, approval_by, approval_at) ON workflow_runs FROM hagane_app;
ALTER TABLE workflow_jobs DROP CONSTRAINT workflow_jobs_status_check,
  ADD CONSTRAINT workflow_jobs_status_check
    CHECK (status IN ('blocked', 'queued', 'running', 'success', 'failure', 'cancelled', 'skipped'));
ALTER TABLE workflow_runs DROP CONSTRAINT workflow_runs_status_check,
  ADD CONSTRAINT workflow_runs_status_check CHECK (status IN ('queued', 'running', 'success', 'failure', 'cancelled', 'skipped')),
  DROP COLUMN approval_at, DROP COLUMN approval_by, DROP COLUMN approval;
