-- +goose Up
-- S4 A7: schedules, workflow_dispatch, and disabling workflows
-- (docs/design/s4-actions.md §2, §3, §9).
--   - A run keeps its event's payload (github.event), which its tasks are
--     given: a dispatch's inputs, a pull request's number.
--   - workflow_settings disables a workflow of a repo: nothing triggers
--     it, schedules included.
--   - workflow_schedules are the default branch's on: schedule crons,
--     rebuilt by the trigger worker on each push to it; the worker fires
--     each when due, as the default branch's tip, for whoever pushed it.

ALTER TABLE workflow_runs ADD COLUMN event_payload jsonb NOT NULL DEFAULT '{}'
  CHECK (octet_length(event_payload::text) <= 65536);

CREATE TABLE workflow_settings (
  repo_id     uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  workflow    text NOT NULL CHECK (length(workflow) BETWEEN 1 AND 255),
  disabled_at timestamptz NOT NULL,
  disabled_by uuid REFERENCES principals(id) ON DELETE SET NULL,
  PRIMARY KEY (repo_id, workflow)
);
ALTER TABLE workflow_settings ENABLE ROW LEVEL SECURITY;
CREATE POLICY workflow_settings_read ON workflow_settings FOR SELECT TO hagane_app
  USING ('repo.actions.read' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT ON workflow_settings TO hagane_app;

CREATE TABLE workflow_schedules (
  id            bigserial PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  repo_id       uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  workflow      text NOT NULL,
  cron          text NOT NULL CHECK (length(cron) BETWEEN 1 AND 255),
  sha           text NOT NULL,
  actor_id      uuid REFERENCES principals(id) ON DELETE SET NULL,
  next_at       timestamptz NOT NULL,
  UNIQUE (repo_id, workflow, cron)
);
CREATE INDEX workflow_schedules_due ON workflow_schedules (next_at);
ALTER TABLE workflow_schedules ENABLE ROW LEVEL SECURITY;
CREATE POLICY workflow_schedules_read ON workflow_schedules FOR SELECT TO hagane_app
  USING ('repo.actions.read' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT ON workflow_schedules TO hagane_app;

-- Records run's event payload, as Enqueue adds it.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_run_payload(run bigint, payload jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_runs SET event_payload = payload WHERE id = run;
END $$;
-- +goose StatementEnd

-- The event payload of runner's task's run.
-- +goose StatementBegin
CREATE FUNCTION hagane_task_event(runner bigint, task bigint) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT w.event_payload FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id JOIN workflow_runs w ON w.id = j.run_id
          WHERE t.id = task AND t.runner_id = runner);
END $$;
-- +goose StatementEnd

-- The workflows of repo rid that are disabled, for the trigger worker.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_disabled(rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN coalesce((SELECT array_agg(workflow ORDER BY workflow) FROM workflow_settings WHERE repo_id = rid), '{}');
END $$;
-- +goose StatementEnd

-- Disables (or enables) workflow of repo rid, for someone with
-- repo.actions.write: whether it changed, or NULL when they may not.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_set_disabled(rid uuid, workflow_ text, disabled boolean, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  IF disabled THEN
    INSERT INTO workflow_settings (repo_id, workflow, disabled_at, disabled_by)
    VALUES (rid, workflow_, now_at, hagane_current_principal()) ON CONFLICT DO NOTHING;
  ELSE
    DELETE FROM workflow_settings WHERE repo_id = rid AND workflow = workflow_;
  END IF;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n > 0;
END $$;
-- +goose StatementEnd

-- Replaces repo rid's schedules with the default branch's at sha (pushed
-- by actor): (workflows[i], crons[i]) first due at nexts[i]. A schedule
-- that's kept keeps its next_at.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_schedules_set(rid uuid, sha_ text, actor uuid, workflows text[], crons text[], nexts timestamptz[])
RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM workflow_schedules s WHERE s.repo_id = rid
    AND NOT EXISTS (SELECT 1 FROM unnest(workflows, crons) AS x(w, c) WHERE x.w = s.workflow AND x.c = s.cron);
  INSERT INTO workflow_schedules (enterprise_id, repo_id, workflow, cron, sha, actor_id, next_at)
  SELECT r.enterprise_id, rid, x.w, x.c, sha_, actor, x.n FROM repos r, unnest(workflows, crons, nexts) AS x(w, c, n)
  WHERE r.id = rid
  ON CONFLICT (repo_id, workflow, cron) DO UPDATE SET sha = EXCLUDED.sha, actor_id = EXCLUDED.actor_id;
  SELECT count(*) INTO n FROM workflow_schedules WHERE repo_id = rid;
  RETURN n;
END $$;
-- +goose StatementEnd

-- Schedules due at now_at, of repos that are live: what firing one takes.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_schedules_due(now_at timestamptz, lim int)
RETURNS TABLE (id bigint, repo_id uuid, workflow text, cron text, sha text, actor_id uuid, actor_kind text, next_at timestamptz,
               gitdb_id bigint, default_branch text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT s.id, s.repo_id, s.workflow, s.cron, s.sha, s.actor_id, coalesce(p.kind, ''), s.next_at, r.gitdb_id, r.default_branch
  FROM workflow_schedules s JOIN repos r ON r.id = s.repo_id AND r.deleted_at IS NULL AND NOT r.archived
  LEFT JOIN principals p ON p.id = s.actor_id
  WHERE s.next_at <= now_at
    AND NOT EXISTS (SELECT 1 FROM workflow_settings w WHERE w.repo_id = s.repo_id AND w.workflow = s.workflow)
  ORDER BY s.next_at, s.id LIMIT lim;
END $$;
-- +goose StatementEnd

-- Moves schedule id from at (its next_at, as read) to next: false when
-- another server fired it first.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_schedule_claim(id_ bigint, at timestamptz, next timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_schedules SET next_at = next WHERE id = id_ AND next_at = at;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_run_payload(bigint, jsonb), hagane_task_event(bigint, bigint), hagane_actions_disabled(uuid),
  hagane_actions_set_disabled(uuid, text, boolean, timestamptz),
  hagane_actions_schedules_set(uuid, text, uuid, text[], text[], timestamptz[]), hagane_actions_schedules_due(timestamptz, int),
  hagane_actions_schedule_claim(bigint, timestamptz, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_run_payload(bigint, jsonb), hagane_task_event(bigint, bigint), hagane_actions_disabled(uuid),
  hagane_actions_set_disabled(uuid, text, boolean, timestamptz),
  hagane_actions_schedules_set(uuid, text, uuid, text[], text[], timestamptz[]), hagane_actions_schedules_due(timestamptz, int),
  hagane_actions_schedule_claim(bigint, timestamptz, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_schedule_claim(bigint, timestamptz, timestamptz);
DROP FUNCTION hagane_actions_schedules_due(timestamptz, int);
DROP FUNCTION hagane_actions_schedules_set(uuid, text, uuid, text[], text[], timestamptz[]);
DROP FUNCTION hagane_actions_set_disabled(uuid, text, boolean, timestamptz);
DROP FUNCTION hagane_actions_disabled(uuid);
DROP FUNCTION hagane_task_event(bigint, bigint);
DROP FUNCTION hagane_actions_run_payload(bigint, jsonb);
DROP TABLE workflow_schedules;
DROP TABLE workflow_settings;
ALTER TABLE workflow_runs DROP COLUMN event_payload;
