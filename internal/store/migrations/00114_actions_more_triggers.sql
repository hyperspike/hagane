-- Workflows run for issues, comments, other runs and repository_dispatch
-- (docs/design/s4-actions.md §3): each as the default branch's tip.

-- +goose Up
-- How many workflow_run triggers led to a run: a run three deep triggers
-- no more, as on GitHub, so workflows can't run each other for ever.
ALTER TABLE workflow_runs ADD COLUMN chain smallint NOT NULL DEFAULT 0 CHECK (chain BETWEEN 0 AND 3);

-- +goose StatementBegin
CREATE FUNCTION hagane_actions_run_chain(run bigint, chain_ int) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_runs SET chain = chain_ WHERE id = run;
END $$;

-- A run as what triggers others: who it was for, its trust, how deep it
-- is, and the branch its pull request came from.
CREATE FUNCTION hagane_actions_run_cause(rid uuid, run bigint)
RETURNS TABLE (actor_id uuid, actor_kind text, trust text, chain int, head_ref text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.id, p.kind, w.trust, w.chain::int, coalesce(w.event_payload #>> '{pull_request,head,ref}', '')
  FROM workflow_runs w JOIN principals p ON p.id = w.actor_id
  WHERE w.id = run AND w.repo_id = rid;
END $$;

-- The issue an issue.* or issue_comment.* event is about, as GitHub's
-- payload has it. NULL when nothing may run for it:
--   it is, or was then, confidential: a run and its logs are read by
--     everyone with repo.actions.read;
--   a job's own token did it: a workflow that comments would run itself;
--   it's an issue.* event about a pull request, which GitHub calls
--     pull_request.
CREATE FUNCTION hagane_actions_issue(eid uuid, seq_ bigint) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE e events; i issues;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO e FROM events v WHERE v.enterprise_id = eid AND v.seq = seq_;
  IF NOT FOUND OR e.perm = 'repo.issues.confidential.read'
     OR EXISTS (SELECT 1 FROM enterprises n WHERE n.id = eid AND n.actions_bot = e.actor_id) THEN
    RETURN NULL;
  END IF;
  SELECT * INTO i FROM issues x WHERE x.repo_id = e.repo_id AND x.number = (e.payload #>> '{issue,number}')::bigint;
  IF NOT FOUND OR i.confidential OR (i.kind = 'pull' AND e.type LIKE 'issue.%') THEN
    RETURN NULL;
  END IF;
  RETURN jsonb_build_object('id', i.id, 'number', i.number, 'title', i.title, 'body', i.body, 'state', i.state,
    'state_reason', nullif(i.state_reason, ''), 'locked', i.locked_at IS NOT NULL, 'comments', i.comments,
    'created_at', i.created_at, 'updated_at', i.updated_at, 'closed_at', i.closed_at, 'is_pull', i.kind = 'pull',
    'user', (SELECT jsonb_build_object('login', p.login, 'type', CASE WHEN p.kind = 'user' THEN 'User' ELSE 'Bot' END)
      FROM principals p WHERE p.id = i.author_id),
    'assignees', (SELECT coalesce(jsonb_agg(jsonb_build_object('login', p.login) ORDER BY p.login), '[]')
      FROM issue_assignees a JOIN principals p ON p.id = a.principal_id WHERE a.issue_id = i.id),
    'labels', (SELECT coalesce(jsonb_agg(jsonb_build_object('name', l.name, 'color', l.color, 'description', l.description)
      ORDER BY l.name), '[]') FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    'milestone', (SELECT jsonb_build_object('title', m.title, 'state', m.state) FROM milestones m WHERE m.id = i.milestone_id));
END $$;

-- A repo as OWNER/NAME, for the links in a run's event.
CREATE FUNCTION hagane_actions_repo_path(rid uuid) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT o.login || '/' || r.name FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.id = rid);
END $$;

-- 00109's, but a run for one of these events is no check of the commit it
-- happens to run at.
CREATE OR REPLACE FUNCTION hagane_actions_status(job bigint, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; w workflow_runs; t job_tasks; secs int := 0; took text; st text; d text; ctx text; last record;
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
REVOKE ALL ON FUNCTION hagane_actions_run_chain(bigint, int), hagane_actions_run_cause(uuid, bigint),
  hagane_actions_issue(uuid, bigint), hagane_actions_repo_path(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_run_chain(bigint, int), hagane_actions_run_cause(uuid, bigint),
  hagane_actions_issue(uuid, bigint), hagane_actions_repo_path(uuid) TO hagane_app;

-- +goose Down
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
  IF j.uses <> '' THEN -- a call has no task of its own to time
    d := CASE j.status WHEN 'blocked' THEN d WHEN 'waiting' THEN d WHEN 'skipped' THEN d WHEN 'success' THEN 'Successful'
      WHEN 'failure' THEN CASE WHEN j.error <> '' THEN 'Couldn''t call its workflow' ELSE 'A job it called failed' END
      WHEN 'cancelled' THEN 'Cancelled' ELSE 'Running' END;
  END IF;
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
DROP FUNCTION hagane_actions_repo_path(uuid);
DROP FUNCTION hagane_actions_issue(uuid, bigint);
DROP FUNCTION hagane_actions_run_cause(uuid, bigint);
DROP FUNCTION hagane_actions_run_chain(bigint, int);
ALTER TABLE workflow_runs DROP COLUMN chain;
