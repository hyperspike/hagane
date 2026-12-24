-- +goose Up
-- Check runs (docs/design/check-runs.md, slice 1): what CI, linters,
-- agents and reviewers say of a commit, with an output and annotations on
-- lines of files. Each write to one also writes a commit status of its
-- name (as the API's handler does, and hagane_actions_status for Actions'
-- jobs), so required checks, the merge queue and auto-merge read them as
-- statuses.
CREATE TABLE check_runs (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  seq           bigint NOT NULL GENERATED ALWAYS AS IDENTITY,
  repo_id       uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  head_sha      text NOT NULL CHECK (head_sha ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
  name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  status        text NOT NULL CHECK (status IN ('queued', 'in_progress', 'completed')),
  conclusion    text NOT NULL DEFAULT '' CHECK (conclusion IN ('', 'success', 'failure', 'neutral', 'cancelled', 'skipped',
                  'timed_out', 'action_required')),
  title         text NOT NULL DEFAULT '' CHECK (length(title) <= 255),
  summary       text NOT NULL DEFAULT '' CHECK (length(summary) <= 65535),
  text          text NOT NULL DEFAULT '' CHECK (length(text) <= 65535),
  details_url   text NOT NULL DEFAULT '' CHECK (length(details_url) <= 2048),
  external_id   text NOT NULL DEFAULT '' CHECK (length(external_id) <= 255),
  started_at    timestamptz,
  completed_at  timestamptz,
  creator_id    uuid REFERENCES principals(id) ON DELETE SET NULL,
  on_behalf_of  uuid REFERENCES principals(id) ON DELETE SET NULL,
  -- An Actions job's run: no creator, and the job's to follow.
  job_id        bigint UNIQUE REFERENCES workflow_jobs(id) ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL,
  CHECK ((status = 'completed') = (conclusion <> ''))
);
CREATE INDEX check_runs_latest ON check_runs (repo_id, head_sha, name, seq DESC);

CREATE TABLE check_run_annotations (
  id            bigint PRIMARY KEY GENERATED ALWAYS AS IDENTITY,
  check_run_id  uuid NOT NULL REFERENCES check_runs(id) ON DELETE CASCADE,
  repo_id       uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  path          text NOT NULL DEFAULT '' CHECK (length(path) <= 1024),
  start_line    int NOT NULL DEFAULT 0 CHECK (start_line >= 0),
  end_line      int NOT NULL DEFAULT 0 CHECK (end_line >= start_line),
  start_column  int NOT NULL DEFAULT 0 CHECK (start_column >= 0),
  end_column    int NOT NULL DEFAULT 0 CHECK (end_column >= 0),
  level         text NOT NULL CHECK (level IN ('notice', 'warning', 'failure')),
  title         text NOT NULL DEFAULT '' CHECK (length(title) <= 255),
  message       text NOT NULL CHECK (length(message) BETWEEN 1 AND 65535),
  raw_details   text NOT NULL DEFAULT '' CHECK (length(raw_details) <= 65535),
  -- From a workflow command in an Actions job's log: the task and line.
  task_id       bigint REFERENCES job_tasks(id) ON DELETE CASCADE,
  log_line      bigint,
  UNIQUE (check_run_id, task_id, log_line)
);
CREATE INDEX check_run_annotations_run ON check_run_annotations (check_run_id, id);

ALTER TABLE commit_statuses ADD COLUMN check_run_id uuid REFERENCES check_runs(id) ON DELETE SET NULL;

ALTER TABLE check_runs ENABLE ROW LEVEL SECURITY;
CREATE POLICY check_runs_read ON check_runs FOR SELECT TO hagane_app
  USING ('repo.contents.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY check_runs_insert ON check_runs FOR INSERT TO hagane_app
  WITH CHECK ('repo.statuses.write' = ANY(hagane_request_repo_perms(repo_id))
    AND creator_id = hagane_current_principal() AND job_id IS NULL);
-- Only its creator updates a run.
CREATE POLICY check_runs_update ON check_runs FOR UPDATE TO hagane_app
  USING ('repo.statuses.write' = ANY(hagane_request_repo_perms(repo_id)) AND creator_id = hagane_current_principal())
  WITH CHECK ('repo.statuses.write' = ANY(hagane_request_repo_perms(repo_id)) AND creator_id = hagane_current_principal()
    AND job_id IS NULL);
GRANT SELECT, INSERT ON check_runs TO hagane_app;
GRANT UPDATE (status, conclusion, title, summary, text, details_url, external_id, started_at, completed_at, updated_at)
  ON check_runs TO hagane_app;

ALTER TABLE check_run_annotations ENABLE ROW LEVEL SECURITY;
CREATE POLICY check_run_annotations_read ON check_run_annotations FOR SELECT TO hagane_app
  USING ('repo.contents.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY check_run_annotations_insert ON check_run_annotations FOR INSERT TO hagane_app
  WITH CHECK (task_id IS NULL AND EXISTS (SELECT 1 FROM check_runs c WHERE c.id = check_run_annotations.check_run_id AND c.repo_id = check_run_annotations.repo_id
    AND c.creator_id = hagane_current_principal()
    AND 'repo.statuses.write' = ANY(hagane_request_repo_perms(c.repo_id))));
GRANT SELECT, INSERT ON check_run_annotations TO hagane_app;

-- A status names a run only its writer created.
DROP POLICY commit_statuses_insert ON commit_statuses;
CREATE POLICY commit_statuses_insert ON commit_statuses FOR INSERT TO hagane_app
  WITH CHECK ('repo.statuses.write' = ANY(hagane_request_repo_perms(repo_id))
    AND creator_id = hagane_current_principal()
    AND (check_run_id IS NULL OR EXISTS (SELECT 1 FROM check_runs c WHERE c.id = commit_statuses.check_run_id
      AND c.repo_id = commit_statuses.repo_id AND c.creator_id = hagane_current_principal())));

-- hagane_runner_annotate: the annotations the workflow commands in a
-- task's log make (::error, ::warning, ::notice), on its job's check run;
-- at most 1000 a run, a line's once.
-- +goose StatementBegin
CREATE FUNCTION hagane_runner_annotate(runner bigint, task bigint, lines bigint[], levels text[], paths text[],
                                       start_lines int[], end_lines int[], start_cols int[], end_cols int[],
                                       titles text[], messages text[])
RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t job_tasks; cr uuid; rid uuid; room int; n int;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM job_tasks x WHERE x.id = task AND x.runner_id = runner;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such task' USING ERRCODE = 'no_data_found';
  END IF;
  SELECT c.id, c.repo_id INTO cr, rid FROM check_runs c WHERE c.job_id = t.job_id;
  IF cr IS NULL THEN
    RETURN 0; -- a job no commit checks (a scheduled run's)
  END IF;
  room := 1000 - (SELECT count(*) FROM check_run_annotations a WHERE a.check_run_id = cr);
  IF room <= 0 THEN
    RETURN 0;
  END IF;
  INSERT INTO check_run_annotations (check_run_id, repo_id, path, start_line, end_line, start_column, end_column, level,
                                     title, message, task_id, log_line)
  SELECT cr, rid, left(paths[i], 1024), greatest(start_lines[i], 0), greatest(end_lines[i], start_lines[i], 0),
    greatest(start_cols[i], 0), greatest(end_cols[i], 0), levels[i], left(titles[i], 255), left(messages[i], 65535), task, lines[i]
  FROM generate_subscripts(lines, 1) AS i
  WHERE levels[i] IN ('notice', 'warning', 'failure') AND messages[i] <> ''
  ORDER BY i LIMIT room
  ON CONFLICT DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_runner_annotate(bigint, bigint, bigint[], text[], text[], int[], int[], int[], int[], text[], text[])
  FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_runner_annotate(bigint, bigint, bigint[], text[], text[], int[], int[], int[], int[], text[], text[])
  TO hagane_app;

-- 00114's, and each job's check run follows the job.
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

-- +goose Down
-- +goose StatementBegin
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
DROP FUNCTION hagane_runner_annotate(bigint, bigint, bigint[], text[], text[], int[], int[], int[], int[], text[], text[]);
DROP POLICY commit_statuses_insert ON commit_statuses;
ALTER TABLE commit_statuses DROP COLUMN check_run_id;
CREATE POLICY commit_statuses_insert ON commit_statuses FOR INSERT TO hagane_app
  WITH CHECK ('repo.statuses.write' = ANY(hagane_request_repo_perms(repo_id))
    AND creator_id = hagane_current_principal());
DROP TABLE check_run_annotations, check_runs;
