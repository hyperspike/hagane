-- More triggers (docs/design/s4-actions.md §3): create, delete, label,
-- fork, check_run and check_suite. delete, label, fork and the checks run
-- the default branch's workflows at its tip, as 00114's do; create runs
-- the created ref's, as a push does.

-- +goose Up
-- +goose StatementBegin
-- Whether actor is eid's Actions bot: a job's own token. What it does
-- (a tag, a label, a check run) runs nothing, as on GitHub, so workflows
-- can't start themselves.
CREATE FUNCTION hagane_actions_by_job(eid uuid, actor uuid) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN EXISTS (SELECT 1 FROM enterprises e WHERE e.id = eid AND e.actions_bot = actor);
END $$;

-- A repo as a run's event has it: GitHub's fields, as far as they go.
CREATE FUNCTION hagane_actions_repo_json(rid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT jsonb_build_object('id', r.id, 'name', r.name, 'full_name', o.login || '/' || r.name,
    'owner', jsonb_build_object('login', o.login), 'description', r.description, 'default_branch', r.default_branch,
    'visibility', r.visibility, 'private', r.visibility <> 'public', 'fork', r.fork_of IS NOT NULL,
    'archived', r.archived, 'created_at', r.created_at, 'updated_at', r.updated_at)
  FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.id = rid);
END $$;

-- The repo fork was made from, when on: fork may run there: it's live,
-- not archived, and of the same enterprise (a fork into another one is
-- that one's business, and may be private there).
CREATE FUNCTION hagane_actions_fork_source(eid uuid, fork uuid)
RETURNS TABLE (repo_id uuid, gitdb_id bigint, default_branch text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT s.id, coalesce(s.gitdb_id, 0), s.default_branch
  FROM repos f JOIN repos s ON s.id = f.fork_of
  WHERE f.id = fork AND s.enterprise_id = eid AND s.deleted_at IS NULL AND NOT s.archived;
END $$;

-- The open pull requests of rid whose head is sha, from rid itself: a
-- check run's pull_requests, as GitHub has them (forks' aren't listed),
-- and no confidential one: everyone with repo.actions.read reads a run.
CREATE FUNCTION hagane_actions_sha_pulls(rid uuid, sha text)
RETURNS TABLE (number bigint, head_ref text, base_ref text, base_sha text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT i.number, p.head_ref, p.base_ref, p.base_sha
  FROM pulls p JOIN issues i ON i.id = p.issue_id AND i.state = 'open' AND i.deleted_at IS NULL AND NOT i.confidential
  WHERE p.repo_id = rid AND p.head_sha = sha AND NOT p.cross_repo AND p.merged_at IS NULL
  ORDER BY i.number LIMIT 10;
END $$;

-- 00150's, and runs for delete, label, fork, check_run and check_suite
-- are no checks of the commit the default branch happens to be at.
CREATE OR REPLACE FUNCTION hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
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
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_by_job(uuid, uuid), hagane_actions_repo_json(uuid), hagane_actions_fork_source(uuid, uuid),
  hagane_actions_sha_pulls(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_by_job(uuid, uuid), hagane_actions_repo_json(uuid), hagane_actions_fork_source(uuid, uuid),
  hagane_actions_sha_pulls(uuid, text) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; w workflow_runs; t job_tasks; secs int := 0; took text; st text; d text; ctx text; last record;
  cr uuid; was text; cst text; ccl text;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  SELECT * INTO w FROM workflow_runs WHERE id = j.run_id;
  IF w.event IN ('schedule', 'issues', 'issue_comment', 'workflow_run', 'repository_dispatch') OR w.sha !~ '^[0-9a-f]{40}([0-9a-f]{24})?$' THEN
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
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_actions_sha_pulls(uuid, text);
DROP FUNCTION hagane_actions_fork_source(uuid, uuid);
DROP FUNCTION hagane_actions_repo_json(uuid);
DROP FUNCTION hagane_actions_by_job(uuid, uuid);
