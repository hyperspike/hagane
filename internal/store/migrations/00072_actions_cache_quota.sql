-- +goose Up
-- S4 A9: the cache's quota holds between housekeeping rounds (design
-- §8.1). A commit evicts the repo's least recently used entries until the
-- new one fits, as GitHub's does; and chunks being uploaded, across a
-- repo's pending entries, are held to the quota too, so jobs can't park
-- bytes in reservations they never commit.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_cache_chunk(task bigint, cache bigint, start_ bigint, size_ bigint, key_ text, quota bigint)
RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c actions_caches; old bigint; pending bigint;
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
  SELECT h.size INTO old FROM cache_chunks h WHERE h.cache_id = c.id AND h.start = start_;
  SELECT coalesce(sum(h.size), 0) INTO pending FROM cache_chunks h JOIN actions_caches x ON x.id = h.cache_id
  WHERE x.repo_id = c.repo_id AND x.status = 'pending';
  IF pending - coalesce(old, 0) + size_ > quota THEN
    RETURN 'quota';
  END IF;
  INSERT INTO cache_chunks (cache_id, start, size, blob_key) VALUES (c.id, start_, size_, key_)
  ON CONFLICT (cache_id, start) DO UPDATE SET size = EXCLUDED.size, blob_key = EXCLUDED.blob_key;
  RETURN '';
END $$;
-- +goose StatementEnd

-- Commits task's pending entry at size bytes, once its chunks tile
-- [0, size) exactly ('no_cache' or 'gaps' otherwise), first evicting the
-- repo's least recently used committed entries until it fits quota bytes.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cache_commit_within(task bigint, cache bigint, size_ bigint, quota bigint, now_at timestamptz)
RETURNS TABLE (problem text, evicted int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c actions_caches; h cache_chunks; at bigint := 0; e int;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO c FROM actions_caches x WHERE x.id = cache AND x.task_id = task AND x.status = 'pending'
    AND EXISTS (SELECT 1 FROM job_tasks k WHERE k.id = task AND k.status = 'running') FOR UPDATE;
  IF NOT FOUND THEN
    RETURN QUERY SELECT 'no_cache'::text, 0;
    RETURN;
  END IF;
  IF c.size > 0 AND size_ <> c.size THEN
    RETURN QUERY SELECT 'gaps'::text, 0;
    RETURN;
  END IF;
  FOR h IN SELECT * FROM cache_chunks y WHERE y.cache_id = c.id ORDER BY y.start LOOP
    IF h.start <> at THEN
      RETURN QUERY SELECT 'gaps'::text, 0;
      RETURN;
    END IF;
    at := at + h.size;
  END LOOP;
  IF at <> size_ OR size_ = 0 THEN
    RETURN QUERY SELECT 'gaps'::text, 0;
    RETURN;
  END IF;
  -- Serialize a repo's commits, so two can't both fit by the same room.
  PERFORM pg_advisory_xact_lock(hashtextextended('actions_cache:' || c.repo_id::text, 0));
  -- Newest used first, a running total: what's past the room left goes.
  WITH ranked AS (
    SELECT x.id, sum(x.size) OVER (ORDER BY x.used_at DESC, x.id DESC) AS total
    FROM actions_caches x WHERE x.repo_id = c.repo_id AND x.status = 'committed'),
  gone AS (
    DELETE FROM actions_caches x WHERE x.id IN (SELECT r.id FROM ranked r WHERE r.total > quota - size_)
    RETURNING 1)
  SELECT count(*) INTO e FROM gone;
  UPDATE actions_caches x SET status = 'committed', size = size_, task_id = NULL, committed_at = now_at, used_at = now_at
  WHERE x.id = c.id;
  RETURN QUERY SELECT ''::text, e;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_cache_commit_within(bigint, bigint, bigint, bigint, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_commit_within(bigint, bigint, bigint, bigint, timestamptz) TO hagane_app;
DROP FUNCTION hagane_actions_cache_commit(bigint, bigint, bigint, timestamptz);

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_cache_chunk(task bigint, cache bigint, start_ bigint, size_ bigint, key_ text, quota bigint)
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
REVOKE ALL ON FUNCTION hagane_actions_cache_commit(bigint, bigint, bigint, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_commit(bigint, bigint, bigint, timestamptz) TO hagane_app;
DROP FUNCTION hagane_actions_cache_commit_within(bigint, bigint, bigint, bigint, timestamptz);
