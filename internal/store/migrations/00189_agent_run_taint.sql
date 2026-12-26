-- +goose Up
-- The trust boundary's run state (security-signals.md §6), moved from
-- Valkey into Postgres: what must stay true lives here (caching.md, rule
-- 1). In Valkey, a run that read during an outage came out looking clean,
-- and its wide writes went through. A run is its state for a day from its
-- last change: whether it read untrusted content, whose non-public data it
-- read, and which repos it called. Only the worker's functions below touch
-- these tables, apart from any request's transaction, so a refused call's
-- rollback keeps what led to it.
CREATE TABLE agent_runs (
  run          text PRIMARY KEY,
  principal_id uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  untrusted    text NOT NULL DEFAULT '',
  updated_at   timestamptz NOT NULL
);
CREATE INDEX agent_runs_updated ON agent_runs (updated_at);

CREATE TABLE agent_run_private (
  run   text NOT NULL REFERENCES agent_runs ON DELETE CASCADE,
  owner uuid NOT NULL,
  what  text NOT NULL,
  PRIMARY KEY (run, owner)
);

CREATE TABLE agent_run_repos (
  run  text NOT NULL REFERENCES agent_runs ON DELETE CASCADE,
  repo uuid NOT NULL,
  PRIMARY KEY (run, repo)
);

ALTER TABLE agent_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_run_private ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_run_repos ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- An agent's call begins in run run_ (of agent pid), on repo_ (NULL for
-- none): the run's state, a day old at most, with repo_ counted among its
-- repos unless that would make more than lim (0: no limit), when refused
-- is true and it isn't counted. The run's row is locked, so a run's
-- concurrent calls count in turn.
CREATE FUNCTION hagane_taint_enter(run_ text, pid uuid, repo_ uuid, lim int, at_ timestamptz, ttl interval)
RETURNS TABLE (refused boolean, repos int, untrusted text, private jsonb)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r agent_runs;
  n int;
  no boolean := false;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM agent_runs a WHERE a.run = run_ AND a.updated_at < at_ - ttl;
  INSERT INTO agent_runs (run, principal_id, updated_at) VALUES (run_, pid, at_) ON CONFLICT (run) DO NOTHING;
  SELECT * INTO r FROM agent_runs a WHERE a.run = run_ FOR UPDATE;
  SELECT count(*) INTO n FROM agent_run_repos x WHERE x.run = run_;
  IF repo_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM agent_run_repos x WHERE x.run = run_ AND x.repo = repo_) THEN
    IF lim > 0 AND n >= lim THEN
      no := true;
    ELSE
      INSERT INTO agent_run_repos (run, repo) VALUES (run_, repo_);
      UPDATE agent_runs a SET updated_at = at_ WHERE a.run = run_;
      n := n + 1;
    END IF;
  END IF;
  RETURN QUERY SELECT no, n, r.untrusted,
    coalesce((SELECT jsonb_object_agg(p.owner::text, p.what) FROM agent_run_private p WHERE p.run = run_), '{}'::jsonb);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Records that run run_ read untrusted content (why, when not '') or
-- owner_'s non-public data (what of theirs, when owner_ isn't NULL). The
-- first of each is kept.
CREATE FUNCTION hagane_taint_mark(run_ text, pid uuid, why text, owner_ uuid, what_ text, at_ timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO agent_runs (run, principal_id, updated_at) VALUES (run_, pid, at_)
  ON CONFLICT (run) DO UPDATE SET updated_at = excluded.updated_at;
  IF why <> '' THEN
    UPDATE agent_runs a SET untrusted = why WHERE a.run = run_ AND a.untrusted = '';
  END IF;
  IF owner_ IS NOT NULL THEN
    INSERT INTO agent_run_private (run, owner, what) VALUES (run_, owner_, what_) ON CONFLICT DO NOTHING;
  END IF;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Drops runs unchanged since before; returns how many.
CREATE FUNCTION hagane_taint_sweep(before timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  n bigint;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM agent_runs a WHERE a.updated_at < before;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_taint_enter(text, uuid, uuid, int, timestamptz, interval),
  hagane_taint_mark(text, uuid, text, uuid, text, timestamptz), hagane_taint_sweep(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_taint_enter(text, uuid, uuid, int, timestamptz, interval),
  hagane_taint_mark(text, uuid, text, uuid, text, timestamptz), hagane_taint_sweep(timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_taint_sweep(timestamptz);
DROP FUNCTION hagane_taint_mark(text, uuid, text, uuid, text, timestamptz);
DROP FUNCTION hagane_taint_enter(text, uuid, uuid, int, timestamptz, interval);
DROP TABLE agent_run_repos;
DROP TABLE agent_run_private;
DROP TABLE agent_runs;
