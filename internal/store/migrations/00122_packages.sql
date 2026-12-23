-- The OCI registry (docs/design/registry.md): what each repo's packages
-- are. The bytes are a private registry's (CNCF distribution), under the
-- repo's id; a manifest, a tag or a layer that isn't here doesn't exist,
-- whatever that one holds. The tables have no policies: the functions
-- below are the only way in, and check the request's permissions once.

-- +goose Up
CREATE TABLE packages (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id    uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  image      text NOT NULL CHECK (length(image) <= 200), -- below the repo's name; '' is the repo's own
  created_at timestamptz NOT NULL,
  UNIQUE (repo_id, image)
);

CREATE TABLE package_manifests (
  package_id    uuid NOT NULL REFERENCES packages ON DELETE CASCADE,
  digest        text NOT NULL CHECK (digest ~ '^sha256:[0-9a-f]{64}$'),
  media_type    text NOT NULL,
  artifact_type text NOT NULL DEFAULT '',
  subject       text NOT NULL DEFAULT '', -- the manifest this one refers to: a signature's, an SBOM's
  size          bigint NOT NULL CHECK (size >= 0),
  annotations   jsonb NOT NULL DEFAULT '{}',
  children      text[] NOT NULL DEFAULT '{}', -- an index's manifests
  -- Who pushed it first, as the server knows it. A run may be gone before
  -- its image is, so what it was is kept, not only its id.
  pushed_by     uuid REFERENCES principals ON DELETE SET NULL,
  on_behalf_of  uuid REFERENCES principals ON DELETE SET NULL,
  credential_id uuid,
  task_id       bigint REFERENCES job_tasks ON DELETE SET NULL,
  run_number    bigint,
  workflow      text NOT NULL DEFAULT '',
  commit_sha    text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL,
  PRIMARY KEY (package_id, digest)
);
CREATE INDEX package_manifests_subject ON package_manifests (package_id, subject, digest) WHERE subject <> '';
CREATE INDEX package_manifests_pushed_by ON package_manifests (pushed_by);
CREATE INDEX package_manifests_on_behalf_of ON package_manifests (on_behalf_of) WHERE on_behalf_of IS NOT NULL;
CREATE INDEX package_manifests_task ON package_manifests (task_id) WHERE task_id IS NOT NULL;

CREATE TABLE package_tags (
  package_id uuid NOT NULL REFERENCES packages ON DELETE CASCADE,
  tag        text COLLATE "C" NOT NULL CHECK (tag ~ '^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$'),
  digest     text NOT NULL,
  moved_by   uuid REFERENCES principals ON DELETE SET NULL,
  moved_at   timestamptz NOT NULL,
  PRIMARY KEY (package_id, tag),
  FOREIGN KEY (package_id, digest) REFERENCES package_manifests (package_id, digest)
);
CREATE INDEX package_tags_digest ON package_tags (package_id, digest);
CREATE INDEX package_tags_moved_by ON package_tags (moved_by);

-- A manifest's layers, and its config.
CREATE TABLE package_layers (
  package_id      uuid NOT NULL,
  manifest_digest text NOT NULL,
  layer_digest    text NOT NULL,
  PRIMARY KEY (package_id, manifest_digest, layer_digest),
  FOREIGN KEY (package_id, manifest_digest) REFERENCES package_manifests (package_id, digest) ON DELETE CASCADE
);
CREATE INDEX package_layers_layer ON package_layers (layer_digest);

-- What was uploaded to a repo, or mounted from another, once however many
-- of its images have it: the quota's count.
CREATE TABLE package_blobs (
  repo_id    uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  digest     text NOT NULL CHECK (digest ~ '^sha256:[0-9a-f]{64}$'),
  size       bigint NOT NULL CHECK (size >= 0),
  created_at timestamptz NOT NULL,
  PRIMARY KEY (repo_id, digest)
);

-- Manifests whose package is gone (its repo was purged), to delete from the
-- storage registry, whose collector keeps what's tagged there.
CREATE TABLE package_garbage (
  repo_id  uuid NOT NULL, -- no longer a repo's
  image    text NOT NULL,
  digest   text NOT NULL,
  tried_at timestamptz,
  PRIMARY KEY (repo_id, image, digest)
);

ALTER TABLE packages ENABLE ROW LEVEL SECURITY; -- no policies
ALTER TABLE package_manifests ENABLE ROW LEVEL SECURITY;
ALTER TABLE package_tags ENABLE ROW LEVEL SECURITY;
ALTER TABLE package_layers ENABLE ROW LEVEL SECURITY;
ALTER TABLE package_blobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE package_garbage ENABLE ROW LEVEL SECURITY;

-- A legal hold on the repo keeps its packages.
CREATE TRIGGER packages_held BEFORE DELETE ON packages FOR EACH ROW EXECUTE FUNCTION hagane_release_held();

-- The keys that sign the door's tokens for the storage registry.
ALTER TABLE signing_keys DROP CONSTRAINT signing_keys_purpose_check;
ALTER TABLE signing_keys ADD CONSTRAINT signing_keys_purpose_check CHECK (purpose IN ('hagane', 'actions', 'registry'));

-- /v2/ is the registry's. Whoever has the name already keeps it, and the
-- registry then needs a host of its own (HAGANE_REGISTRY_URL).
INSERT INTO namespaces (name, kind, owner_id) VALUES ('v2', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

-- +goose StatementBegin
-- A credential a registry token names, while it is still good, as
-- hagane_authenticate finds one by its secret. For the door, which has
-- verified the token.
CREATE FUNCTION hagane_registry_credential(cid uuid, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid, on_behalf_of uuid, on_behalf_login text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT a.credential_id, a.credential_kind, a.permissions, a.repo_ids, a.principal_id, a.login, a.kind, a.enterprise_id,
    a.on_behalf_of, a.on_behalf_login
  FROM credentials c, hagane_authenticate(c.secret_hash, at) a WHERE c.id = cid;
END $$;

CREATE FUNCTION hagane_package_reads(rid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce('repo.packages.read' = ANY(hagane_request_repo_perms(rid)), false)
    AND EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL AND NOT r.importing)
$$;

CREATE FUNCTION hagane_package_gone() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO package_garbage (repo_id, image, digest)
  SELECT OLD.repo_id, OLD.image, m.digest FROM package_manifests m WHERE m.package_id = OLD.id ON CONFLICT DO NOTHING;
  RETURN OLD;
END $$;

-- Some garbage, that not tried for longest first.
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

CREATE FUNCTION hagane_package_garbage_done(rid uuid, image_ text, digest_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM package_garbage g WHERE g.repo_id = rid AND g.image = image_ AND g.digest = digest_;
END $$;

-- Forgets layers no image names, a day after they came: for the operator,
-- before the storage registry's collector takes their bytes.
CREATE FUNCTION hagane_package_forget_blobs(now_at timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH d AS (
    DELETE FROM package_blobs b WHERE hagane_current_principal() IS NULL AND b.created_at < now_at - interval '1 day'
      AND NOT EXISTS (SELECT 1 FROM package_layers l JOIN packages p ON p.id = l.package_id
        WHERE l.layer_digest = b.digest AND p.repo_id = b.repo_id)
    RETURNING 1)
  SELECT count(*) FROM d
$$;

-- An agent may not push: a tag is what gets deployed (§4).
CREATE FUNCTION hagane_package_writes(rid uuid) RETURNS void
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.packages.write' = ANY(hagane_request_repo_perms(rid)), false)
     OR NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL AND NOT r.importing AND NOT r.archived)
     OR EXISTS (SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND p.kind = 'agent') THEN
    RAISE EXCEPTION 'you may not push packages to the repo' USING ERRCODE = 'insufficient_privilege';
  END IF;
END $$;

-- The package, for whoever may read it; NULL when there's none.
CREATE FUNCTION hagane_package_id(rid uuid, image_ text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id FROM packages p WHERE p.repo_id = rid AND p.image = image_ AND hagane_package_reads(rid)
$$;

-- The manifest a tag or a digest names.
CREATE FUNCTION hagane_package_find(rid uuid, image_ text, ref text) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH p AS MATERIALIZED (SELECT hagane_package_id(rid, image_) AS id)
  SELECT m.digest FROM p JOIN package_manifests m ON m.package_id = p.id
  WHERE m.digest = CASE WHEN ref LIKE 'sha256:%' THEN ref
    ELSE (SELECT t.digest FROM package_tags t WHERE t.package_id = p.id AND t.tag = ref) END
$$;

CREATE FUNCTION hagane_package_tags(rid uuid, image_ text, after text, lim int) RETURNS TABLE (tag text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH p AS MATERIALIZED (SELECT hagane_package_id(rid, image_) AS id)
  SELECT t.tag FROM p JOIN package_tags t ON t.package_id = p.id WHERE t.tag > after COLLATE "C" ORDER BY t.tag LIMIT lim
$$;

-- Clients read at most 4 MiB, so a page ends at 2 MiB of annotations too.
CREATE FUNCTION hagane_package_referrers(rid uuid, image_ text, of_ text, artifact text, after text, lim int)
RETURNS TABLE (digest text, media_type text, artifact_type text, size bigint, annotations jsonb, more boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH p AS MATERIALIZED (SELECT hagane_package_id(rid, image_) AS id),
  found AS (
    SELECT m.* FROM p JOIN package_manifests m ON m.package_id = p.id
    WHERE m.subject = of_ AND m.subject <> '' AND (artifact = '' OR m.artifact_type = artifact) AND m.digest > after
    ORDER BY m.digest LIMIT lim + 1),
  sized AS (
    SELECT f.digest, row_number() OVER w AS nth, sum(octet_length(f.annotations::text)) OVER w AS bytes, count(*) OVER () AS n
    FROM found f WINDOW w AS (ORDER BY f.digest)),
  page AS (SELECT s.digest, s.n FROM sized s WHERE s.nth <= lim AND (s.nth = 1 OR s.bytes <= 2097152))
  SELECT f.digest, f.media_type, f.artifact_type, f.size, f.annotations, page.n > (SELECT count(*) FROM page)
  FROM page JOIN found f ON f.digest = page.digest ORDER BY f.digest
$$;

-- A layer's size; NULL when the repo doesn't have it, or the caller may
-- not know.
CREATE FUNCTION hagane_package_blob(rid uuid, digest_ text) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT b.size FROM package_blobs b WHERE b.repo_id = rid AND b.digest = digest_ AND hagane_package_reads(rid)
$$;

CREATE FUNCTION hagane_package_bytes(rid uuid) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_package_writes(rid);
  RETURN (SELECT coalesce(sum(b.size), 0)::bigint FROM package_blobs b WHERE b.repo_id = rid)
    + (SELECT coalesce(sum(m.size), 0)::bigint FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid);
END $$;

-- Records a layer the storage registry now has in the repo; false when
-- it's past the quota, and the repo doesn't have it.
CREATE FUNCTION hagane_package_add_blob(rid uuid, digest_ text, size_ bigint, quota bigint, now_at timestamptz) RETURNS boolean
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

-- Why a manifest naming these can't be pushed: 'blob' or 'manifest', one
-- it names was never uploaded; 'quota', it's new and past it; or '' when
-- it can.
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

-- Records a manifest the storage registry now has, and points tag_ at it
-- unless that's ''. published: it's new here. tagged: the tag is new, or
-- moved from previous.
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
CREATE TRIGGER packages_gone BEFORE DELETE ON packages FOR EACH ROW EXECUTE FUNCTION hagane_package_gone();
REVOKE ALL ON FUNCTION hagane_registry_credential(uuid, timestamptz), hagane_package_gone(), hagane_package_forget_blobs(timestamptz),
  hagane_package_garbage(int, timestamptz), hagane_package_garbage_done(uuid, text, text), hagane_package_reads(uuid), hagane_package_writes(uuid),
  hagane_package_id(uuid, text), hagane_package_find(uuid, text, text), hagane_package_tags(uuid, text, text, int),
  hagane_package_referrers(uuid, text, text, text, text, int), hagane_package_blob(uuid, text), hagane_package_bytes(uuid),
  hagane_package_add_blob(uuid, text, bigint, bigint, timestamptz), hagane_package_check(uuid, text, text, bigint, text[], text[], bigint),
  hagane_package_put(uuid, text, text, text, text, text, bigint, jsonb, text[], text[], text, bigint, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_registry_credential(uuid, timestamptz), hagane_package_garbage(int, timestamptz), hagane_package_garbage_done(uuid, text, text),
  hagane_package_id(uuid, text), hagane_package_find(uuid, text, text), hagane_package_tags(uuid, text, text, int),
  hagane_package_referrers(uuid, text, text, text, text, int), hagane_package_blob(uuid, text), hagane_package_bytes(uuid),
  hagane_package_add_blob(uuid, text, bigint, bigint, timestamptz), hagane_package_check(uuid, text, text, bigint, text[], text[], bigint),
  hagane_package_put(uuid, text, text, text, text, text, bigint, jsonb, text[], text[], text, bigint, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_package_put(uuid, text, text, text, text, text, bigint, jsonb, text[], text[], text, bigint, timestamptz);
DROP FUNCTION hagane_package_check(uuid, text, text, bigint, text[], text[], bigint);
DROP FUNCTION hagane_package_add_blob(uuid, text, bigint, bigint, timestamptz);
DROP FUNCTION hagane_package_bytes(uuid);
DROP FUNCTION hagane_package_blob(uuid, text);
DROP FUNCTION hagane_package_referrers(uuid, text, text, text, text, int);
DROP FUNCTION hagane_package_tags(uuid, text, text, int);
DROP FUNCTION hagane_package_find(uuid, text, text);
DROP FUNCTION hagane_package_id(uuid, text);
DROP FUNCTION hagane_package_writes(uuid);
DROP FUNCTION hagane_package_reads(uuid);
DROP FUNCTION hagane_package_forget_blobs(timestamptz);
DROP FUNCTION hagane_package_garbage_done(uuid, text, text);
DROP FUNCTION hagane_package_garbage(int, timestamptz);
DROP FUNCTION hagane_registry_credential(uuid, timestamptz);
DELETE FROM namespaces WHERE name = 'v2' AND kind = 'reserved';
DELETE FROM signing_keys WHERE purpose = 'registry';
ALTER TABLE signing_keys DROP CONSTRAINT signing_keys_purpose_check;
ALTER TABLE signing_keys ADD CONSTRAINT signing_keys_purpose_check CHECK (purpose IN ('hagane', 'actions'));
DROP TABLE package_blobs;
DROP TABLE package_layers;
DROP TABLE package_tags;
DROP TABLE package_manifests;
DROP TABLE packages;
DROP TABLE package_garbage;
DROP FUNCTION hagane_package_gone();
