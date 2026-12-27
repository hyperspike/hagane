-- +goose Up
-- Runner autoscaling (docs/design/runner-autoscaling.md): what a scaler
-- such as forge-operator needs to run one-job runners on demand.
--
--   - Demand: a scope's queued, held and running jobs by their runs-on
--     label set, and the scope's runners that carry a label set, by
--     state. By the scope's runners permission, as runners are.
--   - Just-in-time runners: the scaler makes the runner itself, ephemeral
--     and with its labels pinned, and hands its credential to the pod. No
--     registration token leaves Hagane. A runner that isn't started by its
--     start_by can't authenticate.
--   - Removing a runner only if it's idle, so scaling down never cancels a
--     job a runner took a moment before.
--   - Metrics of the same demand across the cell, counts only.

ALTER TABLE runners ADD COLUMN jit boolean NOT NULL DEFAULT false,
  ADD COLUMN start_by timestamptz,
  ADD CONSTRAINT runners_jit_ephemeral CHECK (NOT jit OR ephemeral);

-- Whether queued job q could be taken now: what hagane_runner_take asks
-- besides the runner's scope, class and labels. A queued job that isn't is
-- held, by its concurrency group or its deployment's approval.
-- +goose StatementBegin
CREATE FUNCTION hagane_job_takeable(q workflow_jobs) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT NOT EXISTS (SELECT 1 FROM workflow_runs w1 JOIN workflow_runs w2
                       ON w2.repo_id = w1.repo_id AND w2.concurrency_group = w1.concurrency_group AND w2.id <> w1.id
                     WHERE w1.id = q.run_id AND w1.concurrency_group <> '' AND w2.status = 'running')
    AND NOT EXISTS (SELECT 1 FROM workflow_jobs j2
                    WHERE q.concurrency_group <> '' AND j2.repo_id = q.repo_id AND j2.concurrency_group = q.concurrency_group
                      AND j2.id <> q.id AND j2.status = 'running')
    AND (q.deployment_id IS NULL OR EXISTS (SELECT 1 FROM deployments d WHERE d.id = q.deployment_id AND d.state = 'approved'))
$$;

-- 00125's, but the runner's row is held (FOR SHARE) while it takes a job,
-- so hagane_delete_idle_runner either sees the task or removes the runner
-- before the take reads it.
CREATE OR REPLACE FUNCTION hagane_runner_take(runner bigint, now_at timestamptz)
RETURNS TABLE (task_id bigint, job_id bigint, attempt int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r runners; j workflow_jobs; tid bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM runners x WHERE x.id = runner AND x.deleted_at IS NULL FOR SHARE;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  IF r.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = runner) THEN
    RETURN;
  END IF;
  SELECT * INTO j FROM workflow_jobs q
  WHERE q.status = 'queued' AND q.enterprise_id = r.enterprise_id AND q.class = r.class
    AND cardinality(q.runs_on) > 0 AND q.runs_on <@ r.labels
    AND (CASE WHEN r.repo_id IS NOT NULL THEN q.repo_id = r.repo_id
              WHEN r.org_id IS NOT NULL THEN q.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = r.org_id)
              ELSE true END)
    -- Concurrency: none while another run of its run's group, or another
    -- job of its own group, is running.
    AND NOT EXISTS (SELECT 1 FROM workflow_runs w1 JOIN workflow_runs w2
                      ON w2.repo_id = w1.repo_id AND w2.concurrency_group = w1.concurrency_group AND w2.id <> w1.id
                    WHERE w1.id = q.run_id AND w1.concurrency_group <> '' AND w2.status = 'running')
    AND NOT EXISTS (SELECT 1 FROM workflow_jobs j2
                    WHERE q.concurrency_group <> '' AND j2.repo_id = q.repo_id AND j2.concurrency_group = q.concurrency_group
                      AND j2.id <> q.id AND j2.status = 'running')
    -- A deployment: only once approved.
    AND (q.deployment_id IS NULL OR EXISTS (SELECT 1 FROM deployments d WHERE d.id = q.deployment_id AND d.state = 'approved'))
  ORDER BY q.queued_at, q.id
  LIMIT 1 FOR UPDATE SKIP LOCKED;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  UPDATE workflow_jobs SET status = 'running', attempts = attempts + 1 WHERE id = j.id;
  INSERT INTO job_tasks (job_id, enterprise_id, repo_id, attempt, runner_id, started_at, updated_at)
  VALUES (j.id, j.enterprise_id, j.repo_id, j.attempts + 1, runner, now_at, now_at) RETURNING id INTO tid;
  UPDATE workflow_runs SET status = 'running', started_at = coalesce(started_at, now_at) WHERE id = j.run_id AND status = 'queued';
  PERFORM hagane_actions_status(j.id, now_at);
  PERFORM hagane_actions_bump(j.enterprise_id);
  RETURN QUERY SELECT tid, j.id, j.attempts + 1;
END $$;

-- A scope's demand (an org's repos', or a repo's), by runs-on label set:
-- jobs queued and takeable now, queued but held, and running, of class
-- cls. With labels_, only the sets a runner carrying labels_ could take
-- (runs_on <@ labels_). By the scope's runners permission; none without.
CREATE FUNCTION hagane_runner_demand(oid uuid, rid uuid, cls text, labels_ text[])
RETURNS TABLE (runs_on text[], queued bigint, held bigint, running bigint, oldest_queued_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); eid uuid;
BEGIN
  IF rid IS NOT NULL THEN
    SELECT p.enterprise_id INTO eid FROM repos p WHERE p.id = rid AND p.deleted_at IS NULL;
  ELSE
    SELECT o.enterprise_id INTO eid FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL;
  END IF;
  IF eid IS NULL OR NOT hagane_runners_scope_ok(me, eid, CASE WHEN rid IS NULL THEN oid END, rid) THEN
    RETURN;
  END IF;
  RETURN QUERY
  SELECT s.runs_on, count(*) FILTER (WHERE s.status = 'queued' AND s.ok), count(*) FILTER (WHERE s.status = 'queued' AND NOT s.ok),
         count(*) FILTER (WHERE s.status = 'running'), min(s.queued_at) FILTER (WHERE s.status = 'queued' AND s.ok)
  FROM (SELECT (SELECT array_agg(DISTINCT l ORDER BY l) FROM unnest(j.runs_on) l) AS runs_on, j.status, j.queued_at,
               j.status = 'queued' AND hagane_job_takeable(j) AS ok
        FROM workflow_jobs j
        WHERE j.status IN ('queued', 'running') AND j.enterprise_id = eid AND j.class = cls AND cardinality(j.runs_on) > 0
          AND (labels_ IS NULL OR j.runs_on <@ labels_)
          AND (CASE WHEN rid IS NOT NULL THEN j.repo_id = rid
                    ELSE j.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = oid) END)) s
  GROUP BY s.runs_on
  ORDER BY count(*) FILTER (WHERE s.status = 'queued') DESC, s.runs_on
  LIMIT 100;
END $$;

-- A scope's own runners of class cls that carry labels_ (all of them
-- without), by state: busy (running a task), seen since online_since, or
-- neither; and how many just-in-time ones haven't started yet.
CREATE FUNCTION hagane_runner_supply(oid uuid, rid uuid, cls text, labels_ text[], online_since timestamptz)
RETURNS TABLE (busy bigint, idle bigint, offline bigint, unstarted bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); eid uuid;
BEGIN
  IF rid IS NOT NULL THEN
    SELECT p.enterprise_id INTO eid FROM repos p WHERE p.id = rid AND p.deleted_at IS NULL;
  ELSE
    SELECT o.enterprise_id INTO eid FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL;
  END IF;
  IF eid IS NULL OR NOT hagane_runners_scope_ok(me, eid, CASE WHEN rid IS NULL THEN oid END, rid) THEN
    RETURN QUERY SELECT 0::bigint, 0::bigint, 0::bigint, 0::bigint;
    RETURN;
  END IF;
  RETURN QUERY
  SELECT count(*) FILTER (WHERE s.busy), count(*) FILTER (WHERE NOT s.busy AND s.last_seen_at >= online_since),
         count(*) FILTER (WHERE NOT s.busy AND (s.last_seen_at IS NULL OR s.last_seen_at < online_since)),
         count(*) FILTER (WHERE s.jit AND s.last_seen_at IS NULL)
  FROM (SELECT r.last_seen_at, r.jit,
               EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = r.id AND t.status = 'running') AS busy
        FROM runners r
        WHERE r.deleted_at IS NULL AND r.enterprise_id = eid AND r.class = cls
          AND (labels_ IS NULL OR r.labels @> labels_)
          AND (CASE WHEN rid IS NOT NULL THEN r.repo_id = rid ELSE r.org_id = oid AND r.repo_id IS NULL END)) s;
END $$;

-- Makes a just-in-time runner for a scope (org or repo), by its runners
-- permission: ephemeral, its labels pinned, authenticating with the token
-- whose hash is th, and only if it first does so before start_by_. A
-- scope has at most 1000 that haven't started.
CREATE FUNCTION hagane_create_jit_runner(oid uuid, rid uuid, cls text, name_ text, labels_ text[], th bytea,
                                         now_at timestamptz, start_by_ timestamptz)
RETURNS TABLE (id bigint, uuid uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); eid uuid; o uuid := CASE WHEN rid IS NULL THEN oid END;
BEGIN
  IF rid IS NOT NULL THEN
    SELECT p.enterprise_id INTO eid FROM repos p WHERE p.id = rid AND p.deleted_at IS NULL;
  ELSE
    SELECT x.enterprise_id INTO eid FROM orgs x WHERE x.id = oid AND x.deleted_at IS NULL;
  END IF;
  IF eid IS NULL OR NOT hagane_runners_scope_ok(me, eid, o, rid) THEN
    RAISE EXCEPTION 'only the scope''s runners permission makes runners' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF (SELECT count(*) FROM runners r WHERE r.deleted_at IS NULL AND r.jit AND r.last_seen_at IS NULL
        AND r.start_by > now_at AND r.org_id IS NOT DISTINCT FROM o AND r.repo_id IS NOT DISTINCT FROM rid) >= 1000 THEN
    RAISE EXCEPTION 'the scope has 1000 just-in-time runners that haven''t started' USING ERRCODE = 'program_limit_exceeded';
  END IF;
  RETURN QUERY INSERT INTO runners (enterprise_id, org_id, repo_id, class, name, labels, ephemeral, jit, start_by, token_hash, created_at)
  VALUES (eid, o, rid, cls, name_, labels_, true, true, start_by_, th, now_at)
  RETURNING runners.id, runners.uuid;
END $$;

-- Removes a runner of a scope only if it isn't running a task, by the
-- scope's runners permission: 'removed', 'busy', or 'missing'. The row
-- lock waits out a take in progress (hagane_runner_take holds it FOR
-- SHARE), so the task it makes is seen.
CREATE FUNCTION hagane_delete_idle_runner(oid uuid, rid uuid, runner bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); r runners;
BEGIN
  SELECT * INTO r FROM runners WHERE id = runner AND deleted_at IS NULL
    AND (CASE WHEN rid IS NOT NULL THEN repo_id = rid ELSE org_id = oid AND repo_id IS NULL END) FOR UPDATE;
  IF NOT FOUND OR NOT hagane_runners_scope_ok(me, r.enterprise_id, r.org_id, r.repo_id) THEN
    RETURN 'missing';
  END IF;
  IF EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = runner AND t.status = 'running') THEN
    RETURN 'busy';
  END IF;
  UPDATE runners SET deleted_at = now_at WHERE id = runner;
  RETURN 'removed';
END $$;

-- 00053's, but a just-in-time runner's labels are the ones it was made
-- with, whatever it declares: the scaler counted demand by them.
CREATE OR REPLACE FUNCTION hagane_runner_declare(runner bigint, version_ text, labels_ text[], caps text[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE runners SET version = version_, labels = CASE WHEN jit THEN labels ELSE labels_ END, capabilities = caps
  WHERE id = runner AND deleted_at IS NULL;
END $$;
-- +goose StatementEnd

-- 00053's, with start_by and last_seen_at: a just-in-time runner not seen
-- by its start_by is refused.
DROP FUNCTION hagane_runner_by_uuid(uuid);
CREATE FUNCTION hagane_runner_by_uuid(u uuid)
RETURNS TABLE (id bigint, enterprise_id uuid, org_id uuid, repo_id uuid, class text, name text, labels text[],
               version text, ephemeral boolean, token_hash bytea, last_seen_at timestamptz, start_by timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, r.enterprise_id, r.org_id, r.repo_id, r.class, r.name, r.labels, r.version, r.ephemeral, r.token_hash,
    r.last_seen_at, r.start_by
  FROM runners r WHERE r.uuid = u AND r.deleted_at IS NULL AND hagane_current_principal() IS NULL
$$;

-- The cell's demand for the metrics endpoint, across enterprises, counts
-- only: by class and runs-on label set (sorted, comma-joined), the 50 sets
-- with the most work, the rest as '(other)'.
-- +goose StatementBegin
CREATE FUNCTION hagane_metrics_runner_demand(now_at timestamptz)
RETURNS TABLE (class text, runs_on text, queued bigint, running bigint, oldest_seconds double precision)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH s AS (
    SELECT j.class, (SELECT string_agg(DISTINCT l, ',' ORDER BY l) FROM unnest(j.runs_on) l) AS runs_on,
           count(*) FILTER (WHERE j.status = 'queued') AS queued, count(*) FILTER (WHERE j.status = 'running') AS running,
           min(j.queued_at) FILTER (WHERE j.status = 'queued') AS oldest
    FROM workflow_jobs j WHERE j.status IN ('queued', 'running') AND cardinality(j.runs_on) > 0
    GROUP BY 1, 2
  ), ranked AS (
    SELECT s.*, row_number() OVER (ORDER BY s.queued + s.running DESC, s.class, s.runs_on) AS n FROM s
  )
  SELECT r.class, CASE WHEN r.n <= 50 THEN r.runs_on ELSE '(other)' END, sum(r.queued)::bigint, sum(r.running)::bigint,
         coalesce(extract(epoch FROM now_at - min(r.oldest)), 0)::double precision
  FROM ranked r GROUP BY 1, 2
$$;

-- Runners running a task, by class.
CREATE FUNCTION hagane_metrics_runners_busy()
RETURNS TABLE (class text, busy bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.class, count(DISTINCT t.runner_id)
  FROM (VALUES ('standard'), ('agent')) AS c(class)
  LEFT JOIN runners r ON r.class = c.class AND r.deleted_at IS NULL
  LEFT JOIN job_tasks t ON t.runner_id = r.id AND t.status = 'running'
  GROUP BY c.class
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_job_takeable(workflow_jobs), hagane_runner_demand(uuid, uuid, text, text[]),
  hagane_runner_supply(uuid, uuid, text, text[], timestamptz),
  hagane_create_jit_runner(uuid, uuid, text, text, text[], bytea, timestamptz, timestamptz),
  hagane_delete_idle_runner(uuid, uuid, bigint, timestamptz), hagane_runner_by_uuid(uuid),
  hagane_metrics_runner_demand(timestamptz), hagane_metrics_runners_busy() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_runner_demand(uuid, uuid, text, text[]),
  hagane_runner_supply(uuid, uuid, text, text[], timestamptz),
  hagane_create_jit_runner(uuid, uuid, text, text, text[], bytea, timestamptz, timestamptz),
  hagane_delete_idle_runner(uuid, uuid, bigint, timestamptz), hagane_runner_by_uuid(uuid),
  hagane_metrics_runner_demand(timestamptz), hagane_metrics_runners_busy() TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_metrics_runners_busy();
DROP FUNCTION hagane_metrics_runner_demand(timestamptz);
DROP FUNCTION hagane_runner_by_uuid(uuid);
CREATE FUNCTION hagane_runner_by_uuid(u uuid)
RETURNS TABLE (id bigint, enterprise_id uuid, org_id uuid, repo_id uuid, class text, name text, labels text[],
               version text, ephemeral boolean, token_hash bytea, last_seen_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, r.enterprise_id, r.org_id, r.repo_id, r.class, r.name, r.labels, r.version, r.ephemeral, r.token_hash, r.last_seen_at
  FROM runners r WHERE r.uuid = u AND r.deleted_at IS NULL AND hagane_current_principal() IS NULL
$$;
REVOKE ALL ON FUNCTION hagane_runner_by_uuid(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_runner_by_uuid(uuid) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_runner_declare(runner bigint, version_ text, labels_ text[], caps text[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE runners SET version = version_, labels = labels_, capabilities = caps WHERE id = runner AND deleted_at IS NULL;
END $$;

CREATE OR REPLACE FUNCTION hagane_runner_take(runner bigint, now_at timestamptz)
RETURNS TABLE (task_id bigint, job_id bigint, attempt int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r runners; j workflow_jobs; tid bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM runners x WHERE x.id = runner AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  IF r.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = runner) THEN
    RETURN;
  END IF;
  SELECT * INTO j FROM workflow_jobs q
  WHERE q.status = 'queued' AND q.enterprise_id = r.enterprise_id AND q.class = r.class
    AND cardinality(q.runs_on) > 0 AND q.runs_on <@ r.labels
    AND (CASE WHEN r.repo_id IS NOT NULL THEN q.repo_id = r.repo_id
              WHEN r.org_id IS NOT NULL THEN q.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = r.org_id)
              ELSE true END)
    AND NOT EXISTS (SELECT 1 FROM workflow_runs w1 JOIN workflow_runs w2
                      ON w2.repo_id = w1.repo_id AND w2.concurrency_group = w1.concurrency_group AND w2.id <> w1.id
                    WHERE w1.id = q.run_id AND w1.concurrency_group <> '' AND w2.status = 'running')
    AND NOT EXISTS (SELECT 1 FROM workflow_jobs j2
                    WHERE q.concurrency_group <> '' AND j2.repo_id = q.repo_id AND j2.concurrency_group = q.concurrency_group
                      AND j2.id <> q.id AND j2.status = 'running')
    AND (q.deployment_id IS NULL OR EXISTS (SELECT 1 FROM deployments d WHERE d.id = q.deployment_id AND d.state = 'approved'))
  ORDER BY q.queued_at, q.id
  LIMIT 1 FOR UPDATE SKIP LOCKED;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  UPDATE workflow_jobs SET status = 'running', attempts = attempts + 1 WHERE id = j.id;
  INSERT INTO job_tasks (job_id, enterprise_id, repo_id, attempt, runner_id, started_at, updated_at)
  VALUES (j.id, j.enterprise_id, j.repo_id, j.attempts + 1, runner, now_at, now_at) RETURNING id INTO tid;
  UPDATE workflow_runs SET status = 'running', started_at = coalesce(started_at, now_at) WHERE id = j.run_id AND status = 'queued';
  PERFORM hagane_actions_status(j.id, now_at);
  PERFORM hagane_actions_bump(j.enterprise_id);
  RETURN QUERY SELECT tid, j.id, j.attempts + 1;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_delete_idle_runner(uuid, uuid, bigint, timestamptz);
DROP FUNCTION hagane_create_jit_runner(uuid, uuid, text, text, text[], bytea, timestamptz, timestamptz);
DROP FUNCTION hagane_runner_supply(uuid, uuid, text, text[], timestamptz);
DROP FUNCTION hagane_runner_demand(uuid, uuid, text, text[]);
DROP FUNCTION hagane_job_takeable(workflow_jobs);
ALTER TABLE runners DROP CONSTRAINT runners_jit_ephemeral, DROP COLUMN start_by, DROP COLUMN jit;
