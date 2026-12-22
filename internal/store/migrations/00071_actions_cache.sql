-- +goose Up
-- S4 A9: the Actions cache, served by Hagane (docs/design/s4-actions.md
-- §8.1), so the trust table decides what a job may restore, whichever
-- runner takes it. An entry is a repo's, at a ref and a tier: trusted for
-- runs of trust trusted and default, isolated for fork, untrusted and
-- agent. A run writes only at its own ref and tier, and reads its own,
-- then the trusted entries at its pull request's base, then at the
-- default branch. So no trusted run restores what an isolated one wrote.
-- An entry is reserved by a task, uploaded in chunks (the blob store
-- holds each, at its offset), committed once they tile it, and then never
-- changes. Housekeeping evicts the least recently used past a repo's
-- quota, and those unused for a while.

CREATE TABLE actions_caches (
  id            bigserial PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  org_id        uuid NOT NULL,
  repo_id       uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  ref           text NOT NULL CHECK (length(ref) BETWEEN 1 AND 1024),
  tier          text NOT NULL CHECK (tier IN ('trusted', 'isolated')),
  key           text NOT NULL CHECK (length(key) BETWEEN 1 AND 512),
  version       text NOT NULL CHECK (length(version) BETWEEN 1 AND 512),
  status        text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'committed')),
  task_id       bigint REFERENCES job_tasks(id) ON DELETE SET NULL,
  size          bigint NOT NULL DEFAULT 0 CHECK (size >= 0),
  created_at    timestamptz NOT NULL,
  committed_at  timestamptz,
  used_at       timestamptz NOT NULL,
  UNIQUE (repo_id, ref, tier, key, version)
);
CREATE INDEX actions_caches_used ON actions_caches (repo_id, used_at);
CREATE TABLE cache_chunks (
  cache_id bigint NOT NULL REFERENCES actions_caches(id) ON DELETE CASCADE,
  start    bigint NOT NULL CHECK (start >= 0),
  size     bigint NOT NULL CHECK (size > 0),
  blob_key text NOT NULL,
  PRIMARY KEY (cache_id, start)
);
-- No policies: only definers reach them.
ALTER TABLE actions_caches ENABLE ROW LEVEL SECURITY;
ALTER TABLE cache_chunks ENABLE ROW LEVEL SECURITY;
-- A chunk's blob outlives its row only in blob_garbage, as a block's.
CREATE TRIGGER cache_chunks_gone AFTER DELETE OR UPDATE OF blob_key ON cache_chunks
  FOR EACH ROW EXECUTE FUNCTION hagane_artifact_block_gone();

-- The running task's cache scope: where it writes (repo, ref, tier), and
-- where it reads, in order (refs and tiers, the first its own).
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cache_scope(task bigint)
RETURNS TABLE (enterprise_id uuid, org_id uuid, repo_id uuid, ref text, tier text, refs text[], tiers text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w record; base text; t text; rs text[]; ts text[];
BEGIN
  PERFORM hagane_worker_only();
  SELECT r.enterprise_id AS eid, r.org_id AS oid, r.id AS rid, r.default_branch, x.ref, x.trust, x.event, x.event_payload INTO w
  FROM job_tasks k JOIN workflow_jobs j ON j.id = k.job_id JOIN workflow_runs x ON x.id = j.run_id
  JOIN repos r ON r.id = x.repo_id AND r.deleted_at IS NULL
  WHERE k.id = task AND k.status = 'running';
  IF NOT FOUND THEN
    RETURN;
  END IF;
  t := CASE WHEN w.trust IN ('trusted', 'default') THEN 'trusted' ELSE 'isolated' END;
  rs := ARRAY[w.ref];
  ts := ARRAY[t];
  -- A pull request's base: Hagane writes the payload, from the pull.
  base := CASE WHEN w.event = 'pull_request' THEN coalesce(w.event_payload #>> '{pull_request,base,ref}', '') ELSE '' END;
  IF base <> '' AND NOT (rs[1] = 'refs/heads/' || base AND t = 'trusted') THEN
    rs := rs || ('refs/heads/' || base);
    ts := ts || 'trusted'::text;
  END IF;
  IF w.default_branch <> '' AND base IS DISTINCT FROM w.default_branch
     AND NOT (rs[1] = 'refs/heads/' || w.default_branch AND t = 'trusted') THEN
    rs := rs || ('refs/heads/' || w.default_branch);
    ts := ts || 'trusted'::text;
  END IF;
  RETURN QUERY SELECT w.eid, w.oid, w.rid, w.ref, t, rs, ts;
END $$;
-- +goose StatementEnd

-- The committed entry task may restore for keys and version: in its
-- scopes' order, each key exactly and then as a prefix, newest first.
-- Marks it used. No row when there's none (or no such task).
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cache_find(task bigint, keys text[], version_ text, now_at timestamptz)
RETURNS TABLE (id bigint, key text, size bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE s record; c actions_caches; i int; k text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO s FROM hagane_actions_cache_scope(task);
  IF s.repo_id IS NULL THEN
    RETURN;
  END IF;
  FOR i IN 1 .. cardinality(s.refs) LOOP
    FOREACH k IN ARRAY keys LOOP
      SELECT * INTO c FROM actions_caches x
      WHERE x.repo_id = s.repo_id AND x.ref = s.refs[i] AND x.tier = s.tiers[i] AND x.version = version_
        AND x.status = 'committed' AND x.key = k
      ORDER BY x.committed_at DESC, x.id DESC LIMIT 1;
      IF NOT FOUND THEN
        SELECT * INTO c FROM actions_caches x
        WHERE x.repo_id = s.repo_id AND x.ref = s.refs[i] AND x.tier = s.tiers[i] AND x.version = version_
          AND x.status = 'committed' AND starts_with(x.key, k)
        ORDER BY x.committed_at DESC, x.id DESC LIMIT 1;
      END IF;
      IF FOUND THEN
        UPDATE actions_caches x SET used_at = greatest(x.used_at, now_at) WHERE x.id = c.id;
        RETURN QUERY SELECT c.id, c.key, c.size;
        RETURN;
      END IF;
    END LOOP;
  END LOOP;
END $$;
-- +goose StatementEnd

-- Reserves key and version at task's ref and tier, for size bytes (0 when
-- the client doesn't say). 'exists' when it's there, committed or being
-- uploaded by a running task; one whose task has ended is taken over, its
-- chunks dropped. 'too_big' past quota bytes.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cache_reserve(task bigint, key_ text, version_ text, size_ bigint, quota bigint, now_at timestamptz)
RETURNS TABLE (id bigint, problem text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE s record; c actions_caches;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO s FROM hagane_actions_cache_scope(task);
  IF s.repo_id IS NULL THEN
    RETURN QUERY SELECT 0::bigint, 'no_task'::text;
    RETURN;
  END IF;
  IF size_ > quota THEN
    RETURN QUERY SELECT 0::bigint, 'too_big'::text;
    RETURN;
  END IF;
  SELECT * INTO c FROM actions_caches x WHERE x.repo_id = s.repo_id AND x.ref = s.ref AND x.tier = s.tier
    AND x.key = key_ AND x.version = version_ FOR UPDATE;
  IF FOUND AND (c.status = 'committed' OR EXISTS (SELECT 1 FROM job_tasks k WHERE k.id = c.task_id AND k.status = 'running')) THEN
    RETURN QUERY SELECT c.id, 'exists'::text;
    RETURN;
  END IF;
  IF FOUND THEN
    DELETE FROM cache_chunks h WHERE h.cache_id = c.id;
    UPDATE actions_caches x SET task_id = task, size = size_, created_at = now_at, used_at = now_at WHERE x.id = c.id;
    RETURN QUERY SELECT c.id, ''::text;
    RETURN;
  END IF;
  RETURN QUERY INSERT INTO actions_caches (enterprise_id, org_id, repo_id, ref, tier, key, version, task_id, size, created_at, used_at)
  VALUES (s.enterprise_id, s.org_id, s.repo_id, s.ref, s.tier, key_, version_, task, size_, now_at, now_at)
  ON CONFLICT DO NOTHING
  RETURNING actions_caches.id, ''::text;
  IF NOT FOUND THEN -- another task reserved it meanwhile
    RETURN QUERY SELECT 0::bigint, 'exists'::text;
  END IF;
END $$;
-- +goose StatementEnd

-- Records a chunk of task's pending entry, stored at key_ (a chunk it
-- replaces goes to blob_garbage). 'no_cache' when it isn't task's to
-- upload; 'range' past its reserved size, or quota bytes.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cache_chunk(task bigint, cache bigint, start_ bigint, size_ bigint, key_ text, quota bigint)
RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c actions_caches;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO c FROM actions_caches x WHERE x.id = cache AND x.task_id = task AND x.status = 'pending'
    AND EXISTS (SELECT 1 FROM job_tasks k WHERE k.id = task AND k.status = 'running') FOR UPDATE;
  IF NOT FOUND THEN
    RETURN 'no_cache';
  END IF;
  IF start_ < 0 OR size_ <= 0 OR start_ + size_ > coalesce(nullif(c.size, 0), quota) THEN
    RETURN 'range';
  END IF;
  INSERT INTO cache_chunks (cache_id, start, size, blob_key) VALUES (c.id, start_, size_, key_)
  ON CONFLICT (cache_id, start) DO UPDATE SET size = EXCLUDED.size, blob_key = EXCLUDED.blob_key;
  RETURN '';
END $$;
-- +goose StatementEnd

-- Commits task's pending entry at size bytes, once its chunks tile
-- [0, size) exactly: 'no_cache' or 'gaps' otherwise.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cache_commit(task bigint, cache bigint, size_ bigint, now_at timestamptz)
RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c actions_caches; h cache_chunks; at bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO c FROM actions_caches x WHERE x.id = cache AND x.task_id = task AND x.status = 'pending'
    AND EXISTS (SELECT 1 FROM job_tasks k WHERE k.id = task AND k.status = 'running') FOR UPDATE;
  IF NOT FOUND THEN
    RETURN 'no_cache';
  END IF;
  IF c.size > 0 AND size_ <> c.size THEN
    RETURN 'gaps';
  END IF;
  FOR h IN SELECT * FROM cache_chunks y WHERE y.cache_id = c.id ORDER BY y.start LOOP
    IF h.start <> at THEN
      RETURN 'gaps';
    END IF;
    at := at + h.size;
  END LOOP;
  IF at <> size_ OR size_ = 0 THEN
    RETURN 'gaps';
  END IF;
  UPDATE actions_caches x SET status = 'committed', size = size_, task_id = NULL, committed_at = now_at, used_at = now_at
  WHERE x.id = c.id;
  RETURN '';
END $$;
-- +goose StatementEnd

-- A committed entry task may restore: its size and chunks, in order.
-- No row when task may not read it.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cache_chunks(task bigint, cache bigint)
RETURNS TABLE (size bigint, starts bigint[], sizes bigint[], keys text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE s record;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO s FROM hagane_actions_cache_scope(task);
  IF s.repo_id IS NULL THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT c.size, array_agg(h.start ORDER BY h.start), array_agg(h.size ORDER BY h.start), array_agg(h.blob_key ORDER BY h.start)
  FROM actions_caches c JOIN cache_chunks h ON h.cache_id = c.id
  WHERE c.id = cache AND c.status = 'committed' AND c.repo_id = s.repo_id
    AND EXISTS (SELECT 1 FROM unnest(s.refs, s.tiers) AS u(ref, tier) WHERE u.ref = c.ref AND u.tier = c.tier)
  GROUP BY c.size;
END $$;
-- +goose StatementEnd

-- One round of the cache's housekeeping: pending entries whose task has
-- ended go, as do entries unused since unused_before, then each repo's
-- least recently used past quota bytes. At most lim of each.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cache_housekeep(quota bigint, unused_before timestamptz, lim int)
RETURNS TABLE (abandoned int, unused int, evicted int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE a int; u int; e int;
BEGIN
  PERFORM hagane_worker_only();
  WITH gone AS (
    DELETE FROM actions_caches c WHERE c.id IN (
      SELECT x.id FROM actions_caches x WHERE x.status = 'pending'
        AND NOT EXISTS (SELECT 1 FROM job_tasks k WHERE k.id = x.task_id AND k.status = 'running')
      ORDER BY x.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO a FROM gone;
  WITH gone AS (
    DELETE FROM actions_caches c WHERE c.id IN (
      SELECT x.id FROM actions_caches x WHERE x.status = 'committed' AND x.used_at < unused_before
      ORDER BY x.used_at, x.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO u FROM gone;
  -- Newest first, a repo's running total: what's past quota goes.
  WITH ranked AS (
    SELECT x.id, sum(x.size) OVER (PARTITION BY x.repo_id ORDER BY x.used_at DESC, x.id DESC) AS total
    FROM actions_caches x WHERE x.status = 'committed'),
  gone AS (
    DELETE FROM actions_caches c WHERE c.id IN (SELECT r.id FROM ranked r WHERE r.total > quota ORDER BY r.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO e FROM gone;
  RETURN QUERY SELECT a, u, e;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_cache_scope(bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_actions_cache_find(bigint, text[], text, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_actions_cache_reserve(bigint, text, text, bigint, bigint, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_actions_cache_chunk(bigint, bigint, bigint, bigint, text, bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_actions_cache_commit(bigint, bigint, bigint, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_actions_cache_chunks(bigint, bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_actions_cache_housekeep(bigint, timestamptz, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_scope(bigint) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_find(bigint, text[], text, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_reserve(bigint, text, text, bigint, bigint, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_chunk(bigint, bigint, bigint, bigint, text, bigint) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_commit(bigint, bigint, bigint, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_chunks(bigint, bigint) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_housekeep(bigint, timestamptz, int) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_cache_housekeep(bigint, timestamptz, int);
DROP FUNCTION hagane_actions_cache_chunks(bigint, bigint);
DROP FUNCTION hagane_actions_cache_commit(bigint, bigint, bigint, timestamptz);
DROP FUNCTION hagane_actions_cache_chunk(bigint, bigint, bigint, bigint, text, bigint);
DROP FUNCTION hagane_actions_cache_reserve(bigint, text, text, bigint, bigint, timestamptz);
DROP FUNCTION hagane_actions_cache_find(bigint, text[], text, timestamptz);
DROP FUNCTION hagane_actions_cache_scope(bigint);
DROP TABLE cache_chunks;
DROP TABLE actions_caches;
