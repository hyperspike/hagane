-- +goose Up
-- S4 A6: artifacts v4 (docs/design/s4-actions.md §8). An artifact is a
-- run attempt's, by name, uploaded by one task in blocks (the blob store
-- holds each), then committed in order and finalized. Jobs of the run
-- list and download them while their task runs; people read them through
-- the API with repo.actions.read. Each org has a quota, which the caller
-- passes. A task's runtime token, which the artifact client presents, is
-- stored by its hash only; that hash also keys its signed URLs, so both
-- end with the task.

ALTER TABLE job_tasks ADD COLUMN runtime_hash bytea UNIQUE;

CREATE TABLE workflow_artifacts (
  id            bigserial PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  org_id        uuid NOT NULL,
  repo_id       uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  run_id        bigint NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
  job_id        bigint NOT NULL REFERENCES workflow_jobs(id) ON DELETE CASCADE,
  attempt       int NOT NULL,
  task_id       bigint REFERENCES job_tasks(id) ON DELETE SET NULL,
  name          text NOT NULL CHECK (name ~ '^[^\\/":<>|*?\r\n]{1,255}$' AND name !~ '^\s|\s$'),
  status        text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'uploaded')),
  content_type  text NOT NULL DEFAULT 'application/zip' CHECK (content_type ~ '^[a-z0-9.+-]+/[a-z0-9.+-]+$' AND length(content_type) <= 127),
  size          bigint NOT NULL DEFAULT 0,
  blocks        text[] NOT NULL DEFAULT '{}',
  hash          text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL,
  finalized_at  timestamptz,
  expires_at    timestamptz NOT NULL,
  UNIQUE (run_id, attempt, name)
);
CREATE INDEX workflow_artifacts_org ON workflow_artifacts (org_id);
CREATE TABLE artifact_blocks (
  artifact_id bigint NOT NULL REFERENCES workflow_artifacts(id) ON DELETE CASCADE,
  block_id    text NOT NULL CHECK (length(block_id) BETWEEN 1 AND 128),
  size        bigint NOT NULL CHECK (size >= 0),
  blob_key    text NOT NULL,
  PRIMARY KEY (artifact_id, block_id)
);
ALTER TABLE workflow_artifacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE artifact_blocks ENABLE ROW LEVEL SECURITY;
CREATE POLICY workflow_artifacts_read ON workflow_artifacts FOR SELECT TO hagane_app
  USING ('repo.actions.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY artifact_blocks_read ON artifact_blocks FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM workflow_artifacts a WHERE a.id = artifact_id));
GRANT SELECT ON workflow_artifacts, artifact_blocks TO hagane_app;

-- The job of runner's task, or NULL.
-- +goose StatementBegin
CREATE FUNCTION hagane_runner_task_job(runner bigint, task bigint) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT job_id FROM job_tasks WHERE id = task AND runner_id = runner);
END $$;
-- +goose StatementEnd

-- Records runner's task's runtime token (its hash).
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_runtime_set(runner bigint, task bigint, hash bytea) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE job_tasks SET runtime_hash = hash WHERE id = task AND runner_id = runner;
END $$;
-- +goose StatementEnd

-- The running task a runtime token (by hash) or a signed URL (by task)
-- names, with what scopes its artifacts.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_runtime(hash bytea, task bigint)
RETURNS TABLE (task_id bigint, run_id bigint, job_id bigint, attempt int, repo_id uuid, org_id uuid, enterprise_id uuid, key bytea)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT t.id, j.run_id, j.id, w.attempt, w.repo_id, r.org_id, r.enterprise_id, t.runtime_hash
  FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id JOIN workflow_runs w ON w.id = j.run_id
  JOIN repos r ON r.id = w.repo_id AND r.deleted_at IS NULL
  WHERE t.status = 'running' AND t.runtime_hash IS NOT NULL
    AND (hash IS NOT NULL AND t.runtime_hash = hash OR hash IS NULL AND t.id = task);
END $$;
-- +goose StatementEnd

-- Makes task's artifact name in its run attempt, pending: again, for a
-- pending one of its own (its blocks dropped: stale lists their keys).
-- 'exists' when another task's, or an uploaded one, has the name.
-- +goose StatementBegin
CREATE FUNCTION hagane_artifact_create(task bigint, name_ text, ctype text, expires timestamptz, now_at timestamptz)
RETURNS TABLE (id bigint, problem text, stale text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t record; a workflow_artifacts; old text[];
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM hagane_actions_runtime(NULL, task);
  IF t.task_id IS NULL THEN
    RETURN QUERY SELECT 0::bigint, 'no_task'::text, '{}'::text[];
    RETURN;
  END IF;
  SELECT * INTO a FROM workflow_artifacts x WHERE x.run_id = t.run_id AND x.attempt = t.attempt AND x.name = name_ FOR UPDATE;
  IF FOUND AND (a.status = 'uploaded' OR a.task_id IS DISTINCT FROM task) THEN
    RETURN QUERY SELECT a.id, 'exists'::text, '{}'::text[];
    RETURN;
  END IF;
  IF FOUND THEN
    SELECT coalesce(array_agg(b.blob_key), '{}') INTO old FROM artifact_blocks b WHERE b.artifact_id = a.id;
    DELETE FROM artifact_blocks b WHERE b.artifact_id = a.id;
    UPDATE workflow_artifacts x SET size = 0, blocks = '{}', content_type = ctype, expires_at = expires WHERE x.id = a.id;
    RETURN QUERY SELECT a.id, ''::text, old;
    RETURN;
  END IF;
  RETURN QUERY INSERT INTO workflow_artifacts (enterprise_id, org_id, repo_id, run_id, job_id, attempt, task_id, name, content_type,
                                               created_at, expires_at)
  VALUES (t.enterprise_id, t.org_id, t.repo_id, t.run_id, t.job_id, t.attempt, task, name_, ctype, now_at, expires)
  RETURNING workflow_artifacts.id, ''::text, '{}'::text[];
END $$;
-- +goose StatementEnd

-- Records a block of task's pending artifact, stored at key: block_id_ ''
-- appends one (an upload without block ids). 'quota' when it would take
-- the org past quota bytes; stale is the key of a block it replaced.
-- +goose StatementBegin
CREATE FUNCTION hagane_artifact_block(task bigint, artifact bigint, block_id_ text, size_ bigint, key_ text, quota bigint)
RETURNS TABLE (problem text, stale text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE a workflow_artifacts; old artifact_blocks; used bigint; bid text := block_id_;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO a FROM workflow_artifacts x WHERE x.id = artifact AND x.task_id = task AND x.status = 'pending' FOR UPDATE;
  IF NOT FOUND THEN
    RETURN QUERY SELECT 'no_artifact'::text, ''::text;
    RETURN;
  END IF;
  IF bid = '' THEN
    bid := 'append-' || (cardinality(a.blocks) + 1);
  END IF;
  SELECT * INTO old FROM artifact_blocks b WHERE b.artifact_id = a.id AND b.block_id = bid;
  SELECT coalesce(sum(x.size), 0) INTO used FROM workflow_artifacts x WHERE x.org_id = a.org_id;
  IF used - coalesce(old.size, 0) + size_ > quota THEN
    RETURN QUERY SELECT 'quota'::text, ''::text;
    RETURN;
  END IF;
  INSERT INTO artifact_blocks (artifact_id, block_id, size, blob_key) VALUES (a.id, bid, size_, key_)
  ON CONFLICT (artifact_id, block_id) DO UPDATE SET size = EXCLUDED.size, blob_key = EXCLUDED.blob_key;
  UPDATE workflow_artifacts x SET size = x.size - coalesce(old.size, 0) + size_,
    blocks = CASE WHEN block_id_ = '' THEN x.blocks || bid ELSE x.blocks END WHERE x.id = a.id;
  RETURN QUERY SELECT ''::text, coalesce(old.blob_key, '');
END $$;
-- +goose StatementEnd

-- Commits the order of task's pending artifact's blocks. False when one
-- isn't there.
-- +goose StatementBegin
CREATE FUNCTION hagane_artifact_blocklist(task bigint, artifact bigint, ids text[]) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF NOT EXISTS (SELECT 1 FROM workflow_artifacts x WHERE x.id = artifact AND x.task_id = task AND x.status = 'pending')
     OR cardinality(ids) = 0 OR cardinality(ids) > 50000
     OR EXISTS (SELECT 1 FROM unnest(ids) i WHERE NOT EXISTS (SELECT 1 FROM artifact_blocks b WHERE b.artifact_id = artifact AND b.block_id = i)) THEN
    RETURN false;
  END IF;
  UPDATE workflow_artifacts SET blocks = ids WHERE id = artifact;
  RETURN true;
END $$;
-- +goose StatementEnd

-- The id of task's pending artifact name, in its run attempt, or NULL.
-- +goose StatementBegin
CREATE FUNCTION hagane_artifact_pending(task bigint, name_ text) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t record;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM hagane_actions_runtime(NULL, task);
  RETURN (SELECT a.id FROM workflow_artifacts a
          WHERE a.run_id = t.run_id AND a.attempt = t.attempt AND a.name = name_ AND a.task_id = task AND a.status = 'pending');
END $$;
-- +goose StatementEnd

-- Finalizes task's pending artifact: uploaded, its size its committed
-- blocks'. Its other blocks are dropped (stale). 'size' when size_ (if
-- not 0) isn't what was committed, 'empty' with nothing committed.
-- +goose StatementBegin
CREATE FUNCTION hagane_artifact_finalize(task bigint, artifact bigint, size_ bigint, hash_ text, now_at timestamptz)
RETURNS TABLE (problem text, stale text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE a workflow_artifacts; total bigint; old text[];
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO a FROM workflow_artifacts x WHERE x.id = artifact AND x.task_id = task AND x.status = 'pending' FOR UPDATE;
  IF NOT FOUND THEN
    RETURN QUERY SELECT 'no_artifact'::text, '{}'::text[];
    RETURN;
  END IF;
  IF cardinality(a.blocks) = 0 THEN
    RETURN QUERY SELECT 'empty'::text, '{}'::text[];
    RETURN;
  END IF;
  SELECT coalesce(sum(b.size), 0) INTO total FROM artifact_blocks b WHERE b.artifact_id = a.id AND b.block_id = ANY(a.blocks);
  IF size_ <> 0 AND size_ <> total THEN
    RETURN QUERY SELECT 'size'::text, '{}'::text[];
    RETURN;
  END IF;
  SELECT coalesce(array_agg(b.blob_key), '{}') INTO old FROM artifact_blocks b WHERE b.artifact_id = a.id AND NOT b.block_id = ANY(a.blocks);
  DELETE FROM artifact_blocks b WHERE b.artifact_id = a.id AND NOT b.block_id = ANY(a.blocks);
  UPDATE workflow_artifacts SET status = 'uploaded', size = total, hash = left(hash_, 128), finalized_at = now_at WHERE id = a.id;
  RETURN QUERY SELECT ''::text, old;
END $$;
-- +goose StatementEnd

-- The uploaded artifacts of task's run, the latest attempt's of each
-- name; by name or id when given; with their blocks' keys and sizes.
-- +goose StatementBegin
CREATE FUNCTION hagane_artifact_list(task bigint, name_ text, id_ bigint, now_at timestamptz)
RETURNS TABLE (id bigint, run_id bigint, job_id bigint, name text, size bigint, content_type text, created_at timestamptz, keys text[],
               sizes bigint[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t record;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM hagane_actions_runtime(NULL, task);
  RETURN QUERY SELECT x.id, x.run_id, x.job_id, x.name, x.size, x.content_type, x.created_at,
    (SELECT coalesce(array_agg(b.blob_key ORDER BY o.n), '{}') FROM unnest(x.blocks) WITH ORDINALITY o(bid, n)
       JOIN artifact_blocks b ON b.artifact_id = x.id AND b.block_id = o.bid),
    (SELECT coalesce(array_agg(b.size ORDER BY o.n), '{}') FROM unnest(x.blocks) WITH ORDINALITY o(bid, n)
       JOIN artifact_blocks b ON b.artifact_id = x.id AND b.block_id = o.bid)
  FROM (SELECT DISTINCT ON (a.name) a.* FROM workflow_artifacts a
        WHERE a.run_id = t.run_id AND a.status = 'uploaded' AND a.expires_at > now_at
        ORDER BY a.name, a.attempt DESC) x
  WHERE (name_ = '' OR x.name = name_) AND (id_ = 0 OR x.id = id_)
  ORDER BY x.id;
END $$;
-- +goose StatementEnd

-- Deletes the artifact name of task's run (the latest attempt's): its
-- id and its blocks' keys, or nothing.
-- +goose StatementBegin
CREATE FUNCTION hagane_artifact_delete(task bigint, name_ text)
RETURNS TABLE (id bigint, keys text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t record; aid bigint; ks text[];
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO t FROM hagane_actions_runtime(NULL, task);
  SELECT a.id INTO aid FROM workflow_artifacts a WHERE a.run_id = t.run_id AND a.name = name_ AND a.status = 'uploaded'
  ORDER BY a.attempt DESC LIMIT 1;
  IF aid IS NULL THEN
    RETURN;
  END IF;
  SELECT coalesce(array_agg(b.blob_key), '{}') INTO ks FROM artifact_blocks b WHERE b.artifact_id = aid;
  DELETE FROM workflow_artifacts WHERE workflow_artifacts.id = aid;
  RETURN QUERY SELECT aid, ks;
END $$;
-- +goose StatementEnd

-- Deletes artifact aid of repo rid, for someone with repo.actions.write:
-- its blocks' keys; NULL when the caller may not or there's none.
-- +goose StatementBegin
CREATE FUNCTION hagane_artifact_remove(rid uuid, aid bigint) RETURNS text[]
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE ks text[];
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN NULL;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM workflow_artifacts WHERE id = aid AND repo_id = rid AND status = 'uploaded') THEN
    RETURN NULL;
  END IF;
  SELECT coalesce(array_agg(b.blob_key), '{}') INTO ks FROM artifact_blocks b WHERE b.artifact_id = aid;
  DELETE FROM workflow_artifacts WHERE id = aid;
  RETURN ks;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_runner_task_job(bigint, bigint), hagane_actions_runtime_set(bigint, bigint, bytea), hagane_actions_runtime(bytea, bigint),
  hagane_artifact_create(bigint, text, text, timestamptz, timestamptz), hagane_artifact_block(bigint, bigint, text, bigint, text, bigint),
  hagane_artifact_blocklist(bigint, bigint, text[]), hagane_artifact_pending(bigint, text),
  hagane_artifact_finalize(bigint, bigint, bigint, text, timestamptz), hagane_artifact_list(bigint, text, bigint, timestamptz),
  hagane_artifact_delete(bigint, text), hagane_artifact_remove(uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_runner_task_job(bigint, bigint), hagane_actions_runtime_set(bigint, bigint, bytea), hagane_actions_runtime(bytea, bigint),
  hagane_artifact_create(bigint, text, text, timestamptz, timestamptz), hagane_artifact_block(bigint, bigint, text, bigint, text, bigint),
  hagane_artifact_blocklist(bigint, bigint, text[]), hagane_artifact_pending(bigint, text),
  hagane_artifact_finalize(bigint, bigint, bigint, text, timestamptz), hagane_artifact_list(bigint, text, bigint, timestamptz),
  hagane_artifact_delete(bigint, text), hagane_artifact_remove(uuid, bigint) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_artifact_remove(uuid, bigint);
DROP FUNCTION hagane_artifact_delete(bigint, text);
DROP FUNCTION hagane_artifact_list(bigint, text, bigint, timestamptz);
DROP FUNCTION hagane_artifact_finalize(bigint, bigint, bigint, text, timestamptz);
DROP FUNCTION hagane_artifact_pending(bigint, text);
DROP FUNCTION hagane_artifact_blocklist(bigint, bigint, text[]);
DROP FUNCTION hagane_artifact_block(bigint, bigint, text, bigint, text, bigint);
DROP FUNCTION hagane_artifact_create(bigint, text, text, timestamptz, timestamptz);
DROP FUNCTION hagane_actions_runtime(bytea, bigint);
DROP FUNCTION hagane_actions_runtime_set(bigint, bigint, bytea);
DROP FUNCTION hagane_runner_task_job(bigint, bigint);
DROP TABLE artifact_blocks;
DROP TABLE workflow_artifacts;
ALTER TABLE job_tasks DROP COLUMN runtime_hash;
