-- +goose Up
-- When a graph build started and last failed (S5, G6), and a repo's builds
-- for listGraphBranches and review tiers.
ALTER TABLE graph_builds ADD COLUMN started_at timestamptz, ADD COLUMN failed_at timestamptz;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_graph_queue(lim int, now_at timestamptz) RETURNS int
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
      not_before = excluded.not_before, attempts = 0, last_error = '', failed_at = NULL;
    GET DIAGNOSTICS k = ROW_COUNT;
    n := n + k;
    UPDATE graph_cursors SET seq = top WHERE enterprise_id = c.enterprise_id;
  END LOOP;
  RETURN n;
END $$;

CREATE OR REPLACE FUNCTION hagane_graph_claim(now_at timestamptz, lease interval)
RETURNS TABLE (repo_id uuid, org_id uuid, gitdb_id bigint, owner text, name text, branch text, commit_id text, attempts int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM graph_builds b USING repos r WHERE r.id = b.repo_id AND r.deleted_at IS NOT NULL;
  RETURN QUERY UPDATE graph_builds g SET leased_until = now_at + lease, attempts = g.attempts + 1, started_at = now_at
  FROM (SELECT b.repo_id, b.branch FROM graph_builds b
        WHERE b.not_before <= now_at AND (b.leased_until IS NULL OR b.leased_until < now_at)
        ORDER BY b.not_before LIMIT 1 FOR UPDATE SKIP LOCKED) x, repos r, orgs o
  WHERE g.repo_id = x.repo_id AND g.branch = x.branch AND r.id = g.repo_id AND o.id = r.org_id
  RETURNING g.repo_id, r.org_id, coalesce(r.gitdb_id, 0), o.login, r.name, g.branch, g.commit_id, g.attempts;
END $$;

CREATE OR REPLACE FUNCTION hagane_graph_done(rid uuid, branch_ text, commit_ text, err text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF err = '' THEN
    DELETE FROM graph_builds WHERE repo_id = rid AND branch = branch_ AND commit_id = commit_;
  ELSE
    UPDATE graph_builds SET leased_until = NULL, started_at = NULL, failed_at = now_at, last_error = left(err, 1000),
      not_before = CASE WHEN attempts >= 6 THEN 'infinity'::timestamptz
                        ELSE now_at + least(interval '1 hour', interval '30 seconds' * power(2, attempts - 1)) END
    WHERE repo_id = rid AND branch = branch_ AND commit_id = commit_;
  END IF;
  UPDATE graph_builds SET leased_until = NULL, started_at = NULL
  WHERE repo_id = rid AND branch = branch_ AND commit_id <> commit_;
END $$;

-- A repo's builds that aren't done: queued, building (leased) or failed.
-- Its callers have authorized reading the repo's code.
CREATE FUNCTION hagane_graph_builds_of(rid uuid, now_at timestamptz)
RETURNS TABLE (branch text, commit_id text, state text, attempts int, last_error text, queued_at timestamptz,
               started_at timestamptz, failed_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT b.branch, b.commit_id,
    CASE WHEN b.leased_until IS NOT NULL AND b.leased_until >= now_at THEN 'building'
         WHEN b.failed_at IS NOT NULL THEN 'failed' ELSE 'queued' END,
    b.attempts, b.last_error, b.queued_at,
    CASE WHEN b.leased_until IS NOT NULL AND b.leased_until >= now_at THEN b.started_at END, b.failed_at
  FROM graph_builds b WHERE b.repo_id = rid ORDER BY b.branch
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_graph_builds_of(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_graph_builds_of(uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_graph_builds_of(uuid, timestamptz);
ALTER TABLE graph_builds DROP COLUMN started_at, DROP COLUMN failed_at;
