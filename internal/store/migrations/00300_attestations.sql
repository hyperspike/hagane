-- Signed attestations (docs/design/attestations.md): SLSA provenance that
-- Hagane writes from its own records for what jobs and agents push, and
-- what jobs ask it to attest, signed with a key of Hagane's own and kept
-- as Sigstore bundles, here and as OCI referrers of the image. The tables
-- have no policies: the functions below are the only way in.

-- +goose Up
-- Every key that ever signed, published until it's revoked. A database
-- key's private half is sealed with the secret store; a file's
-- (HAGANE_ATTEST_KEY) is never here.
CREATE TABLE attestation_keys (
  key_id      text PRIMARY KEY CHECK (key_id ~ '^[0-9a-f]{64}$'), -- sha256 of the SPKI DER
  public_key  bytea NOT NULL,                                       -- SPKI DER
  private_key text,                                                 -- sealed PKCS #8 DER, base64
  source      text NOT NULL CHECK (source IN ('database', 'file')),
  created_at  timestamptz NOT NULL,
  retired_at  timestamptz, -- no longer signs, still published
  revoked_at  timestamptz, -- no longer published
  CHECK (source = 'database' OR private_key IS NULL)
);

CREATE TABLE attestations (
  id             bigserial PRIMARY KEY,
  repo_id        uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  image          text NOT NULL DEFAULT '',
  subject_name   text NOT NULL CHECK (length(subject_name) BETWEEN 1 AND 1024),
  subject_digest text NOT NULL CHECK (subject_digest ~ '^sha256:[0-9a-f]{64}$'),
  predicate_type text NOT NULL CHECK (length(predicate_type) BETWEEN 1 AND 512),
  source         text NOT NULL CHECK (source IN ('push', 'job')),
  state          text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'signed', 'dropped')),
  to_registry    boolean NOT NULL DEFAULT false, -- stored as the image's referrer too
  -- What Hagane knew when it was asked: the run, the job, the runner, who
  -- pushed and for whom. A run may go before its image, so it's copied.
  facts          jsonb NOT NULL,
  predicate      jsonb, -- a job's own, for a predicate type that isn't provenance
  bundle         bytea,
  key_id         text,
  referrer       text NOT NULL DEFAULT '', -- the referrer manifest's digest
  tries          int NOT NULL DEFAULT 0,
  next_at        timestamptz NOT NULL,
  error          text NOT NULL DEFAULT '' CHECK (length(error) <= 2048),
  task_id        bigint REFERENCES job_tasks ON DELETE SET NULL,
  created_by     uuid REFERENCES principals ON DELETE SET NULL,
  created_at     timestamptz NOT NULL,
  signed_at      timestamptz,
  CHECK (octet_length(predicate::text) <= 1048576)
);
-- A push's provenance is its first push's.
CREATE UNIQUE INDEX attestations_push ON attestations (repo_id, image, subject_digest) WHERE source = 'push';
CREATE INDEX attestations_subject ON attestations (repo_id, subject_digest, id);
CREATE INDEX attestations_due ON attestations (next_at) WHERE state = 'pending';
CREATE INDEX attestations_task ON attestations (task_id) WHERE task_id IS NOT NULL;
CREATE INDEX attestations_created_by ON attestations (created_by) WHERE created_by IS NOT NULL;

ALTER TABLE attestation_keys ENABLE ROW LEVEL SECURITY; -- no policies
ALTER TABLE attestations ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- A principal as provenance names it, with whom it acts for.
CREATE FUNCTION hagane_attest_who(p uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_strip_nulls(jsonb_build_object('id', x.id, 'login', x.login, 'kind', x.kind,
    'on_behalf_of', (SELECT jsonb_build_object('id', b.id, 'login', b.login, 'kind', b.kind) FROM principals b WHERE b.id = x.on_behalf_of)))
  FROM principals x WHERE x.id = p
$$;

-- What Hagane knows of the request now: its repo, its principal and
-- credential, and for a job's token the run, the job and the runner.
CREATE FUNCTION hagane_attest_facts(rid uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_strip_nulls(jsonb_build_object(
    'repository', jsonb_build_object('id', r.id, 'owner', coalesce(o.login, ''), 'name', r.name),
    'pushed_by', hagane_attest_who(hagane_current_principal()),
    'credential_id', hagane_current_credential(),
    'run', (SELECT jsonb_build_object('id', w.id, 'number', w.number, 'attempt', t.attempt, 'workflow', w.workflow, 'event', w.event,
        'ref', w.ref, 'sha', w.sha, 'source_sha', w.source_sha, 'trust', w.trust, 'job', j.job_key, 'job_name', j.name, 'task_id', t.id,
        'started_at', t.started_at, 'actor', hagane_attest_who(w.actor_id),
        'runner', jsonb_build_object('id', rn.id, 'name', rn.name, 'labels', to_jsonb(rn.labels)))
      FROM credentials c JOIN job_tasks t ON t.id = c.task_id JOIN workflow_jobs j ON j.id = t.job_id
        JOIN workflow_runs w ON w.id = j.run_id LEFT JOIN runners rn ON rn.id = t.runner_id
      WHERE c.id = hagane_current_credential())))
  FROM repos r LEFT JOIN orgs o ON o.id = r.org_id WHERE r.id = rid
$$;

-- After a push (hagane_package_put, in its transaction): a pending
-- provenance attestation for the manifest when a job's token or an agent
-- pushed it, and it refers to nothing. The id, or NULL when it gets none.
CREATE FUNCTION hagane_attest_push(rid uuid, image_ text, digest_ text, name_ text, now_at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE cred uuid := hagane_current_credential(); id_ bigint; task bigint;
BEGIN
  PERFORM hagane_package_writes(rid);
  IF NOT EXISTS (SELECT 1 FROM packages p JOIN package_manifests m ON m.package_id = p.id
      WHERE p.repo_id = rid AND p.image = image_ AND m.digest = digest_ AND m.subject = '' AND m.credential_id IS NOT DISTINCT FROM cred) THEN
    RETURN NULL;
  END IF;
  SELECT c.task_id INTO task FROM credentials c WHERE c.id = cred;
  IF task IS NULL AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND p.kind = 'agent') THEN
    RETURN NULL;
  END IF;
  INSERT INTO attestations (repo_id, image, subject_name, subject_digest, predicate_type, source, to_registry, facts, next_at, task_id, created_by, created_at)
  VALUES (rid, image_, name_, digest_, 'https://slsa.dev/provenance/v1', 'push', true, hagane_attest_facts(rid), now_at, task,
    hagane_current_principal(), now_at)
  ON CONFLICT DO NOTHING RETURNING id INTO id_;
  RETURN id_;
END $$;

-- A job's request (createAttestation): pending, with the facts for the
-- server to sign in the request (hagane_attest_request_signed). Only a
-- job's token, while its task runs, on its own repo.
CREATE FUNCTION hagane_attest_request(rid uuid, name_ text, digest_ text, ptype text, pred jsonb, image_ text, to_registry_ boolean,
  now_at timestamptz) RETURNS TABLE (id bigint, facts jsonb)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE task bigint;
BEGIN
  SELECT c.task_id INTO task FROM credentials c JOIN job_tasks t ON t.id = c.task_id
  WHERE c.id = hagane_current_credential() AND t.status = 'running' AND t.repo_id = rid;
  IF task IS NULL THEN
    RAISE EXCEPTION 'only an Actions job attests, with its own token' USING ERRCODE = 'HGJOB';
  END IF;
  IF NOT coalesce('repo.attestations.write' = ANY(hagane_request_repo_perms(rid)), false) THEN
    RAISE EXCEPTION 'the job needs attestations: write' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF to_registry_ AND NOT EXISTS (SELECT 1 FROM packages p JOIN package_manifests m ON m.package_id = p.id
      WHERE p.repo_id = rid AND p.image = image_ AND m.digest = digest_) THEN
    RAISE EXCEPTION 'the package has no such version' USING ERRCODE = 'HGNOV';
  END IF;
  INSERT INTO attestations (repo_id, image, subject_name, subject_digest, predicate_type, source, to_registry, facts, predicate, next_at,
    task_id, created_by, created_at)
  VALUES (rid, CASE WHEN to_registry_ THEN image_ ELSE '' END, name_, digest_, ptype, 'job', to_registry_, hagane_attest_facts(rid), pred,
    now_at, task, hagane_current_principal(), now_at)
  RETURNING attestations.id, attestations.facts INTO id, facts;
  RETURN NEXT;
END $$;

-- The request's bundle, signed in it. One stored as a referrer stays
-- pending until the server has stored it, after the request.
CREATE FUNCTION hagane_attest_request_signed(id_ bigint, bundle_ bytea, key text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE attestations x SET bundle = bundle_, key_id = key, signed_at = now_at, state = CASE WHEN x.to_registry THEN 'pending' ELSE 'signed' END
  WHERE x.id = id_ AND x.state = 'pending' AND x.bundle IS NULL AND x.source = 'job'
    AND x.task_id = (SELECT c.task_id FROM credentials c WHERE c.id = hagane_current_credential());
  IF NOT FOUND THEN
    RAISE EXCEPTION 'not this request''s attestation' USING ERRCODE = 'insufficient_privilege';
  END IF;
END $$;

-- Pending attestations to sign or store, claimed for five minutes: those due, or
-- the one id_ (0 for any). subject_* are the image manifest's, '' and 0
-- for one that isn't stored as a referrer.
CREATE FUNCTION hagane_attest_claim(id_ bigint, lim int, now_at timestamptz)
RETURNS TABLE (id bigint, repo_id uuid, image text, subject_name text, subject_digest text, predicate_type text, source text,
  to_registry boolean, facts jsonb, predicate jsonb, tries int, bundle bytea, key_id text, subject_media_type text, subject_size bigint,
  subject_gone boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH due AS (
    SELECT a.id FROM attestations a WHERE a.state = 'pending' AND (CASE WHEN id_ <> 0 THEN a.id = id_ ELSE a.next_at <= now_at END)
    ORDER BY a.next_at, a.id LIMIT lim FOR UPDATE SKIP LOCKED),
  claimed AS (
    UPDATE attestations a SET next_at = now_at + interval '5 minutes' FROM due WHERE a.id = due.id RETURNING a.*)
  SELECT c.id, c.repo_id, c.image, c.subject_name, c.subject_digest, c.predicate_type, c.source, c.to_registry, c.facts, c.predicate, c.tries,
    c.bundle, coalesce(c.key_id, ''), coalesce(m.media_type, ''), coalesce(m.size, 0), c.to_registry AND m.digest IS NULL
  FROM claimed c
  LEFT JOIN packages p ON p.repo_id = c.repo_id AND p.image = c.image
  LEFT JOIN package_manifests m ON m.package_id = p.id AND m.digest = c.subject_digest
  ORDER BY c.id;
END $$;

-- Signed: the bundle, and the referrer that holds it ('' for none).
CREATE FUNCTION hagane_attest_signed(id_ bigint, bundle_ bytea, key text, referrer_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE a attestations;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE attestations x SET state = 'signed', bundle = bundle_, key_id = key, referrer = referrer_, signed_at = coalesce(x.signed_at, now_at),
    error = ''
  WHERE x.id = id_ AND x.state = 'pending' RETURNING x.* INTO a;
  IF a.id IS NULL OR a.source <> 'push' THEN
    RETURN; -- a job's request is audited as the request (attestation.created)
  END IF;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_login, actor_kind, resource, detail)
  SELECT r.enterprise_id, r.org_id, now_at, 'attestation.signed', 'registryPush', 'hagane', 'system', 'repo:' || r.id,
    jsonb_strip_nulls(jsonb_build_object('package', jsonb_build_object('image', a.image), 'subject', a.subject_digest,
      'predicate_type', a.predicate_type, 'key_id', key, 'referrer', nullif(referrer_, ''), 'run', a.facts->'run'->'number',
      'workflow', a.facts->'run'->'workflow', 'tries', a.tries))
  FROM repos r WHERE r.id = a.repo_id;
END $$;

-- Not signed or stored this time: tried again after a minute, then two,
-- up to an hour. A bundle signed already is kept, so it isn't signed again.
CREATE FUNCTION hagane_attest_failed(id_ bigint, why text, bundle_ bytea, key text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE attestations x SET tries = x.tries + 1, error = left(why, 2048), bundle = coalesce(x.bundle, bundle_), key_id = coalesce(x.key_id, key),
    signed_at = CASE WHEN bundle_ IS NULL THEN x.signed_at ELSE coalesce(x.signed_at, now_at) END,
    next_at = now_at + least(interval '1 hour', interval '1 minute' * power(2, least(x.tries, 10)))
  WHERE x.id = id_ AND x.state = 'pending';
END $$;

-- Its image is gone: nothing to attest.
CREATE FUNCTION hagane_attest_drop(id_ bigint) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE attestations x SET state = 'dropped' WHERE x.id = id_ AND x.state = 'pending';
END $$;

-- Leases, as a push's (hagane_package_lease), for Hagane's own writes to
-- the storage registry.
CREATE FUNCTION hagane_attest_lease(digests text[], now_at timestamptz) RETURNS bigint[]
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d text; ids bigint[] := '{}'; id_ bigint;
BEGIN
  PERFORM hagane_worker_only();
  FOREACH d IN ARRAY (SELECT array_agg(DISTINCT x ORDER BY x) FROM unnest(digests) x) LOOP
    PERFORM pg_advisory_xact_lock_shared(hashtextextended('package-blob:' || d, 0));
    INSERT INTO package_leases (digest, taken_at) VALUES (d, now_at) RETURNING id INTO id_;
    ids := ids || id_;
  END LOOP;
  RETURN ids;
END $$;

-- Records a referrer Hagane stored (a bundle's manifest), as a push would,
-- pushed by nobody: its blobs count, and never refuse. false when its
-- subject is gone.
CREATE FUNCTION hagane_attest_store(rid uuid, image_ text, digest_ text, media text, artifact text, subject_ text, size_ bigint, notes jsonb,
  layers text[], sizes bigint[], now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pid uuid;
BEGIN
  PERFORM hagane_worker_only();
  PERFORM pg_advisory_xact_lock(hashtextextended('packages:' || rid, 0));
  SELECT p.id INTO pid FROM packages p JOIN package_manifests m ON m.package_id = p.id AND m.digest = subject_
  WHERE p.repo_id = rid AND p.image = image_ FOR NO KEY UPDATE OF p;
  IF pid IS NULL THEN
    RETURN false;
  END IF;
  INSERT INTO package_blobs AS b (repo_id, digest, size, created_at) SELECT rid, l, s, now_at FROM unnest(layers, sizes) x(l, s)
  ON CONFLICT (repo_id, digest) DO UPDATE SET freed_at = NULL;
  DELETE FROM package_garbage g WHERE g.repo_id = rid AND g.image = image_ AND g.digest = digest_;
  INSERT INTO package_manifests (package_id, digest, media_type, artifact_type, subject, size, annotations, created_at)
  VALUES (pid, digest_, media, artifact, subject_, size_, notes, now_at) ON CONFLICT DO NOTHING;
  INSERT INTO package_layers (package_id, manifest_digest, layer_digest) SELECT DISTINCT pid, digest_, l FROM unnest(layers) l
  ON CONFLICT DO NOTHING;
  RETURN true;
END $$;

-- The published keys, the newest first; anyone may read them.
CREATE FUNCTION hagane_attest_keys() RETURNS TABLE (key_id text, public_key bytea, source text, created_at timestamptz,
  retired_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.key_id, k.public_key, k.source, k.created_at, k.retired_at
  FROM attestation_keys k WHERE k.revoked_at IS NULL ORDER BY k.created_at DESC, k.key_id
$$;

-- The database key that signs: the newest not retired, with its sealed
-- private half.
CREATE FUNCTION hagane_attest_signing_key() RETURNS TABLE (key_id text, private_key text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT k.key_id, k.private_key FROM attestation_keys k
  WHERE k.source = 'database' AND k.private_key IS NOT NULL AND k.retired_at IS NULL AND k.revoked_at IS NULL
  ORDER BY k.created_at DESC, k.key_id LIMIT 1;
END $$;

-- Adds a key. rotate: the other database keys stop signing (they stay
-- published), and it's audited in every enterprise.
CREATE FUNCTION hagane_attest_key_add(key text, pub bytea, priv text, source_ text, rotate boolean, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int; old text[];
BEGIN
  PERFORM hagane_worker_only();
  PERFORM pg_advisory_xact_lock(hashtextextended('attestation-keys', 0));
  IF NOT rotate AND source_ = 'database' AND EXISTS (SELECT 1 FROM attestation_keys k
      WHERE k.source = 'database' AND k.private_key IS NOT NULL AND k.retired_at IS NULL AND k.revoked_at IS NULL) THEN
    RETURN false; -- another replica made the first one
  END IF;
  IF rotate THEN
    WITH r AS (UPDATE attestation_keys k SET retired_at = now_at WHERE k.source = 'database' AND k.retired_at IS NULL AND k.key_id <> key
      RETURNING k.key_id)
    SELECT coalesce(array_agg(r.key_id ORDER BY r.key_id), '{}') INTO old FROM r;
  END IF;
  INSERT INTO attestation_keys (key_id, public_key, private_key, source, created_at) VALUES (key, pub, priv, source_, now_at)
  ON CONFLICT (key_id) DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  IF rotate THEN
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
    SELECT e.id, now_at, 'attestation.key.rotated', 'attest-key', 'hagane', 'system', 'attestation-key:' || key,
      jsonb_build_object('key_id', key, 'retired', to_jsonb(old)) FROM enterprises e;
  END IF;
  RETURN n > 0;
END $$;

CREATE FUNCTION hagane_attest_key_revoke(key text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE attestation_keys k SET revoked_at = now_at, retired_at = coalesce(k.retired_at, now_at) WHERE k.key_id = key AND k.revoked_at IS NULL;
  GET DIAGNOSTICS n = ROW_COUNT;
  IF n > 0 THEN
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
    SELECT e.id, now_at, 'attestation.key.revoked', 'attest-key', 'hagane', 'system', 'attestation-key:' || key,
      jsonb_build_object('key_id', key) FROM enterprises e;
  END IF;
  RETURN n > 0;
END $$;

-- A repo's attestations the caller may read (repo.packages.read), the
-- newest first: of one subject (digest_), one image (image_, NULL for
-- any), or the one id_ (0 for any).
CREATE FUNCTION hagane_attest_list(rid uuid, id_ bigint, digest_ text, image_ text, lim int, off int)
RETURNS TABLE (id bigint, image text, subject_name text, subject_digest text, predicate_type text, source text, state text,
  bundle bytea, key_id text, referrer text, tries int, error text, facts jsonb, created_by uuid, created_at timestamptz, signed_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.id, a.image, a.subject_name, a.subject_digest, a.predicate_type, a.source, a.state, a.bundle, coalesce(a.key_id, ''), a.referrer,
    a.tries, a.error, a.facts, a.created_by, a.created_at, a.signed_at
  FROM attestations a
  WHERE a.repo_id = rid AND hagane_package_reads(rid) AND a.state <> 'dropped' AND (id_ = 0 OR a.id = id_)
    AND (digest_ = '' OR a.subject_digest = digest_) AND (image_ IS NULL OR a.image = image_)
  ORDER BY a.created_at DESC, a.id DESC LIMIT lim OFFSET off
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_attest_who(uuid), hagane_attest_facts(uuid),
  hagane_attest_push(uuid, text, text, text, timestamptz), hagane_attest_request(uuid, text, text, text, jsonb, text, boolean, timestamptz),
  hagane_attest_request_signed(bigint, bytea, text, timestamptz),
  hagane_attest_claim(bigint, int, timestamptz), hagane_attest_signed(bigint, bytea, text, text, timestamptz),
  hagane_attest_failed(bigint, text, bytea, text, timestamptz), hagane_attest_drop(bigint), hagane_attest_lease(text[], timestamptz),
  hagane_attest_store(uuid, text, text, text, text, text, bigint, jsonb, text[], bigint[], timestamptz),
  hagane_attest_keys(), hagane_attest_signing_key(), hagane_attest_key_add(text, bytea, text, text, boolean, timestamptz),
  hagane_attest_key_revoke(text, timestamptz), hagane_attest_list(uuid, bigint, text, text, int, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION
  hagane_attest_push(uuid, text, text, text, timestamptz), hagane_attest_request(uuid, text, text, text, jsonb, text, boolean, timestamptz),
  hagane_attest_request_signed(bigint, bytea, text, timestamptz),
  hagane_attest_claim(bigint, int, timestamptz), hagane_attest_signed(bigint, bytea, text, text, timestamptz),
  hagane_attest_failed(bigint, text, bytea, text, timestamptz), hagane_attest_drop(bigint), hagane_attest_lease(text[], timestamptz),
  hagane_attest_store(uuid, text, text, text, text, text, bigint, jsonb, text[], bigint[], timestamptz),
  hagane_attest_keys(), hagane_attest_signing_key(), hagane_attest_key_add(text, bytea, text, text, boolean, timestamptz),
  hagane_attest_key_revoke(text, timestamptz), hagane_attest_list(uuid, bigint, text, text, int, int) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_attest_list(uuid, bigint, text, text, int, int);
DROP FUNCTION hagane_attest_key_revoke(text, timestamptz);
DROP FUNCTION hagane_attest_key_add(text, bytea, text, text, boolean, timestamptz);
DROP FUNCTION hagane_attest_signing_key();
DROP FUNCTION hagane_attest_keys();
DROP FUNCTION hagane_attest_store(uuid, text, text, text, text, text, bigint, jsonb, text[], bigint[], timestamptz);
DROP FUNCTION hagane_attest_lease(text[], timestamptz);
DROP FUNCTION hagane_attest_drop(bigint);
DROP FUNCTION hagane_attest_failed(bigint, text, bytea, text, timestamptz);
DROP FUNCTION hagane_attest_signed(bigint, bytea, text, text, timestamptz);
DROP FUNCTION hagane_attest_claim(bigint, int, timestamptz);
DROP FUNCTION hagane_attest_request_signed(bigint, bytea, text, timestamptz);
DROP FUNCTION hagane_attest_request(uuid, text, text, text, jsonb, text, boolean, timestamptz);
DROP FUNCTION hagane_attest_push(uuid, text, text, text, timestamptz);
DROP FUNCTION hagane_attest_facts(uuid);
DROP FUNCTION hagane_attest_who(uuid);
DROP TABLE attestations;
DROP TABLE attestation_keys;
