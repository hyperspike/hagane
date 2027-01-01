-- Where a commit status came from (issue #28, docs/design/check-runs.md
-- "Where a status came from"): actions, written by hagane_actions_status
-- for a job, or api, posted through createCommitStatus or a check run (and
-- every imported one). A required status check in the shape of an Actions
-- job's context ("<workflow> / <job> (<event>)") counts only Actions'
-- statuses, so a write token can't pass it by posting that context.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE commit_statuses ADD COLUMN source text NOT NULL DEFAULT 'api' CHECK (source IN ('actions', 'api'));

UPDATE commit_statuses s SET source = 'actions'
WHERE s.creator_id IS NULL AND s.check_run_id IS NOT NULL
  AND EXISTS (SELECT 1 FROM check_runs c WHERE c.id = s.check_run_id AND c.job_id IS NOT NULL);

-- The app posts api statuses only; Actions' are written by definer functions.
DROP POLICY commit_statuses_insert ON commit_statuses;
CREATE POLICY commit_statuses_insert ON commit_statuses FOR INSERT TO hagane_app WITH CHECK ((source = 'api') AND (('repo.statuses.write'::text = ANY (public.hagane_request_repo_perms(repo_id))) AND (creator_id = public.hagane_current_principal()) AND ((check_run_id IS NULL) OR (EXISTS ( SELECT 1
   FROM public.check_runs c
  WHERE ((c.id = commit_statuses.check_run_id) AND (c.repo_id = commit_statuses.repo_id) AND (c.creator_id = public.hagane_current_principal())))))));

CREATE OR REPLACE FUNCTION public.hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $_$
DECLARE j workflow_jobs; w workflow_runs; t job_tasks; secs int := 0; took text; st text; d text; ctx text; last record;
  cr uuid; was text; cst text; ccl text;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  SELECT * INTO w FROM workflow_runs WHERE id = j.run_id;
  IF w.event IN ('schedule', 'issues', 'issue_comment', 'workflow_run', 'repository_dispatch',
                 'delete', 'label', 'fork', 'check_run', 'check_suite') OR w.sha !~ '^[0-9a-f]{40}([0-9a-f]{24})?$' THEN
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
  IF j.uses <> '' THEN -- a call has no task of its own to time
    d := CASE j.status WHEN 'blocked' THEN d WHEN 'waiting' THEN d WHEN 'skipped' THEN d WHEN 'success' THEN 'Successful'
      WHEN 'failure' THEN CASE WHEN j.error <> '' THEN 'Couldn''t call its workflow' ELSE 'A job it called failed' END
      WHEN 'cancelled' THEN 'Cancelled' ELSE 'Running' END;
  END IF;
  IF w.approval = 'denied' AND j.status = 'cancelled' THEN
    d := 'Not approved to run';
  END IF;
  ctx := left(coalesce(nullif(w.name, ''), w.workflow) || ' / ' || j.name || ' (' || w.event || ')', 255);
  cst := CASE WHEN j.status = 'running' THEN 'in_progress'
    WHEN j.status IN ('success', 'failure', 'cancelled', 'skipped') THEN 'completed' ELSE 'queued' END;
  ccl := CASE WHEN cst = 'completed' THEN j.status ELSE '' END;
  SELECT c.id, c.status INTO cr, was FROM check_runs c WHERE c.job_id = job;
  IF cr IS NULL THEN
    INSERT INTO check_runs (repo_id, head_sha, name, status, conclusion, title, started_at, completed_at, job_id, created_at, updated_at)
    VALUES (w.repo_id, w.sha, ctx, cst, ccl, left(d, 255), t.started_at, CASE WHEN cst = 'completed' THEN coalesce(t.stopped_at, now_at) END,
      job, now_at, now_at)
    RETURNING id INTO cr;
  ELSE
    IF was = 'completed' AND cst <> 'completed' THEN -- a rerun: its last attempt's log annotated the run
      DELETE FROM check_run_annotations WHERE check_run_id = cr AND task_id IS NOT NULL;
    END IF;
    UPDATE check_runs SET status = cst, conclusion = ccl, title = left(d, 255),
      started_at = CASE WHEN cst = 'queued' THEN NULL ELSE t.started_at END,
      completed_at = CASE WHEN cst = 'completed' THEN coalesce(t.stopped_at, now_at) END, updated_at = now_at
    WHERE id = cr;
  END IF;
  SELECT c.state, c.description INTO last FROM commit_statuses c
  WHERE c.repo_id = w.repo_id AND c.sha = w.sha AND c.context = ctx AND c.source = 'actions' ORDER BY c.seq DESC LIMIT 1;
  IF FOUND AND last.state = st AND last.description = d THEN
    RETURN;
  END IF;
  INSERT INTO commit_statuses (repo_id, sha, context, state, description, created_at, check_run_id, source)
  VALUES (w.repo_id, w.sha, ctx, st, d, now_at, cr, 'actions');
  IF st = 'success' THEN
    PERFORM hagane_auto_merge_nudge(w.repo_id, w.sha, now_at);
  END IF;
  PERFORM hagane_actions_event(w.repo_id, 'status.created', 'repo.contents.read',
    jsonb_build_object('sha', w.sha, 'status', jsonb_build_object('context', ctx, 'state', st, 'description', d,
      'target_url', '', 'created_at', now_at, 'check_run_id', cr, 'source', 'actions')), now_at);
END $_$;

CREATE OR REPLACE FUNCTION public.hagane_export_statuses(rid uuid) RETURNS SETOF jsonb
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('sha', s.sha, 'context', s.context, 'state', s.state,
    'description', nullif(s.description, ''), 'target_url', nullif(s.target_url, ''), 'creator', hagane_export_who(s.creator_id),
    'on_behalf_of', hagane_export_who(s.on_behalf_of), 'created_at', s.created_at, 'source', s.source))
  FROM commit_statuses s WHERE s.repo_id = rid ORDER BY s.seq;
END $$;

DROP FUNCTION hagane_queue_statuses(uuid, text[]);

CREATE FUNCTION public.hagane_queue_statuses(rid uuid, shas text[]) RETURNS TABLE(sha text, context text, state text, source text, seq bigint)
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT DISTINCT ON (s.sha, s.context, s.source) s.sha, s.context, s.state, s.source, s.seq FROM commit_statuses s
  WHERE s.repo_id = rid AND s.sha = ANY(shas) ORDER BY s.sha, s.context, s.source, s.seq DESC;
END $$;

REVOKE ALL ON FUNCTION hagane_queue_statuses(uuid, text[]) FROM PUBLIC;
GRANT ALL ON FUNCTION hagane_queue_statuses(uuid, text[]) TO hagane_app;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP FUNCTION hagane_queue_statuses(uuid, text[]);

CREATE FUNCTION public.hagane_queue_statuses(rid uuid, shas text[]) RETURNS TABLE(sha text, context text, state text)
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT DISTINCT ON (s.sha, s.context) s.sha, s.context, s.state FROM commit_statuses s
  WHERE s.repo_id = rid AND s.sha = ANY(shas) ORDER BY s.sha, s.context, s.seq DESC;
END $$;

REVOKE ALL ON FUNCTION hagane_queue_statuses(uuid, text[]) FROM PUBLIC;
GRANT ALL ON FUNCTION hagane_queue_statuses(uuid, text[]) TO hagane_app;

CREATE OR REPLACE FUNCTION public.hagane_export_statuses(rid uuid) RETURNS SETOF jsonb
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('sha', s.sha, 'context', s.context, 'state', s.state,
    'description', nullif(s.description, ''), 'target_url', nullif(s.target_url, ''), 'creator', hagane_export_who(s.creator_id),
    'on_behalf_of', hagane_export_who(s.on_behalf_of), 'created_at', s.created_at))
  FROM commit_statuses s WHERE s.repo_id = rid ORDER BY s.seq;
END $$;

CREATE OR REPLACE FUNCTION public.hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $_$
DECLARE j workflow_jobs; w workflow_runs; t job_tasks; secs int := 0; took text; st text; d text; ctx text; last record;
  cr uuid; was text; cst text; ccl text;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  SELECT * INTO w FROM workflow_runs WHERE id = j.run_id;
  IF w.event IN ('schedule', 'issues', 'issue_comment', 'workflow_run', 'repository_dispatch',
                 'delete', 'label', 'fork', 'check_run', 'check_suite') OR w.sha !~ '^[0-9a-f]{40}([0-9a-f]{24})?$' THEN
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
  IF j.uses <> '' THEN -- a call has no task of its own to time
    d := CASE j.status WHEN 'blocked' THEN d WHEN 'waiting' THEN d WHEN 'skipped' THEN d WHEN 'success' THEN 'Successful'
      WHEN 'failure' THEN CASE WHEN j.error <> '' THEN 'Couldn''t call its workflow' ELSE 'A job it called failed' END
      WHEN 'cancelled' THEN 'Cancelled' ELSE 'Running' END;
  END IF;
  IF w.approval = 'denied' AND j.status = 'cancelled' THEN
    d := 'Not approved to run';
  END IF;
  ctx := left(coalesce(nullif(w.name, ''), w.workflow) || ' / ' || j.name || ' (' || w.event || ')', 255);
  cst := CASE WHEN j.status = 'running' THEN 'in_progress'
    WHEN j.status IN ('success', 'failure', 'cancelled', 'skipped') THEN 'completed' ELSE 'queued' END;
  ccl := CASE WHEN cst = 'completed' THEN j.status ELSE '' END;
  SELECT c.id, c.status INTO cr, was FROM check_runs c WHERE c.job_id = job;
  IF cr IS NULL THEN
    INSERT INTO check_runs (repo_id, head_sha, name, status, conclusion, title, started_at, completed_at, job_id, created_at, updated_at)
    VALUES (w.repo_id, w.sha, ctx, cst, ccl, left(d, 255), t.started_at, CASE WHEN cst = 'completed' THEN coalesce(t.stopped_at, now_at) END,
      job, now_at, now_at)
    RETURNING id INTO cr;
  ELSE
    IF was = 'completed' AND cst <> 'completed' THEN -- a rerun: its last attempt's log annotated the run
      DELETE FROM check_run_annotations WHERE check_run_id = cr AND task_id IS NOT NULL;
    END IF;
    UPDATE check_runs SET status = cst, conclusion = ccl, title = left(d, 255),
      started_at = CASE WHEN cst = 'queued' THEN NULL ELSE t.started_at END,
      completed_at = CASE WHEN cst = 'completed' THEN coalesce(t.stopped_at, now_at) END, updated_at = now_at
    WHERE id = cr;
  END IF;
  SELECT c.state, c.description INTO last FROM commit_statuses c
  WHERE c.repo_id = w.repo_id AND c.sha = w.sha AND c.context = ctx ORDER BY c.seq DESC LIMIT 1;
  IF FOUND AND last.state = st AND last.description = d THEN
    RETURN;
  END IF;
  INSERT INTO commit_statuses (repo_id, sha, context, state, description, created_at, check_run_id)
  VALUES (w.repo_id, w.sha, ctx, st, d, now_at, cr);
  IF st = 'success' THEN
    PERFORM hagane_auto_merge_nudge(w.repo_id, w.sha, now_at);
  END IF;
  PERFORM hagane_actions_event(w.repo_id, 'status.created', 'repo.contents.read',
    jsonb_build_object('sha', w.sha, 'status', jsonb_build_object('context', ctx, 'state', st, 'description', d,
      'target_url', '', 'created_at', now_at, 'check_run_id', cr)), now_at);
END $_$;

DROP POLICY commit_statuses_insert ON commit_statuses;
CREATE POLICY commit_statuses_insert ON commit_statuses FOR INSERT TO hagane_app WITH CHECK ((('repo.statuses.write'::text = ANY (public.hagane_request_repo_perms(repo_id))) AND (creator_id = public.hagane_current_principal()) AND ((check_run_id IS NULL) OR (EXISTS ( SELECT 1
   FROM public.check_runs c
  WHERE ((c.id = commit_statuses.check_run_id) AND (c.repo_id = commit_statuses.repo_id) AND (c.creator_id = public.hagane_current_principal())))))));

ALTER TABLE commit_statuses DROP COLUMN source;
-- +goose StatementEnd
