-- +goose Up
-- The code graph's builds (S5, G5; docs/design/s5-graph.md). The builder
-- follows the outbox's push events from a cursor per enterprise and keeps
-- one row per branch still to build: its newest commit, or '' when the
-- branch is gone and its graph is to be dropped. A newer push replaces the
-- row's commit, so a run of pushes builds once. A failed build is tried
-- again with backoff, and after six failures waits for the next push.
CREATE TABLE graph_cursors (
  enterprise_id uuid PRIMARY KEY REFERENCES enterprises ON DELETE CASCADE,
  seq           bigint NOT NULL
);
ALTER TABLE graph_cursors ENABLE ROW LEVEL SECURITY;

CREATE TABLE graph_builds (
  repo_id      uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  branch       text NOT NULL,
  commit_id    text NOT NULL,
  queued_at    timestamptz NOT NULL,
  not_before   timestamptz NOT NULL,
  leased_until timestamptz,
  attempts     int NOT NULL DEFAULT 0,
  last_error   text NOT NULL DEFAULT '',
  PRIMARY KEY (repo_id, branch)
);
CREATE INDEX graph_builds_due ON graph_builds (not_before);
ALTER TABLE graph_builds ENABLE ROW LEVEL SECURITY;

-- Queues the branch pushes after each enterprise's cursor, up to lim
-- events an enterprise, and returns how many builds were queued. The first
-- run starts from each enterprise's first event, so branches pushed before
-- the builder existed are built too.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_queue(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c record; top bigint; k int; n int := 0;
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO graph_cursors (enterprise_id, seq) SELECT e.id, 0 FROM enterprises e ON CONFLICT DO NOTHING;
  FOR c IN SELECT g.enterprise_id, g.seq FROM graph_cursors g ORDER BY g.enterprise_id FOR UPDATE SKIP LOCKED LOOP
    SELECT max(x.seq) INTO top FROM (
      SELECT v.seq FROM events v WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq ORDER BY v.seq LIMIT lim) x;
    CONTINUE WHEN top IS NULL;
    INSERT INTO graph_builds AS g (repo_id, branch, commit_id, queued_at, not_before)
    SELECT DISTINCT ON (v.repo_id, v.payload->>'ref') v.repo_id, substr(v.payload->>'ref', 12),
      CASE WHEN v.type = 'push.deleted' THEN '' ELSE coalesce(v.payload->>'after', '') END, now_at, now_at
    FROM events v JOIN repos r ON r.id = v.repo_id AND r.deleted_at IS NULL
    WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq AND v.seq <= top
      AND v.type IN ('push.created', 'push.updated', 'push.deleted') AND left(v.payload->>'ref', 11) = 'refs/heads/'
    ORDER BY v.repo_id, v.payload->>'ref', v.seq DESC
    ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, queued_at = excluded.queued_at,
      not_before = excluded.not_before, attempts = 0, last_error = '';
    GET DIAGNOSTICS k = ROW_COUNT;
    n := n + k;
    UPDATE graph_cursors SET seq = top WHERE enterprise_id = c.enterprise_id;
  END LOOP;
  RETURN n;
END $$;

-- Claims the build due first, leasing it for lease. A deleted repo's
-- builds go first.
CREATE FUNCTION hagane_graph_claim(now_at timestamptz, lease interval)
RETURNS TABLE (repo_id uuid, org_id uuid, gitdb_id bigint, owner text, name text, branch text, commit_id text, attempts int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM graph_builds b USING repos r WHERE r.id = b.repo_id AND r.deleted_at IS NOT NULL;
  RETURN QUERY UPDATE graph_builds g SET leased_until = now_at + lease, attempts = g.attempts + 1
  FROM (SELECT b.repo_id, b.branch FROM graph_builds b
        WHERE b.not_before <= now_at AND (b.leased_until IS NULL OR b.leased_until < now_at)
        ORDER BY b.not_before LIMIT 1 FOR UPDATE SKIP LOCKED) x, repos r, orgs o
  WHERE g.repo_id = x.repo_id AND g.branch = x.branch AND r.id = g.repo_id AND o.id = r.org_id
  RETURNING g.repo_id, r.org_id, coalesce(r.gitdb_id, 0), o.login, r.name, g.branch, g.commit_id, g.attempts;
END $$;

-- Records a claimed build's outcome: done, or failed with err. A push
-- since the claim keeps the row, to build the newer commit at once.
CREATE FUNCTION hagane_graph_done(rid uuid, branch_ text, commit_ text, err text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF err = '' THEN
    DELETE FROM graph_builds WHERE repo_id = rid AND branch = branch_ AND commit_id = commit_;
  ELSE
    UPDATE graph_builds SET leased_until = NULL, last_error = left(err, 1000),
      not_before = CASE WHEN attempts >= 6 THEN 'infinity'::timestamptz
                        ELSE now_at + least(interval '1 hour', interval '30 seconds' * power(2, attempts - 1)) END
    WHERE repo_id = rid AND branch = branch_ AND commit_id = commit_;
  END IF;
  UPDATE graph_builds SET leased_until = NULL WHERE repo_id = rid AND branch = branch_ AND commit_id <> commit_;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_graph_queue(int, timestamptz), hagane_graph_claim(timestamptz, interval),
  hagane_graph_done(uuid, text, text, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_graph_queue(int, timestamptz), hagane_graph_claim(timestamptz, interval),
  hagane_graph_done(uuid, text, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_graph_done(uuid, text, text, text, timestamptz);
DROP FUNCTION hagane_graph_claim(timestamptz, interval);
DROP FUNCTION hagane_graph_queue(int, timestamptz);
DROP TABLE graph_builds;
DROP TABLE graph_cursors;
