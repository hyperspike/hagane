-- Packages, continued (R2, docs/design/registry.md): deleting them, tags
-- that can't move, agents' pushes, and what the pages show.

-- +goose Up
CREATE TABLE package_settings (
  repo_id        uuid PRIMARY KEY REFERENCES repos ON DELETE CASCADE,
  immutable_tags text[] NOT NULL CHECK (cardinality(immutable_tags) <= 20) -- patterns: * is any characters, ? one
);
ALTER TABLE package_settings ENABLE ROW LEVEL SECURITY; -- no policies: the functions are the way in

-- What names a manifest: an index.
CREATE INDEX package_manifests_children ON package_manifests USING gin (children);

-- Each of an index's manifests' platforms, such as linux/arm64/v8, or ''.
ALTER TABLE package_manifests ADD COLUMN platforms text[] NOT NULL DEFAULT '{}';

-- When people deleted the last image with a layer. It no longer counts, and
-- nobody can download it. But the storage registry has it until its collector
-- runs, so a push that was told it's there may name it for a day; then it
-- counts again.
ALTER TABLE package_blobs ADD COLUMN freed_at timestamptz;
DROP FUNCTION hagane_package_blob(uuid, text);
-- +goose StatementBegin
-- A layer's size; NULL when the repo doesn't have it, or the caller may
-- not know. One freed since then is there for those who may push.
CREATE FUNCTION hagane_package_blob(rid uuid, digest_ text, freed_since timestamptz) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT b.size FROM package_blobs b WHERE b.repo_id = rid AND b.digest = digest_ AND hagane_package_reads(rid)
    AND (b.freed_at IS NULL OR b.freed_at > freed_since AND coalesce('repo.packages.write' = ANY(hagane_request_repo_perms(rid)), false))
$$;

CREATE OR REPLACE FUNCTION hagane_package_bytes(rid uuid) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_package_writes(rid);
  RETURN (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid);
END $$;

CREATE OR REPLACE FUNCTION hagane_package_add_blob(rid uuid, digest_ text, size_ bigint, quota bigint, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_package_writes(rid);
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0)); -- two can't both take the last of the quota
  IF EXISTS (SELECT 1 FROM package_blobs b WHERE b.repo_id = rid AND b.digest = digest_ AND b.freed_at IS NULL) THEN
    RETURN true;
  END IF;
  IF hagane_package_bytes(rid) + size_ > quota THEN
    RETURN false;
  END IF;
  INSERT INTO package_blobs (repo_id, digest, size, created_at) VALUES (rid, digest_, size_, now_at)
  ON CONFLICT (repo_id, digest) DO UPDATE SET created_at = excluded.created_at, freed_at = NULL;
  RETURN true;
END $$;

CREATE OR REPLACE FUNCTION hagane_package_forget_blobs(now_at timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH d AS (
    DELETE FROM package_blobs b WHERE hagane_current_principal() IS NULL AND greatest(b.created_at, b.freed_at) < now_at - interval '1 day'
      AND NOT EXISTS (SELECT 1 FROM package_layers l JOIN packages p ON p.id = l.package_id
        WHERE l.layer_digest = b.digest AND p.repo_id = b.repo_id)
    RETURNING 1)
  SELECT count(*) FROM d
$$;
-- +goose StatementEnd

-- Deleted manifests are deleted from the storage registry an hour later, so
-- that none goes while it's being pushed again (hagane_package_check). A
-- purged repo's go at once.
DROP FUNCTION hagane_package_garbage(int, timestamptz);
ALTER TABLE package_garbage DROP COLUMN tried_at;
ALTER TABLE package_garbage ADD COLUMN due_at timestamptz NOT NULL DEFAULT '-infinity';
CREATE INDEX package_garbage_due ON package_garbage (due_at);

-- +goose StatementBegin
-- One due, locked: whoever pushes it again waits until this transaction has
-- deleted it.
CREATE FUNCTION hagane_package_garbage_next(now_at timestamptz) RETURNS TABLE (repo_id uuid, image text, digest text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT g.repo_id, g.image, g.digest FROM package_garbage g WHERE g.due_at <= now_at
    AND NOT EXISTS (SELECT 1 FROM packages p JOIN package_manifests m ON m.package_id = p.id AND m.digest = g.digest
      WHERE p.repo_id = g.repo_id AND p.image = g.image)
  ORDER BY g.due_at LIMIT 1 FOR UPDATE SKIP LOCKED;
END $$;

CREATE FUNCTION hagane_package_garbage_later(rid uuid, image_ text, digest_ text, due timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE package_garbage g SET due_at = due WHERE g.repo_id = rid AND g.image = image_ AND g.digest = digest_;
END $$;

-- An agent's run's token: its principal is the Actions bot, not an agent.
CREATE FUNCTION hagane_package_agent_run() RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM credentials c JOIN job_tasks t ON t.id = c.task_id JOIN workflow_jobs j ON j.id = t.job_id
    JOIN workflow_runs w ON w.id = j.run_id WHERE c.id = hagane_current_credential() AND w.trust = 'agent')
$$;

CREATE OR REPLACE FUNCTION hagane_package_writes(rid uuid) RETURNS void
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.packages.write' = ANY(hagane_request_repo_perms(rid)), false)
     OR NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL AND NOT r.importing AND NOT r.archived) THEN
    RAISE EXCEPTION 'you may not push packages to the repo' USING ERRCODE = 'insufficient_privilege';
  END IF;
END $$;

CREATE FUNCTION hagane_package_immutable(rid uuid, tag_ text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM package_settings s, unnest(s.immutable_tags) p WHERE s.repo_id = rid
    AND tag_ ~ ('^' || replace(replace(replace(p, '.', '\.'), '*', '.*'), '?', '.') || '$'))
$$;

-- Why tag_ can't be pointed at digest_: 'agent', it isn't one an agent may
-- set (a tag is what gets deployed, §4); 'immutable', it's elsewhere and
-- stays there; or '' when it can. approvable: an agent asks through the
-- API, where the server has a person approve it; an agent's run can't wait.
CREATE FUNCTION hagane_package_tag_refused(rid uuid, image_ text, tag_ text, digest_ text, approvable boolean) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF tag_ = '' THEN
    RETURN '';
  END IF;
  IF tag_ NOT LIKE 'agent-%' AND (hagane_package_agent_run() OR NOT approvable AND EXISTS (
      SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND p.kind = 'agent')) THEN
    RETURN 'agent';
  END IF;
  IF hagane_package_immutable(rid, tag_) AND EXISTS (SELECT 1 FROM packages p JOIN package_tags t ON t.package_id = p.id
      WHERE p.repo_id = rid AND p.image = image_ AND t.tag = tag_ AND t.digest <> digest_) THEN
    RETURN 'immutable';
  END IF;
  RETURN '';
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_package_check(uuid, text, text, bigint, text[], text[], bigint);
-- +goose StatementBegin
-- Why a manifest naming these can't be pushed: hagane_package_tag_refused's
-- reasons; 'blob' or 'manifest', one it names was never uploaded; 'quota',
-- it's new and past it; or '' when it can.
CREATE FUNCTION hagane_package_check(rid uuid, image_ text, digest_ text, size_ bigint, layers text[], children_ text[], tag_ text, quota bigint,
  now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE why text;
BEGIN
  PERFORM hagane_package_writes(rid);
  why := hagane_package_tag_refused(rid, image_, tag_, digest_, false);
  IF why <> '' THEN
    RETURN why;
  END IF;
  -- One that's here already may get another tag, whatever the quota.
  IF NOT EXISTS (SELECT 1 FROM packages p JOIN package_manifests m ON m.package_id = p.id AND m.digest = digest_
                 WHERE p.repo_id = rid AND p.image = image_) AND hagane_package_bytes(rid) + size_
      + (SELECT coalesce(sum(b.size), 0) FROM package_blobs b WHERE b.repo_id = rid AND b.digest = ANY(layers) AND b.freed_at IS NOT NULL) > quota THEN
    RETURN 'quota';
  END IF;
  IF EXISTS (SELECT 1 FROM unnest(layers) l WHERE NOT EXISTS (SELECT 1 FROM package_blobs b WHERE b.repo_id = rid AND b.digest = l
      AND (b.freed_at IS NULL OR b.freed_at > now_at - interval '1 day'))) THEN
    RETURN 'blob';
  END IF;
  IF EXISTS (SELECT 1 FROM unnest(children_) c WHERE NOT EXISTS (
      SELECT 1 FROM packages p JOIN package_manifests m ON m.package_id = p.id AND m.digest = c
      WHERE p.repo_id = rid AND p.image = image_)) THEN
    RETURN 'manifest';
  END IF;
  -- It was deleted: the storage registry keeps it until this push is over.
  UPDATE package_garbage g SET due_at = greatest(g.due_at, now_at + interval '1 hour')
  WHERE g.repo_id = rid AND g.image = image_ AND g.digest = digest_;
  RETURN '';
END $$;

-- +goose StatementEnd
DROP FUNCTION hagane_package_put(uuid, text, text, text, text, text, bigint, jsonb, text[], text[], text, bigint, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_package_put(rid uuid, image_ text, digest_ text, media text, artifact text, subject_ text, size_ bigint,
  notes jsonb, layers text[], children_ text[], platforms_ text[], tag_ text, quota bigint, now_at timestamptz)
RETURNS TABLE (refused text, published boolean, tagged boolean, previous text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pid uuid; me uuid := hagane_current_principal(); cred uuid := hagane_current_credential(); n int;
BEGIN
  published := false; tagged := false; previous := '';
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  refused := hagane_package_check(rid, image_, digest_, size_, layers, children_, tag_, quota, now_at);
  IF refused <> '' THEN
    RETURN NEXT;
    RETURN;
  END IF;
  DELETE FROM package_garbage g WHERE g.repo_id = rid AND g.image = image_ AND g.digest = digest_;
  INSERT INTO packages (repo_id, image, created_at) VALUES (rid, image_, now_at) ON CONFLICT DO NOTHING;
  -- Pushes to one package take turns, so previous is right.
  SELECT id INTO pid FROM packages p WHERE p.repo_id = rid AND p.image = image_ FOR NO KEY UPDATE;
  INSERT INTO package_manifests (package_id, digest, media_type, artifact_type, subject, size, annotations, children, platforms, pushed_by, on_behalf_of,
    credential_id, task_id, run_number, workflow, commit_sha, created_at)
  SELECT pid, digest_, media, artifact, subject_, size_, notes, children_, platforms_, me, (SELECT p.on_behalf_of FROM principals p WHERE p.id = me),
    cred, t.id, w.number, coalesce(w.workflow, ''), coalesce(w.sha, ''), now_at
  FROM (SELECT 1) one LEFT JOIN credentials c ON c.id = cred LEFT JOIN job_tasks t ON t.id = c.task_id
    LEFT JOIN workflow_jobs j ON j.id = t.job_id LEFT JOIN workflow_runs w ON w.id = j.run_id
  ON CONFLICT DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  published := n > 0;
  IF published THEN
    INSERT INTO package_layers (package_id, manifest_digest, layer_digest) SELECT DISTINCT pid, digest_, l FROM unnest(layers) l;
    UPDATE package_blobs b SET freed_at = NULL WHERE b.repo_id = rid AND b.digest = ANY(layers) AND b.freed_at IS NOT NULL;
  END IF;
  IF tag_ <> '' THEN
    SELECT x.tagged, x.previous INTO tagged, previous FROM hagane_package_move_tag(pid, tag_, digest_, now_at) x;
  END IF;
  RETURN NEXT;
END $$;

-- Points a tag at a manifest the package has. For the functions here, which
-- have checked that it may be.
CREATE FUNCTION hagane_package_move_tag(pid uuid, tag_ text, digest_ text, now_at timestamptz, OUT tagged boolean, OUT previous text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  previous := coalesce((SELECT t.digest FROM package_tags t WHERE t.package_id = pid AND t.tag = tag_), '');
  tagged := previous <> digest_;
  IF tagged THEN
    INSERT INTO package_tags AS t (package_id, tag, digest, moved_by, moved_at) VALUES (pid, tag_, digest_, hagane_current_principal(), now_at)
    ON CONFLICT (package_id, tag) DO UPDATE SET digest = excluded.digest, moved_by = excluded.moved_by, moved_at = excluded.moved_at;
  END IF;
END $$;

-- Points a tag at an image that's there, without a push. refused is
-- hagane_package_tag_refused's, or 'missing'.
CREATE FUNCTION hagane_package_point(rid uuid, image_ text, tag_ text, digest_ text, now_at timestamptz)
RETURNS TABLE (refused text, tagged boolean, previous text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pid uuid;
BEGIN
  PERFORM hagane_package_writes(rid);
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  tagged := false; previous := '';
  SELECT p.id INTO pid FROM packages p JOIN package_manifests m ON m.package_id = p.id AND m.digest = digest_
  WHERE p.repo_id = rid AND p.image = image_;
  refused := CASE WHEN pid IS NULL THEN 'missing' ELSE hagane_package_tag_refused(rid, image_, tag_, digest_, true) END;
  IF refused = '' THEN
    SELECT x.tagged, x.previous INTO tagged, previous FROM hagane_package_move_tag(pid, tag_, digest_, now_at) x;
  END IF;
  RETURN NEXT;
END $$;

CREATE FUNCTION hagane_package_deletes(rid uuid) RETURNS void
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.packages.delete' = ANY(hagane_request_repo_perms(rid)), false)
     OR NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL AND NOT r.importing AND NOT r.archived) THEN
    RAISE EXCEPTION 'you may not delete the repo''s packages' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND hagane_hold_covers(r.enterprise_id, r.org_id, r.id)) THEN
    RAISE EXCEPTION 'a legal hold covers the repository' USING ERRCODE = 'HGHLD';
  END IF;
END $$;

-- Deletes a tag, and gives what it named; '' when there's none. The image
-- stays.
CREATE FUNCTION hagane_package_untag(rid uuid, image_ text, tag_ text) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE was text;
BEGIN
  PERFORM hagane_package_deletes(rid);
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  DELETE FROM package_tags t USING packages p WHERE p.id = t.package_id AND p.repo_id = rid AND p.image = image_ AND t.tag = tag_
  RETURNING t.digest INTO was;
  RETURN coalesce(was, '');
END $$;

-- Deletes a manifest with its tags, and what only it kept: its platforms'
-- manifests and what refers to it, unless they have a tag or another index
-- names them. Layers only they had stop counting. digest_ '' deletes the whole package. refused: 'missing', or
-- 'index', one names it.
CREATE FUNCTION hagane_package_delete(rid uuid, image_ text, digest_ text, now_at timestamptz)
RETURNS TABLE (refused text, digests text[], tags text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pid uuid; more text[]; freed text[];
BEGIN
  PERFORM hagane_package_deletes(rid);
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  refused := ''; digests := '{}'; tags := '{}';
  SELECT p.id INTO pid FROM packages p WHERE p.repo_id = rid AND p.image = image_ FOR UPDATE;
  IF pid IS NULL OR digest_ <> '' AND NOT EXISTS (SELECT 1 FROM package_manifests m WHERE m.package_id = pid AND m.digest = digest_) THEN
    refused := 'missing';
  ELSIF digest_ <> '' AND EXISTS (SELECT 1 FROM package_manifests i WHERE i.package_id = pid AND i.children @> ARRAY[digest_]) THEN
    refused := 'index';
  END IF;
  IF refused <> '' THEN
    RETURN NEXT;
    RETURN;
  END IF;
  IF digest_ = '' THEN
    digests := ARRAY(SELECT m.digest FROM package_manifests m WHERE m.package_id = pid ORDER BY 1);
  ELSE
    digests := ARRAY[digest_];
    LOOP
      more := ARRAY(SELECT m.digest FROM package_manifests m WHERE m.package_id = pid AND m.digest <> ALL(digests)
        AND (m.subject = ANY(digests) OR m.digest IN (SELECT unnest(i.children) FROM package_manifests i WHERE i.package_id = pid AND i.digest = ANY(digests)))
        AND NOT EXISTS (SELECT 1 FROM package_tags t WHERE t.package_id = pid AND t.digest = m.digest)
        AND NOT EXISTS (SELECT 1 FROM package_manifests i WHERE i.package_id = pid AND i.children @> ARRAY[m.digest] AND i.digest <> ALL(digests)));
      EXIT WHEN cardinality(more) = 0;
      digests := digests || more;
    END LOOP;
  END IF;
  freed := ARRAY(SELECT DISTINCT l.layer_digest FROM package_layers l WHERE l.package_id = pid AND l.manifest_digest = ANY(digests));
  WITH d AS (DELETE FROM package_tags t WHERE t.package_id = pid AND t.digest = ANY(digests) RETURNING t.tag)
  SELECT coalesce(array_agg(d.tag ORDER BY d.tag), '{}') INTO tags FROM d;
  INSERT INTO package_garbage AS g (repo_id, image, digest, due_at) SELECT rid, image_, x, now_at + interval '1 hour' FROM unnest(digests) x
  ON CONFLICT (repo_id, image, digest) DO UPDATE SET due_at = excluded.due_at;
  DELETE FROM package_manifests m WHERE m.package_id = pid AND m.digest = ANY(digests);
  UPDATE package_blobs b SET freed_at = now_at WHERE b.repo_id = rid AND b.digest = ANY(freed) AND NOT EXISTS (
    SELECT 1 FROM package_layers l JOIN packages p ON p.id = l.package_id WHERE p.repo_id = rid AND l.layer_digest = b.digest);
  DELETE FROM packages p WHERE p.id = pid AND NOT EXISTS (SELECT 1 FROM package_manifests m WHERE m.package_id = pid);
  RETURN NEXT;
END $$;

-- The packages the caller may read, of one repo or of an org's: the last
-- changed first.
CREATE FUNCTION hagane_package_list(oid uuid, rid uuid, lim int, off int)
RETURNS TABLE (repo_id uuid, owner text, repo text, image text, tag_count bigint, latest_tag text, latest_digest text, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH mine AS MATERIALIZED (
    SELECT r.id, o.login, r.name FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE (r.id = rid OR rid IS NULL AND r.org_id = oid) AND EXISTS (SELECT 1 FROM packages p WHERE p.repo_id = r.id)
      AND hagane_package_reads(r.id))
  SELECT mine.id, mine.login, mine.name, p.image, (SELECT count(*) FROM package_tags t WHERE t.package_id = p.id),
    coalesce(l.tag, ''), coalesce(l.digest, ''), greatest(l.moved_at, m.created_at)
  FROM mine JOIN packages p ON p.repo_id = mine.id
  LEFT JOIN LATERAL (SELECT t.tag, t.digest, t.moved_at FROM package_tags t WHERE t.package_id = p.id ORDER BY t.moved_at DESC, t.tag DESC LIMIT 1) l ON true
  LEFT JOIN LATERAL (SELECT max(x.created_at) AS created_at FROM package_manifests x WHERE x.package_id = p.id) m ON true
  ORDER BY 8 DESC, mine.name, p.image LIMIT lim OFFSET off
$$;

-- A package's versions, the newest first: not an index's platforms, nor
-- what refers to another that's here. With digest_, that one, whatever it is. bytes
-- counts each of its layers, and its platforms', once.
CREATE FUNCTION hagane_package_versions(rid uuid, image_ text, digest_ text, lim int, off int)
RETURNS TABLE (digest text, media_type text, artifact_type text, subject text, bytes bigint, annotations jsonb, children text[], platforms text[], tags text[],
  pushed_by uuid, on_behalf_of uuid, run_number bigint, workflow text, commit_sha text, created_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH p AS MATERIALIZED (SELECT hagane_package_id(rid, image_) AS id),
  page AS MATERIALIZED (
    SELECT m.* FROM p JOIN package_manifests m ON m.package_id = p.id
    WHERE CASE WHEN digest_ <> '' THEN m.digest = digest_ ELSE NOT EXISTS (SELECT 1 FROM package_manifests o WHERE o.package_id = m.package_id AND o.digest = m.subject)
      AND NOT EXISTS (SELECT 1 FROM package_manifests i WHERE i.package_id = m.package_id AND i.children @> ARRAY[m.digest]) END
    ORDER BY m.created_at DESC, m.digest LIMIT lim OFFSET off)
  SELECT m.digest, m.media_type, m.artifact_type, m.subject,
    (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid AND b.digest IN (
      SELECT l.layer_digest FROM package_layers l WHERE l.package_id = m.package_id AND l.manifest_digest = ANY(m.children || m.digest))),
    m.annotations, m.children, m.platforms, ARRAY(SELECT t.tag FROM package_tags t WHERE t.package_id = m.package_id AND t.digest = m.digest ORDER BY t.moved_at DESC, t.tag),
    m.pushed_by, m.on_behalf_of, m.run_number, m.workflow, m.commit_sha, m.created_at
  FROM page m ORDER BY m.created_at DESC, m.digest
$$;

CREATE FUNCTION hagane_package_tag_list(rid uuid, image_ text, tag_ text, lim int, off int)
RETURNS TABLE (tag text, digest text, moved_by uuid, moved_at timestamptz, immutable boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH p AS MATERIALIZED (SELECT hagane_package_id(rid, image_) AS id)
  SELECT t.tag, t.digest, t.moved_by, t.moved_at, hagane_package_immutable(rid, t.tag)
  FROM p JOIN package_tags t ON t.package_id = p.id WHERE tag_ = '' OR t.tag = tag_
  ORDER BY t.moved_at DESC, t.tag LIMIT lim OFFSET off
$$;

CREATE FUNCTION hagane_package_settings(rid uuid) RETURNS TABLE (immutable_tags text[], used bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT s.immutable_tags FROM package_settings s WHERE s.repo_id = rid), '{}'),
    (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid)
  WHERE hagane_package_reads(rid)
$$;

CREATE FUNCTION hagane_package_set_settings(rid uuid, immutable text[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.settings.write' = ANY(hagane_request_repo_perms(rid)), false) THEN
    RAISE EXCEPTION 'you may not change the repo''s settings' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  INSERT INTO package_settings (repo_id, immutable_tags) VALUES (rid, immutable)
  ON CONFLICT (repo_id) DO UPDATE SET immutable_tags = excluded.immutable_tags;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_package_blob(uuid, text, timestamptz), hagane_package_garbage_next(timestamptz), hagane_package_garbage_later(uuid, text, text, timestamptz), hagane_package_agent_run(),
  hagane_package_immutable(uuid, text), hagane_package_tag_refused(uuid, text, text, text, boolean),
  hagane_package_check(uuid, text, text, bigint, text[], text[], text, bigint, timestamptz), hagane_package_move_tag(uuid, text, text, timestamptz), hagane_package_put(uuid, text, text, text, text, text, bigint, jsonb, text[], text[], text[], text, bigint, timestamptz),
  hagane_package_point(uuid, text, text, text, timestamptz), hagane_package_deletes(uuid), hagane_package_untag(uuid, text, text),
  hagane_package_delete(uuid, text, text, timestamptz), hagane_package_list(uuid, uuid, int, int), hagane_package_versions(uuid, text, text, int, int),
  hagane_package_tag_list(uuid, text, text, int, int), hagane_package_settings(uuid), hagane_package_set_settings(uuid, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_package_blob(uuid, text, timestamptz), hagane_package_garbage_next(timestamptz), hagane_package_garbage_later(uuid, text, text, timestamptz),
  hagane_package_check(uuid, text, text, bigint, text[], text[], text, bigint, timestamptz), hagane_package_put(uuid, text, text, text, text, text, bigint, jsonb, text[], text[], text[], text, bigint, timestamptz),
  hagane_package_point(uuid, text, text, text, timestamptz), hagane_package_untag(uuid, text, text),
  hagane_package_delete(uuid, text, text, timestamptz), hagane_package_list(uuid, uuid, int, int), hagane_package_versions(uuid, text, text, int, int),
  hagane_package_tag_list(uuid, text, text, int, int), hagane_package_settings(uuid), hagane_package_set_settings(uuid, text[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_package_set_settings(uuid, text[]);
DROP FUNCTION hagane_package_settings(uuid);
DROP FUNCTION hagane_package_tag_list(uuid, text, text, int, int);
DROP FUNCTION hagane_package_versions(uuid, text, text, int, int);
DROP FUNCTION hagane_package_list(uuid, uuid, int, int);
DROP FUNCTION hagane_package_delete(uuid, text, text, timestamptz);
DROP FUNCTION hagane_package_untag(uuid, text, text);
DROP FUNCTION hagane_package_deletes(uuid);
DROP FUNCTION hagane_package_point(uuid, text, text, text, timestamptz);
DROP FUNCTION hagane_package_put(uuid, text, text, text, text, text, bigint, jsonb, text[], text[], text[], text, bigint, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_package_put(rid uuid, image_ text, digest_ text, media text, artifact text, subject_ text, size_ bigint,
  notes jsonb, layers text[], children_ text[], tag_ text, quota bigint, now_at timestamptz)
RETURNS TABLE (refused text, published boolean, tagged boolean, previous text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pid uuid; me uuid := hagane_current_principal(); cred uuid := hagane_current_credential(); n int;
BEGIN
  published := false; tagged := false; previous := '';
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  refused := hagane_package_check(rid, image_, digest_, size_, layers, children_, quota);
  IF refused <> '' THEN
    RETURN NEXT;
    RETURN;
  END IF;
  INSERT INTO packages (repo_id, image, created_at) VALUES (rid, image_, now_at) ON CONFLICT DO NOTHING;
  -- Pushes to one package take turns, so previous is right.
  SELECT id INTO pid FROM packages p WHERE p.repo_id = rid AND p.image = image_ FOR NO KEY UPDATE;
  INSERT INTO package_manifests (package_id, digest, media_type, artifact_type, subject, size, annotations, children, pushed_by, on_behalf_of,
    credential_id, task_id, run_number, workflow, commit_sha, created_at)
  SELECT pid, digest_, media, artifact, subject_, size_, notes, children_, me, (SELECT p.on_behalf_of FROM principals p WHERE p.id = me),
    cred, t.id, w.number, coalesce(w.workflow, ''), coalesce(w.sha, ''), now_at
  FROM (SELECT 1) one LEFT JOIN credentials c ON c.id = cred LEFT JOIN job_tasks t ON t.id = c.task_id
    LEFT JOIN workflow_jobs j ON j.id = t.job_id LEFT JOIN workflow_runs w ON w.id = j.run_id
  ON CONFLICT DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  published := n > 0;
  IF published THEN
    INSERT INTO package_layers (package_id, manifest_digest, layer_digest) SELECT DISTINCT pid, digest_, l FROM unnest(layers) l;
  END IF;
  IF tag_ <> '' THEN
    previous := coalesce((SELECT t.digest FROM package_tags t WHERE t.package_id = pid AND t.tag = tag_), '');
    IF previous <> digest_ THEN
      tagged := true;
      INSERT INTO package_tags AS t (package_id, tag, digest, moved_by, moved_at) VALUES (pid, tag_, digest_, me, now_at)
      ON CONFLICT (package_id, tag) DO UPDATE SET digest = excluded.digest, moved_by = excluded.moved_by, moved_at = excluded.moved_at;
    END IF;
  END IF;
  RETURN NEXT;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_package_move_tag(uuid, text, text, timestamptz);
DROP FUNCTION hagane_package_check(uuid, text, text, bigint, text[], text[], text, bigint, timestamptz);
DROP FUNCTION hagane_package_tag_refused(uuid, text, text, text, boolean);
DROP FUNCTION hagane_package_immutable(uuid, text);
DROP FUNCTION hagane_package_agent_run();
DROP FUNCTION hagane_package_garbage_later(uuid, text, text, timestamptz);
DROP FUNCTION hagane_package_garbage_next(timestamptz);
DROP INDEX package_garbage_due;
ALTER TABLE package_garbage DROP COLUMN due_at;
ALTER TABLE package_garbage ADD COLUMN tried_at timestamptz;
-- +goose StatementBegin
CREATE FUNCTION hagane_package_check(rid uuid, image_ text, digest_ text, size_ bigint, layers text[], children_ text[], quota bigint) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_package_writes(rid);
  -- One that's here already may get another tag, whatever the quota.
  IF NOT EXISTS (SELECT 1 FROM packages p JOIN package_manifests m ON m.package_id = p.id AND m.digest = digest_
                 WHERE p.repo_id = rid AND p.image = image_) AND hagane_package_bytes(rid) + size_ > quota THEN
    RETURN 'quota';
  END IF;
  IF EXISTS (SELECT 1 FROM unnest(layers) l WHERE NOT EXISTS (SELECT 1 FROM package_blobs b WHERE b.repo_id = rid AND b.digest = l)) THEN
    RETURN 'blob';
  END IF;
  IF EXISTS (SELECT 1 FROM unnest(children_) c WHERE NOT EXISTS (
      SELECT 1 FROM packages p JOIN package_manifests m ON m.package_id = p.id AND m.digest = c
      WHERE p.repo_id = rid AND p.image = image_)) THEN
    RETURN 'manifest';
  END IF;
  RETURN '';
END $$;
CREATE FUNCTION hagane_package_garbage(lim int, now_at timestamptz) RETURNS TABLE (repo_id uuid, image text, digest text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY UPDATE package_garbage g SET tried_at = now_at
  WHERE (g.repo_id, g.image, g.digest) IN (SELECT x.repo_id, x.image, x.digest FROM package_garbage x
    ORDER BY x.tried_at NULLS FIRST LIMIT lim FOR UPDATE SKIP LOCKED)
  RETURNING g.repo_id, g.image, g.digest;
END $$;
CREATE OR REPLACE FUNCTION hagane_package_writes(rid uuid) RETURNS void
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.packages.write' = ANY(hagane_request_repo_perms(rid)), false)
     OR NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL AND NOT r.importing AND NOT r.archived)
     OR EXISTS (SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND p.kind = 'agent') THEN
    RAISE EXCEPTION 'you may not push packages to the repo' USING ERRCODE = 'insufficient_privilege';
  END IF;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_package_blob(uuid, text, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_package_blob(rid uuid, digest_ text) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT b.size FROM package_blobs b WHERE b.repo_id = rid AND b.digest = digest_ AND hagane_package_reads(rid)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_package_blob(uuid, text), hagane_package_put(uuid, text, text, text, text, text, bigint, jsonb, text[], text[], text, bigint, timestamptz), hagane_package_check(uuid, text, text, bigint, text[], text[], bigint), hagane_package_garbage(int, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_package_blob(uuid, text), hagane_package_put(uuid, text, text, text, text, text, bigint, jsonb, text[], text[], text, bigint, timestamptz), hagane_package_check(uuid, text, text, bigint, text[], text[], bigint), hagane_package_garbage(int, timestamptz) TO hagane_app;
DROP INDEX package_manifests_children;
DROP TABLE package_settings;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_package_bytes(rid uuid) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_package_writes(rid);
  RETURN (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid);
END $$;
CREATE OR REPLACE FUNCTION hagane_package_add_blob(rid uuid, digest_ text, size_ bigint, quota bigint, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_package_writes(rid);
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0)); -- two can't both take the last of the quota
  IF EXISTS (SELECT 1 FROM package_blobs b WHERE b.repo_id = rid AND b.digest = digest_) THEN
    RETURN true;
  END IF;
  IF hagane_package_bytes(rid) + size_ > quota THEN
    RETURN false;
  END IF;
  INSERT INTO package_blobs (repo_id, digest, size, created_at) VALUES (rid, digest_, size_, now_at) ON CONFLICT DO NOTHING;
  RETURN true;
END $$;
CREATE OR REPLACE FUNCTION hagane_package_forget_blobs(now_at timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH d AS (
    DELETE FROM package_blobs b WHERE hagane_current_principal() IS NULL AND b.created_at < now_at - interval '1 day'
      AND NOT EXISTS (SELECT 1 FROM package_layers l JOIN packages p ON p.id = l.package_id
        WHERE l.layer_digest = b.digest AND p.repo_id = b.repo_id)
    RETURNING 1)
  SELECT count(*) FROM d
$$;
-- +goose StatementEnd
DELETE FROM package_blobs WHERE freed_at IS NOT NULL;
ALTER TABLE package_blobs DROP COLUMN freed_at;
ALTER TABLE package_manifests DROP COLUMN platforms;
