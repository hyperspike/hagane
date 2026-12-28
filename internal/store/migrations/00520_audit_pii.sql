-- +goose Up
-- Crypto-shredding a person's audit trail
-- (docs/design/audit-iceberg-and-shred.md, part 1).
--
-- A record names up to three people, in three roles: the actor
-- (actor_login, source_ip, user_agent), the human acted for
-- (on_behalf_login) and the approver (approved_by_login). From here on:
--   - the chain trigger draws a 32-byte salt per role that has data and
--     commits to it: sha256(salt || role || 0 || field || 0 || field ...).
--     The record's canonical form (pii_version 1, "hagane-audit-v1") has the
--     commitments in place of the fields, so nothing that later happens to
--     the fields changes a hash;
--   - the worker seals each role's salt and fields under the person's key
--     (audit_subject_keys, wrapped outside the database) into audit_pii, and
--     blanks the columns (hagane_audit_seal);
--   - a shred (hagane_audit_shred) destroys the person's keys, deletes their
--     envelopes, blanks their roles not sealed yet, and redacts the records
--     written before this migration (audit_redactions), which keep their
--     hashes: the verifier checks those by their links, a digest of what is
--     left, and the root of the digests the shred's own record carries.
--     It is refused while a legal hold covers the person.
--
-- pii_subjects is whose key each role is under: actor_id (or the user with
-- the login, for a record that names no principal), on_behalf_of and
-- approved_by. NULL is no one Hagane knows: the enterprise's unattributed
-- key. pii_shredded is a bitmask of the shredded roles (1 actor, 2 on
-- behalf, 4 approver).

ALTER TABLE audit_log
  ADD COLUMN pii_version  smallint NOT NULL DEFAULT 0,
  ADD COLUMN pii_subjects uuid[] NOT NULL DEFAULT '{NULL,NULL,NULL}',
  ADD COLUMN pii_salts    bytea[] NOT NULL DEFAULT '{NULL,NULL,NULL}',
  ADD COLUMN pii_commits  bytea[] NOT NULL DEFAULT '{NULL,NULL,NULL}',
  ADD COLUMN pii_shredded smallint NOT NULL DEFAULT 0;
CREATE INDEX audit_log_subjects ON audit_log USING gin (pii_subjects);
CREATE INDEX audit_log_unsealed ON audit_log (id)
  WHERE pii_version = 1 AND (pii_salts[1] IS NOT NULL OR pii_salts[2] IS NOT NULL OR pii_salts[3] IS NOT NULL);

-- Each person's keys, per enterprise: one live (shredded_at NULL), any
-- number destroyed. wrapped is the key sealed outside the database
-- (secrets.Sealer, or a customer's KEK later); NULL once shredded.
-- subject_id 00000000-... is the enterprise's unattributed key.
CREATE TABLE audit_subject_keys (
  id            uuid PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  subject_id    uuid NOT NULL,
  wrapped       text,
  created_at    timestamptz NOT NULL,
  shredded_at   timestamptz,
  shred_id      uuid,
  CHECK ((wrapped IS NULL) = (shredded_at IS NOT NULL))
);
CREATE UNIQUE INDEX audit_subject_keys_live ON audit_subject_keys (enterprise_id, subject_id) WHERE shredded_at IS NULL;
CREATE INDEX audit_subject_keys_subject ON audit_subject_keys (enterprise_id, subject_id);

-- A role's salt and fields, sealed (AES-256-GCM, nonce first) under key_id.
CREATE TABLE audit_pii (
  enterprise_id uuid NOT NULL,
  seq           bigint NOT NULL,
  role          smallint NOT NULL CHECK (role BETWEEN 1 AND 3),
  subject_id    uuid NOT NULL,
  key_id        uuid NOT NULL REFERENCES audit_subject_keys,
  sealed        bytea NOT NULL,
  PRIMARY KEY (enterprise_id, seq, role),
  FOREIGN KEY (enterprise_id, seq) REFERENCES audit_log (enterprise_id, seq) ON DELETE CASCADE
);
CREATE INDEX audit_pii_subject ON audit_pii (enterprise_id, subject_id);
CREATE INDEX audit_pii_key ON audit_pii (key_id);

CREATE TABLE audit_shreds (
  id            uuid PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  subject_id    uuid NOT NULL,
  reason        text NOT NULL CHECK (length(reason) BETWEEN 1 AND 2000),
  reference     text NOT NULL DEFAULT '' CHECK (length(reference) <= 200),
  requested_by  uuid REFERENCES principals,
  operator      text NOT NULL DEFAULT '',
  at            timestamptz NOT NULL,
  keys          bigint NOT NULL,
  envelopes     bigint NOT NULL,
  unsealed      bigint NOT NULL,
  redacted      bigint NOT NULL,
  redactions_root bytea NOT NULL,
  seq           bigint NOT NULL
);
CREATE INDEX audit_shreds_subject ON audit_shreds (enterprise_id, subject_id);

-- A record written before 00520, redacted by a shred: rest_digest is
-- sha256 of its canonical text once redacted. Kept when retention removes
-- the record, so the shred's root still checks.
CREATE TABLE audit_redactions (
  enterprise_id uuid NOT NULL,
  seq           bigint NOT NULL,
  shred_id      uuid NOT NULL,
  rest_digest   bytea NOT NULL,
  PRIMARY KEY (enterprise_id, seq, shred_id)
);

-- +goose StatementBegin
CREATE FUNCTION hagane_audit_pii_frozen() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION '% rows are never changed or deleted', TG_TABLE_NAME USING ERRCODE = 'insufficient_privilege';
END $$;
-- +goose StatementEnd
CREATE TRIGGER audit_shreds_immutable BEFORE UPDATE OR DELETE ON audit_shreds
  FOR EACH ROW EXECUTE FUNCTION hagane_audit_pii_frozen();
CREATE TRIGGER audit_redactions_immutable BEFORE UPDATE OR DELETE ON audit_redactions
  FOR EACH ROW EXECUTE FUNCTION hagane_audit_pii_frozen();

ALTER TABLE audit_subject_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_pii ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_shreds ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_redactions ENABLE ROW LEVEL SECURITY;
CREATE POLICY audit_shreds_read ON audit_shreds FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.audit.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
GRANT SELECT ON audit_shreds TO hagane_app;

-- 32 bytes from the strong random source (gen_random_uuid's: 244 bits).
CREATE FUNCTION hagane_audit_salt() RETURNS bytea
LANGUAGE sql VOLATILE AS $$
  SELECT uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid())
$$;

-- A role's commitment: NULL for a role with no salt (it had no data).
CREATE FUNCTION hagane_audit_commit(salt bytea, role text, f text[]) RETURNS bytea
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN salt IS NULL THEN NULL ELSE sha256(salt || convert_to(role, 'UTF8') ||
    coalesce((SELECT string_agg('\x00'::bytea || convert_to(coalesce(x, ''), 'UTF8'), ''::bytea ORDER BY i)
              FROM unnest(f) WITH ORDINALITY u(x, i)), ''::bytea)) END
$$;

-- 00028's, with the v1 form: the commitments in place of the fields.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_canonical(a audit_log) RETURNS bytea
LANGUAGE sql IMMUTABLE AS $$
  SELECT convert_to(CASE
  WHEN a.pii_version = 1 THEN json_build_array('hagane-audit-v1',
    a.enterprise_id, a.seq, (extract(epoch FROM a.at) * 1000000)::bigint, a.event, a.operation,
    a.actor_id, a.actor_kind, a.on_behalf_of, a.credential_id, a.resource, a.approval_id, a.approved_by,
    a.detail, a.org_id, a.run,
    encode(a.pii_commits[1], 'hex'), encode(a.pii_commits[2], 'hex'), encode(a.pii_commits[3], 'hex'))::text
  WHEN a.run = '' THEN json_build_array(
    a.enterprise_id, a.seq, (extract(epoch FROM a.at) * 1000000)::bigint, a.event, a.operation,
    a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_of, a.on_behalf_login, a.credential_id,
    a.resource, a.approval_id, a.approved_by, a.approved_by_login, a.source_ip, a.user_agent,
    a.detail, a.org_id)::text
  ELSE json_build_array(
    a.enterprise_id, a.seq, (extract(epoch FROM a.at) * 1000000)::bigint, a.event, a.operation,
    a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_of, a.on_behalf_login, a.credential_id,
    a.resource, a.approval_id, a.approved_by, a.approved_by_login, a.source_ip, a.user_agent,
    a.detail, a.org_id, a.run)::text END, 'UTF8')
$$;
-- +goose StatementEnd

-- The actor's key: actor_id, or for a record naming no principal the
-- enterprise's user with the login.
CREATE FUNCTION hagane_audit_actor_subject(eid uuid, actor uuid, login text, kind text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(actor, CASE WHEN login <> '' AND kind <> 'system' THEN
    (SELECT p.id FROM principals p WHERE p.enterprise_id = eid AND p.kind = 'user' AND lower(p.login) = lower(login)
     ORDER BY p.deleted_at IS NULL DESC LIMIT 1) END)
$$;

-- 00211's, again: and the record's people, salted and committed.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_chain() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  last_seq bigint;
  last_hash bytea;
BEGIN
  IF NEW.credential_id IS NOT NULL THEN
    NEW.run := coalesce((SELECT c.run FROM credentials c WHERE c.id = NEW.credential_id), '');
  ELSE
    NEW.run := '';
  END IF;
  NEW.pii_version := 1;
  NEW.pii_shredded := 0;
  NEW.pii_subjects := ARRAY[hagane_audit_actor_subject(NEW.enterprise_id, NEW.actor_id, NEW.actor_login, NEW.actor_kind),
    NEW.on_behalf_of, NEW.approved_by];
  NEW.pii_salts := ARRAY[
    CASE WHEN NEW.actor_login <> '' OR NEW.source_ip <> '' OR NEW.user_agent <> '' THEN hagane_audit_salt() END,
    CASE WHEN NEW.on_behalf_login <> '' THEN hagane_audit_salt() END,
    CASE WHEN NEW.approved_by_login <> '' THEN hagane_audit_salt() END];
  NEW.pii_commits := ARRAY[
    hagane_audit_commit(NEW.pii_salts[1], 'actor', ARRAY[NEW.actor_login, NEW.source_ip, NEW.user_agent]),
    hagane_audit_commit(NEW.pii_salts[2], 'on_behalf', ARRAY[NEW.on_behalf_login]),
    hagane_audit_commit(NEW.pii_salts[3], 'approver', ARRAY[NEW.approved_by_login])];
  -- One insert per enterprise at a time, until the transaction ends.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_audit:' || NEW.enterprise_id::text, 0));
  SELECT seq, hash INTO last_seq, last_hash FROM audit_log WHERE enterprise_id = NEW.enterprise_id ORDER BY seq DESC LIMIT 1;
  IF last_seq IS NULL THEN
    SELECT seq, hash INTO last_seq, last_hash FROM audit_chain_starts WHERE enterprise_id = NEW.enterprise_id;
  END IF;
  IF NOT (current_setting('hagane.audit_restore', true) = 'on' AND NEW.event = 'system.restore'
          AND NEW.seq IS NOT NULL AND NEW.seq > coalesce(last_seq, 0)) THEN
    NEW.seq := coalesce(last_seq, 0) + 1;
  END IF;
  NEW.prev_hash := coalesce(last_hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea);
  NEW.hash := hagane_audit_hash(NEW.prev_hash, NEW);
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- 00018's, with one more way through: under hagane.audit_pii, sealing and
-- shredding may blank a role's fields, drop its salt and mark it shredded,
-- and change nothing else.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('hagane.audit_maintenance', true) = 'on' THEN
    RETURN CASE TG_OP WHEN 'DELETE' THEN OLD ELSE NEW END;
  END IF;
  IF TG_OP = 'UPDATE' AND current_setting('hagane.audit_pii', true) = 'on'
     AND (NEW.id, NEW.enterprise_id, NEW.at, NEW.event, NEW.operation, NEW.actor_id, NEW.actor_kind, NEW.on_behalf_of,
          NEW.credential_id, NEW.resource, NEW.approval_id, NEW.approved_by, NEW.detail, NEW.org_id, NEW.seq,
          NEW.prev_hash, NEW.hash, NEW.run, NEW.pii_version, NEW.pii_subjects, NEW.pii_commits)
         IS NOT DISTINCT FROM
         (OLD.id, OLD.enterprise_id, OLD.at, OLD.event, OLD.operation, OLD.actor_id, OLD.actor_kind, OLD.on_behalf_of,
          OLD.credential_id, OLD.resource, OLD.approval_id, OLD.approved_by, OLD.detail, OLD.org_id, OLD.seq,
          OLD.prev_hash, OLD.hash, OLD.run, OLD.pii_version, OLD.pii_subjects, OLD.pii_commits)
     AND NEW.actor_login IN (OLD.actor_login, '') AND NEW.source_ip IN (OLD.source_ip, '')
     AND NEW.user_agent IN (OLD.user_agent, '') AND NEW.on_behalf_login IN (OLD.on_behalf_login, '')
     AND NEW.approved_by_login IN (OLD.approved_by_login, '')
     AND (NEW.pii_salts[1] IS NULL OR NEW.pii_salts[1] = OLD.pii_salts[1])
     AND (NEW.pii_salts[2] IS NULL OR NEW.pii_salts[2] = OLD.pii_salts[2])
     AND (NEW.pii_salts[3] IS NULL OR NEW.pii_salts[3] = OLD.pii_salts[3])
     AND cardinality(NEW.pii_salts) = 3
     AND NEW.pii_shredded & OLD.pii_shredded = OLD.pii_shredded THEN
    RETURN NEW;
  END IF;
  RAISE EXCEPTION 'audit records are never changed or deleted' USING ERRCODE = 'insufficient_privilege';
END $$;
-- +goose StatementEnd

-- Whose key each role of a record written before 00520 would be under, so
-- a shred finds them (the hash doesn't cover pii_subjects).
-- +goose StatementBegin
DO $$
BEGIN
  PERFORM set_config('hagane.audit_maintenance', 'on', true);
  UPDATE audit_log SET pii_subjects = ARRAY[hagane_audit_actor_subject(enterprise_id, actor_id, actor_login, actor_kind),
    on_behalf_of, approved_by]
  WHERE pii_version = 0 AND (actor_id IS NOT NULL OR on_behalf_of IS NOT NULL OR approved_by IS NOT NULL
    OR (actor_login <> '' AND actor_kind <> 'system'));
  PERFORM set_config('hagane.audit_maintenance', 'off', true);
END $$;
-- +goose StatementEnd

-- ---- The worker's: sealing ----

-- The next records with a role to seal, oldest first.
CREATE FUNCTION hagane_audit_unsealed(lim int)
RETURNS TABLE (enterprise_id uuid, seq bigint, subjects uuid[], salts bytea[], actor_login text, source_ip text,
  user_agent text, on_behalf_login text, approved_by_login text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.enterprise_id, a.seq, ARRAY[coalesce(a.pii_subjects[1], '00000000-0000-0000-0000-000000000000'),
    coalesce(a.pii_subjects[2], '00000000-0000-0000-0000-000000000000'),
    coalesce(a.pii_subjects[3], '00000000-0000-0000-0000-000000000000')], a.pii_salts, a.actor_login, a.source_ip, a.user_agent, a.on_behalf_login,
    a.approved_by_login
  FROM audit_log a
  WHERE hagane_current_principal() IS NULL AND a.pii_version = 1
    AND (a.pii_salts[1] IS NOT NULL OR a.pii_salts[2] IS NOT NULL OR a.pii_salts[3] IS NOT NULL)
  ORDER BY a.id
  LIMIT lim
$$;

-- The live keys of subjects in an enterprise.
CREATE FUNCTION hagane_audit_live_keys(eid uuid, subjects uuid[])
RETURNS TABLE (id uuid, subject_id uuid, wrapped text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.id, k.subject_id, k.wrapped FROM audit_subject_keys k
  WHERE hagane_current_principal() IS NULL AND k.enterprise_id = eid AND k.subject_id = ANY(subjects) AND k.shredded_at IS NULL
$$;

-- Makes subject's live key, unless it has one, and returns the live one.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_put_key(eid uuid, subject uuid, kid uuid, w text, at timestamptz)
RETURNS TABLE (id uuid, wrapped text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO audit_subject_keys (id, enterprise_id, subject_id, wrapped, created_at) VALUES (kid, eid, subject, w, at)
  ON CONFLICT (enterprise_id, subject_id) WHERE shredded_at IS NULL DO NOTHING;
  RETURN QUERY SELECT k.id, k.wrapped FROM audit_subject_keys k
    WHERE k.enterprise_id = eid AND k.subject_id = subject AND k.shredded_at IS NULL;
END $$;
-- +goose StatementEnd

-- Seals a record's roles: envs is [{role, subject, key, sealed (base64)}].
-- A role whose salt is gone (shredded meanwhile) or whose key was
-- destroyed is left alone; returns how many roles it sealed.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_seal(eid uuid, s bigint, envs jsonb) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  a audit_log;
  e jsonb;
  r int;
  n int := 0;
  sealed_roles int[] := '{}';
BEGIN
  PERFORM hagane_worker_only();
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_audit_pii:' || eid::text, 0));
  SELECT * INTO a FROM audit_log WHERE enterprise_id = eid AND seq = s FOR UPDATE;
  IF NOT FOUND OR a.pii_version <> 1 THEN
    RETURN 0;
  END IF;
  FOR e IN SELECT * FROM jsonb_array_elements(envs) LOOP
    r := (e->>'role')::int;
    IF r NOT BETWEEN 1 AND 3 OR a.pii_salts[r] IS NULL
       OR coalesce(a.pii_subjects[r], '00000000-0000-0000-0000-000000000000') <> (e->>'subject')::uuid
       OR NOT EXISTS (SELECT 1 FROM audit_subject_keys k WHERE k.id = (e->>'key')::uuid AND k.enterprise_id = eid
                      AND k.subject_id = (e->>'subject')::uuid AND k.shredded_at IS NULL) THEN
      CONTINUE;
    END IF;
    INSERT INTO audit_pii (enterprise_id, seq, role, subject_id, key_id, sealed)
    VALUES (eid, s, r, (e->>'subject')::uuid, (e->>'key')::uuid, decode(e->>'sealed', 'base64'))
    ON CONFLICT DO NOTHING;
    sealed_roles := sealed_roles || r;
    n := n + 1;
  END LOOP;
  IF n > 0 THEN
    PERFORM set_config('hagane.audit_pii', 'on', true);
    UPDATE audit_log SET
      actor_login = CASE WHEN 1 = ANY(sealed_roles) THEN '' ELSE actor_login END,
      source_ip = CASE WHEN 1 = ANY(sealed_roles) THEN '' ELSE source_ip END,
      user_agent = CASE WHEN 1 = ANY(sealed_roles) THEN '' ELSE user_agent END,
      on_behalf_login = CASE WHEN 2 = ANY(sealed_roles) THEN '' ELSE on_behalf_login END,
      approved_by_login = CASE WHEN 3 = ANY(sealed_roles) THEN '' ELSE approved_by_login END,
      pii_salts = ARRAY[CASE WHEN 1 = ANY(sealed_roles) THEN NULL ELSE pii_salts[1] END,
        CASE WHEN 2 = ANY(sealed_roles) THEN NULL ELSE pii_salts[2] END,
        CASE WHEN 3 = ANY(sealed_roles) THEN NULL ELSE pii_salts[3] END]::bytea[]
    WHERE id = a.id;
    PERFORM set_config('hagane.audit_pii', 'off', true);
  END IF;
  RETURN n;
END $$;
-- +goose StatementEnd

-- ---- Reading ----

-- The envelopes of an enterprise's records, with their keys (wrapped, or
-- NULL once shredded): for the worker, or a request in that enterprise
-- (audit_log's own policy; the API checks the permission).
CREATE FUNCTION hagane_audit_pii(eid uuid, seqs bigint[])
RETURNS TABLE (seq bigint, role smallint, subject_id uuid, key_id uuid, sealed bytea, wrapped text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.seq, p.role, p.subject_id, p.key_id, p.sealed, k.wrapped
  FROM audit_pii p JOIN audit_subject_keys k ON k.id = p.key_id
  WHERE p.enterprise_id = eid AND p.seq = ANY(seqs)
    AND (hagane_current_principal() IS NULL OR eid = hagane_current_enterprise())
$$;

-- ---- Shredding ----

-- Whether a legal hold covers subject's audit trail: one on the
-- enterprise, on the user, or on an org or repo any of their records are
-- about. Legal hold beats crypto-shred.
CREATE FUNCTION hagane_audit_subject_held(eid uuid, subject uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM legal_holds h WHERE h.enterprise_id = eid AND h.released_at IS NULL AND (
    h.scope = 'enterprise'
    OR (h.scope = 'user' AND h.principal_id = subject)
    OR (h.scope = 'org' AND EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = eid
          AND a.pii_subjects @> ARRAY[subject] AND a.org_id = h.org_id))
    OR (h.scope = 'repo' AND EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = eid
          AND a.pii_subjects @> ARRAY[subject] AND a.resource IN (SELECT 'repo:' || x FROM unnest(h.repo_ids) x)))))
$$;

-- The root over a shred's redactions, as its record carries it.
CREATE FUNCTION hagane_audit_redactions_root(sid uuid) RETURNS bytea
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT sha256(coalesce((SELECT string_agg(int8send(r.seq) || r.rest_digest, ''::bytea ORDER BY r.seq)
                          FROM audit_redactions r WHERE r.shred_id = sid), ''::bytea))
$$;

-- Shreds subject's audit trail in enterprise eid: for one with
-- enterprise.audit.shred, or the operator (no principal; operator names
-- them). status is shredded, held (a legal hold covers them), forbidden,
-- invalid (no reason) or not_found (nobody by that id, and nothing of
-- theirs). The shred is audited as audit.subject.shredded.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_shred(eid uuid, subject uuid, why text, ref text, operator_ text, ip text, ua text,
  at timestamptz)
RETURNS TABLE (status text, shred_id uuid, keys bigint, envelopes bigint, unsealed bigint, redacted bigint, seq bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  me    uuid := hagane_current_principal();
  sid   uuid := gen_random_uuid();
  nk    bigint;
  ne    bigint;
  nu    bigint;
  nr    bigint := 0;
  a     audit_log;
  prev  bytea;
  bits  int;
  root  bytea;
  pr    principals;
  s     bigint;
  changed bigint[] := '{}';
BEGIN
  IF me IS NOT NULL AND (eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.audit.shred' = ANY(hagane_principal_enterprise_perms(me, eid))) THEN
    RETURN QUERY SELECT 'forbidden'::text, NULL::uuid, 0::bigint, 0::bigint, 0::bigint, 0::bigint, 0::bigint;
    RETURN;
  END IF;
  IF length(coalesce(why, '')) NOT BETWEEN 1 AND 2000 OR length(coalesce(ref, '')) > 200
     OR (me IS NULL AND coalesce(operator_, '') = '') THEN
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, 0::bigint, 0::bigint, 0::bigint, 0::bigint, 0::bigint;
    RETURN;
  END IF;
  IF subject IS NULL OR subject = '00000000-0000-0000-0000-000000000000'
     OR NOT (EXISTS (SELECT 1 FROM principals p WHERE p.id = subject AND p.enterprise_id = eid)
             OR EXISTS (SELECT 1 FROM audit_subject_keys k WHERE k.enterprise_id = eid AND k.subject_id = subject)
             OR EXISTS (SELECT 1 FROM audit_log l WHERE l.enterprise_id = eid AND l.pii_subjects @> ARRAY[subject])) THEN
    RETURN QUERY SELECT 'not_found'::text, NULL::uuid, 0::bigint, 0::bigint, 0::bigint, 0::bigint, 0::bigint;
    RETURN;
  END IF;
  -- The sealer waits; so does a second shred.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_audit_pii:' || eid::text, 0));
  IF hagane_audit_subject_held(eid, subject) THEN
    RETURN QUERY SELECT 'held'::text, NULL::uuid, 0::bigint, 0::bigint, 0::bigint, 0::bigint, 0::bigint;
    RETURN;
  END IF;

  UPDATE audit_subject_keys SET wrapped = NULL, shredded_at = at, shred_id = sid
  WHERE enterprise_id = eid AND subject_id = subject AND shredded_at IS NULL;
  -- Keys destroyed before (by an earlier shred) count too: nothing of theirs opens.
  SELECT count(*) INTO nk FROM audit_subject_keys WHERE enterprise_id = eid AND subject_id = subject AND shred_id = sid;
  DELETE FROM audit_pii WHERE enterprise_id = eid AND subject_id = subject;
  GET DIAGNOSTICS ne = ROW_COUNT;

  PERFORM set_config('hagane.audit_pii', 'on', true);
  -- Records from 00520 on: the person's roles, blanked; sealed ones are
  -- blank already, and their envelopes gone.
  WITH m AS (
    SELECT l.id, (CASE WHEN l.pii_subjects[1] = subject THEN 1 ELSE 0 END)
               | (CASE WHEN l.pii_subjects[2] = subject THEN 2 ELSE 0 END)
               | (CASE WHEN l.pii_subjects[3] = subject THEN 4 ELSE 0 END) AS b
    FROM audit_log l WHERE l.enterprise_id = eid AND l.pii_version = 1 AND l.pii_subjects @> ARRAY[subject])
  UPDATE audit_log l SET
    actor_login = CASE WHEN m.b & 1 <> 0 THEN '' ELSE l.actor_login END,
    source_ip = CASE WHEN m.b & 1 <> 0 THEN '' ELSE l.source_ip END,
    user_agent = CASE WHEN m.b & 1 <> 0 THEN '' ELSE l.user_agent END,
    on_behalf_login = CASE WHEN m.b & 2 <> 0 THEN '' ELSE l.on_behalf_login END,
    approved_by_login = CASE WHEN m.b & 4 <> 0 THEN '' ELSE l.approved_by_login END,
    pii_salts = ARRAY[CASE WHEN m.b & 1 <> 0 THEN NULL ELSE l.pii_salts[1] END,
      CASE WHEN m.b & 2 <> 0 THEN NULL ELSE l.pii_salts[2] END,
      CASE WHEN m.b & 4 <> 0 THEN NULL ELSE l.pii_salts[3] END]::bytea[],
    pii_shredded = l.pii_shredded | (m.b & (CASE WHEN l.pii_commits[1] IS NOT NULL THEN 1 ELSE 0 END
                                          | CASE WHEN l.pii_commits[2] IS NOT NULL THEN 2 ELSE 0 END
                                          | CASE WHEN l.pii_commits[3] IS NOT NULL THEN 4 ELSE 0 END))
  FROM m WHERE l.id = m.id;
  GET DIAGNOSTICS nu = ROW_COUNT;

  -- Records from before 00520: checked, redacted, and their digests kept.
  FOR a IN SELECT * FROM audit_log l WHERE l.enterprise_id = eid AND l.pii_version = 0 AND l.pii_subjects @> ARRAY[subject]
           ORDER BY l.seq FOR UPDATE LOOP
    bits := (CASE WHEN a.pii_subjects[1] = subject AND (a.actor_login <> '' OR a.source_ip <> '' OR a.user_agent <> '') THEN 1 ELSE 0 END)
          | (CASE WHEN a.pii_subjects[2] = subject AND a.on_behalf_login <> '' THEN 2 ELSE 0 END)
          | (CASE WHEN a.pii_subjects[3] = subject AND a.approved_by_login <> '' THEN 4 ELSE 0 END);
    IF bits = 0 THEN
      CONTINUE;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM audit_redactions x WHERE x.enterprise_id = eid AND x.seq = a.seq)
       AND a.hash <> hagane_audit_hash(a.prev_hash, a) THEN
      RAISE EXCEPTION 'audit record % of enterprise % fails its hash; not redacting it', a.seq, eid
        USING ERRCODE = 'data_corrupted';
    END IF;
    IF bits & 1 <> 0 THEN a.actor_login := ''; a.source_ip := ''; a.user_agent := ''; END IF;
    IF bits & 2 <> 0 THEN a.on_behalf_login := ''; END IF;
    IF bits & 4 <> 0 THEN a.approved_by_login := ''; END IF;
    UPDATE audit_log SET actor_login = a.actor_login, source_ip = a.source_ip, user_agent = a.user_agent,
      on_behalf_login = a.on_behalf_login, approved_by_login = a.approved_by_login, pii_shredded = pii_shredded | bits
    WHERE id = a.id;
    changed := changed || a.id;
    nr := nr + 1;
  END LOOP;
  PERFORM set_config('hagane.audit_pii', 'off', true);

  -- The redactions, then the shred's record, which carries their root,
  -- then the shred's row.
  INSERT INTO audit_redactions (enterprise_id, seq, shred_id, rest_digest)
  SELECT l.enterprise_id, l.seq, sid, sha256(hagane_audit_canonical(l))
  FROM audit_log l WHERE l.id = ANY(changed);
  root := hagane_audit_redactions_root(sid);
  IF me IS NOT NULL THEN
    SELECT * INTO pr FROM principals WHERE id = me;
  END IF;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, resource, source_ip,
    user_agent, detail)
  VALUES (eid, at, 'audit.subject.shredded', CASE WHEN me IS NULL THEN 'operator' ELSE 'shredAuditSubject' END, me,
    CASE WHEN me IS NULL THEN 'hagane' ELSE coalesce(pr.login, '') END, CASE WHEN me IS NULL THEN 'system' ELSE coalesce(pr.kind, '') END,
    'principal:' || subject, coalesce(ip, ''), coalesce(ua, ''),
    jsonb_strip_nulls(jsonb_build_object('shred', sid, 'subject', subject, 'reason', why, 'reference', nullif(ref, ''),
      'operator', nullif(operator_, ''), 'keys', nk, 'envelopes', ne, 'records', nu, 'redacted', nr,
      'redactions_root', encode(root, 'hex'))))
  RETURNING audit_log.seq INTO s;
  INSERT INTO audit_shreds (id, enterprise_id, subject_id, reason, reference, requested_by, operator, at, keys, envelopes,
    unsealed, redacted, redactions_root, seq)
  VALUES (sid, eid, subject, why, coalesce(ref, ''), me, coalesce(operator_, ''), at, nk, ne, nu, nr, root, s);
  RETURN QUERY SELECT 'shredded'::text, sid, nk, ne, nu, nr, s;
END $$;
-- +goose StatementEnd

CREATE FUNCTION hagane_audit_role_bad(salt bytea, c bytea, role text, f text[]) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN salt IS NULL THEN coalesce(array_to_string(f, ''), '') <> ''
    ELSE hagane_audit_commit(salt, role, f) IS DISTINCT FROM c END
$$;

-- 00211's verify, again: a record written before 00520 that a shred
-- redacted is checked by its links and its digest (its own hash covers
-- fields that are gone), each shred's record by the root of its
-- redactions, and every redaction must belong to a shred in the chain.
DROP FUNCTION hagane_audit_verify(uuid, bigint);
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_verify(eid uuid, from_seq bigint,
  OUT checked bigint, OUT anchors_checked bigint, OUT broken_at bigint, OUT last_seq bigint, OUT last_hash bytea,
  OUT first_seq bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r audit_log;
  prev bytea;
  anchor bytea;
  start audit_chain_starts;
  want bigint := greatest(from_seq, 1);
  digest bytea;
  shreds uuid[] := '{}';
  sid uuid;
  bad bigint;
BEGIN
  checked := 0;
  anchors_checked := 0;
  IF eid IS DISTINCT FROM hagane_current_enterprise() AND hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  SELECT * INTO start FROM audit_chain_starts WHERE enterprise_id = eid;
  IF start.seq IS NOT NULL AND want <= start.seq + 1 THEN
    want := start.seq + 1;
    prev := start.hash;
  ELSIF want > 1 THEN
    SELECT hash INTO prev FROM audit_log WHERE enterprise_id = eid AND seq < want ORDER BY seq DESC LIMIT 1;
    IF NOT FOUND THEN
      broken_at := want - 1;
      RETURN;
    END IF;
    -- Starting just past a restore's jump: it begins at the record after.
    SELECT seq + 1 INTO want FROM audit_log WHERE enterprise_id = eid AND seq < want ORDER BY seq DESC LIMIT 1;
  ELSE
    prev := '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea;
  END IF;
  first_seq := want;
  FOR r IN SELECT * FROM audit_log WHERE enterprise_id = eid AND seq >= want ORDER BY seq LOOP
    IF r.seq > want AND r.event = 'system.restore' AND r.actor_kind = 'system' AND r.operation = 'restore' THEN
      want := r.seq;
    END IF;
    digest := NULL;
    IF r.pii_version = 0 AND r.pii_shredded <> 0 THEN
      SELECT x.rest_digest INTO digest FROM audit_redactions x JOIN audit_shreds h ON h.id = x.shred_id
      WHERE x.enterprise_id = eid AND x.seq = r.seq ORDER BY h.seq DESC LIMIT 1;
    END IF;
    IF r.seq <> want OR r.prev_hash <> prev
       OR (digest IS NULL AND r.hash <> hagane_audit_hash(prev, r))
       OR (digest IS NOT NULL AND digest <> sha256(hagane_audit_canonical(r))) THEN
      broken_at := least(r.seq, want);
      RETURN;
    END IF;
    -- A record's people are in its hash by their commitments: a role not
    -- sealed yet must match its commitment, and a sealed, shredded or
    -- empty one must have nothing in its columns. (A sealed role's
    -- envelope is checked against the commitment when it's opened.)
    IF r.pii_version = 1 AND (
         hagane_audit_role_bad(r.pii_salts[1], r.pii_commits[1], 'actor', ARRAY[r.actor_login, r.source_ip, r.user_agent])
      OR hagane_audit_role_bad(r.pii_salts[2], r.pii_commits[2], 'on_behalf', ARRAY[r.on_behalf_login])
      OR hagane_audit_role_bad(r.pii_salts[3], r.pii_commits[3], 'approver', ARRAY[r.approved_by_login])) THEN
      broken_at := r.seq;
      RETURN;
    END IF;
    IF r.event = 'audit.subject.shredded' AND r.detail->>'shred' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
      sid := (r.detail->>'shred')::uuid;
      IF r.detail->>'redactions_root' IS DISTINCT FROM encode(hagane_audit_redactions_root(sid), 'hex') THEN
        broken_at := r.seq;
        RETURN;
      END IF;
      shreds := shreds || sid;
    END IF;
    SELECT hash INTO anchor FROM audit_anchors WHERE enterprise_id = eid AND seq = r.seq;
    IF FOUND THEN
      IF anchor <> r.hash THEN
        broken_at := r.seq;
        RETURN;
      END IF;
      anchors_checked := anchors_checked + 1;
    END IF;
    checked := checked + 1;
    last_seq := r.seq;
    last_hash := r.hash;
    prev := r.hash;
    want := want + 1;
  END LOOP;
  -- A redaction no shred in the chain owns.
  SELECT min(x.seq) INTO bad FROM audit_redactions x
  WHERE x.enterprise_id = eid AND x.seq >= first_seq AND x.seq <= coalesce(last_seq, 0) AND NOT x.shred_id = ANY(shreds);
  IF bad IS NOT NULL THEN
    broken_at := bad;
    RETURN;
  END IF;
  -- An anchor past the last record means records were removed from the end.
  IF EXISTS (SELECT 1 FROM audit_anchors WHERE enterprise_id = eid AND seq >= want) THEN
    broken_at := want;
  END IF;
END $$;
-- +goose StatementEnd

-- A restore to before a shred shreds again (docs/design/backup-restore.md
-- §5): 00211's replay, wrapped, so the saved tail's audit.subject.shredded
-- is re-applied as the system's restore.
ALTER FUNCTION hagane_restore_replay(jsonb, timestamptz) RENAME TO hagane_restore_replay_00211;
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_replay(rec jsonb, at timestamptz) RETURNS TABLE (outcome text, gitdb_action text, gitdb_ref text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  d   jsonb := coalesce(rec->'detail', '{}');
  eid uuid;
  r   record;
  out_ text;
BEGIN
  PERFORM hagane_worker_only();
  IF rec->>'event' IS DISTINCT FROM 'audit.subject.shredded' OR NOT d ? 'subject' THEN
    RETURN QUERY SELECT * FROM hagane_restore_replay_00211(rec, at);
    RETURN;
  END IF;
  eid := (rec->>'enterprise_id')::uuid;
  SELECT * INTO r FROM hagane_audit_shred(eid, (d->>'subject')::uuid, coalesce(nullif(d->>'reason', ''), 'replayed'),
    coalesce(d->>'reference', ''), 'system:restore', '', '', at);
  out_ := CASE r.status WHEN 'shredded' THEN 'applied' WHEN 'held' THEN 'cannot: a legal hold covers them now'
    WHEN 'not_found' THEN 'unchanged' ELSE 'cannot: ' || r.status END;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (eid, at, 'system.restore.replayed', 'restore', 'restore', 'system', coalesce(rec->>'resource', ''),
    jsonb_build_object('replays', jsonb_build_object('seq', (rec->>'seq')::bigint, 'event', rec->>'event', 'hash', rec->>'hash'),
                       'outcome', out_));
  RETURN QUERY SELECT out_, ''::text, ''::text;
EXCEPTION WHEN invalid_text_representation THEN
  RETURN QUERY SELECT 'cannot: ' || SQLERRM, ''::text, ''::text;
END $$;
-- +goose StatementEnd

-- 00233's org export of the audit log: and for each record, what checks
-- its people (pii_version, the salts not sealed yet, the shredded roles).
-- The worker fills sealed roles back in from their envelopes.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_audit(xid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('seq', a.seq, 'at', a.at, 'event', a.event, 'operation', nullif(a.operation, ''),
    'actor', nullif(a.actor_login, ''), 'actor_kind', nullif(a.actor_kind, ''), 'on_behalf_of', nullif(a.on_behalf_login, ''),
    'resource', nullif(a.resource, ''), 'approved_by', nullif(a.approved_by_login, ''), 'source_ip', nullif(a.source_ip, ''),
    'user_agent', nullif(a.user_agent, ''), 'detail', a.detail, 'run', nullif(a.run, ''),
    'pii_version', nullif(a.pii_version, 0), 'pii_shredded', nullif(a.pii_shredded, 0),
    'salts', CASE WHEN a.pii_version = 1 THEN jsonb_build_array(encode(a.pii_salts[1], 'hex'), encode(a.pii_salts[2], 'hex'),
      encode(a.pii_salts[3], 'hex')) END,
    'redacted_digest', (SELECT encode(r.rest_digest, 'hex') FROM audit_redactions r JOIN audit_shreds sh ON sh.id = r.shred_id
      WHERE r.enterprise_id = a.enterprise_id AND r.seq = a.seq ORDER BY sh.seq DESC LIMIT 1),
    'canonical', convert_from(hagane_audit_canonical(a), 'UTF8'), 'prev_hash', encode(a.prev_hash, 'hex'), 'hash', encode(a.hash, 'hex')))
  FROM audit_log a JOIN org_exports x ON x.id = xid
  WHERE a.enterprise_id = x.enterprise_id AND a.org_id = x.org_id AND a.seq <= x.audit_seq ORDER BY a.seq;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE f text;
BEGIN
  FOREACH f IN ARRAY ARRAY['hagane_audit_unsealed(int)', 'hagane_audit_live_keys(uuid, uuid[])',
    'hagane_audit_put_key(uuid, uuid, uuid, text, timestamptz)', 'hagane_audit_seal(uuid, bigint, jsonb)',
    'hagane_audit_pii(uuid, bigint[])', 'hagane_audit_subject_held(uuid, uuid)', 'hagane_audit_redactions_root(uuid)',
    'hagane_audit_shred(uuid, uuid, text, text, text, text, text, timestamptz)', 'hagane_audit_verify(uuid, bigint)',
    'hagane_restore_replay(jsonb, timestamptz)', 'hagane_audit_commit(bytea, text, text[])'] LOOP
    EXECUTE 'REVOKE ALL ON FUNCTION ' || f || ' FROM PUBLIC';
    EXECUTE 'GRANT EXECUTE ON FUNCTION ' || f || ' TO hagane_app';
  END LOOP;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_restore_replay_00211(jsonb, timestamptz), hagane_audit_actor_subject(uuid, uuid, text, text),
  hagane_audit_salt() FROM PUBLIC;

-- +goose Down
DROP FUNCTION hagane_restore_replay(jsonb, timestamptz);
ALTER FUNCTION hagane_restore_replay_00211(jsonb, timestamptz) RENAME TO hagane_restore_replay;
GRANT EXECUTE ON FUNCTION hagane_restore_replay(jsonb, timestamptz) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_audit(xid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('seq', a.seq, 'at', a.at, 'event', a.event, 'operation', nullif(a.operation, ''),
    'actor', nullif(a.actor_login, ''), 'actor_kind', nullif(a.actor_kind, ''), 'on_behalf_of', nullif(a.on_behalf_login, ''),
    'resource', nullif(a.resource, ''), 'approved_by', nullif(a.approved_by_login, ''), 'source_ip', nullif(a.source_ip, ''),
    'user_agent', nullif(a.user_agent, ''), 'detail', a.detail, 'run', nullif(a.run, ''),
    'canonical', convert_from(hagane_audit_canonical(a), 'UTF8'), 'prev_hash', encode(a.prev_hash, 'hex'), 'hash', encode(a.hash, 'hex')))
  FROM audit_log a JOIN org_exports x ON x.id = xid
  WHERE a.enterprise_id = x.enterprise_id AND a.org_id = x.org_id AND a.seq <= x.audit_seq ORDER BY a.seq;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_audit_verify(uuid, bigint);
DROP FUNCTION IF EXISTS hagane_audit_role_bad(bytea, bytea, text, text[]);
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_verify(eid uuid, from_seq bigint,
  OUT checked bigint, OUT anchors_checked bigint, OUT broken_at bigint, OUT last_seq bigint, OUT last_hash bytea,
  OUT first_seq bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r audit_log;
  prev bytea;
  anchor bytea;
  start audit_chain_starts;
  want bigint := greatest(from_seq, 1);
BEGIN
  checked := 0;
  anchors_checked := 0;
  IF eid IS DISTINCT FROM hagane_current_enterprise() AND hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  SELECT * INTO start FROM audit_chain_starts WHERE enterprise_id = eid;
  IF start.seq IS NOT NULL AND want <= start.seq + 1 THEN
    want := start.seq + 1;
    prev := start.hash;
  ELSIF want > 1 THEN
    SELECT hash INTO prev FROM audit_log WHERE enterprise_id = eid AND seq < want ORDER BY seq DESC LIMIT 1;
    IF NOT FOUND THEN
      broken_at := want - 1;
      RETURN;
    END IF;
    -- Starting just past a restore's jump: it begins at the record after.
    SELECT seq + 1 INTO want FROM audit_log WHERE enterprise_id = eid AND seq < want ORDER BY seq DESC LIMIT 1;
  ELSE
    prev := '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea;
  END IF;
  first_seq := want;
  FOR r IN SELECT * FROM audit_log WHERE enterprise_id = eid AND seq >= want ORDER BY seq LOOP
    IF r.seq > want AND r.event = 'system.restore' AND r.actor_kind = 'system' AND r.operation = 'restore' THEN
      want := r.seq;
    END IF;
    IF r.seq <> want OR r.prev_hash <> prev OR r.hash <> hagane_audit_hash(prev, r) THEN
      broken_at := least(r.seq, want);
      RETURN;
    END IF;
    SELECT hash INTO anchor FROM audit_anchors WHERE enterprise_id = eid AND seq = r.seq;
    IF FOUND THEN
      IF anchor <> r.hash THEN
        broken_at := r.seq;
        RETURN;
      END IF;
      anchors_checked := anchors_checked + 1;
    END IF;
    checked := checked + 1;
    last_seq := r.seq;
    last_hash := r.hash;
    prev := r.hash;
    want := want + 1;
  END LOOP;
  -- An anchor past the last record means records were removed from the end.
  IF EXISTS (SELECT 1 FROM audit_anchors WHERE enterprise_id = eid AND seq >= want) THEN
    broken_at := want;
  END IF;
END $$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION hagane_audit_verify(uuid, bigint) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_chain() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  last_seq bigint;
  last_hash bytea;
BEGIN
  IF NEW.credential_id IS NOT NULL THEN
    NEW.run := coalesce((SELECT c.run FROM credentials c WHERE c.id = NEW.credential_id), '');
  ELSE
    NEW.run := '';
  END IF;
  -- One insert per enterprise at a time, until the transaction ends.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_audit:' || NEW.enterprise_id::text, 0));
  SELECT seq, hash INTO last_seq, last_hash FROM audit_log WHERE enterprise_id = NEW.enterprise_id ORDER BY seq DESC LIMIT 1;
  IF last_seq IS NULL THEN
    SELECT seq, hash INTO last_seq, last_hash FROM audit_chain_starts WHERE enterprise_id = NEW.enterprise_id;
  END IF;
  IF NOT (current_setting('hagane.audit_restore', true) = 'on' AND NEW.event = 'system.restore'
          AND NEW.seq IS NOT NULL AND NEW.seq > coalesce(last_seq, 0)) THEN
    NEW.seq := coalesce(last_seq, 0) + 1;
  END IF;
  NEW.prev_hash := coalesce(last_hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea);
  NEW.hash := hagane_audit_hash(NEW.prev_hash, NEW);
  RETURN NEW;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_canonical(a audit_log) RETURNS bytea
LANGUAGE sql IMMUTABLE AS $$
  SELECT convert_to(CASE WHEN a.run = '' THEN json_build_array(
    a.enterprise_id, a.seq, (extract(epoch FROM a.at) * 1000000)::bigint, a.event, a.operation,
    a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_of, a.on_behalf_login, a.credential_id,
    a.resource, a.approval_id, a.approved_by, a.approved_by_login, a.source_ip, a.user_agent,
    a.detail, a.org_id)::text
  ELSE json_build_array(
    a.enterprise_id, a.seq, (extract(epoch FROM a.at) * 1000000)::bigint, a.event, a.operation,
    a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_of, a.on_behalf_login, a.credential_id,
    a.resource, a.approval_id, a.approved_by, a.approved_by_login, a.source_ip, a.user_agent,
    a.detail, a.org_id, a.run)::text END, 'UTF8')
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('hagane.audit_maintenance', true) IS DISTINCT FROM 'on' THEN
    RAISE EXCEPTION 'audit records are never changed or deleted' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN CASE TG_OP WHEN 'DELETE' THEN OLD ELSE NEW END;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_audit_shred(uuid, uuid, text, text, text, text, text, timestamptz);
DROP FUNCTION hagane_audit_redactions_root(uuid);
DROP FUNCTION hagane_audit_subject_held(uuid, uuid);
DROP FUNCTION hagane_audit_pii(uuid, bigint[]);
DROP FUNCTION hagane_audit_seal(uuid, bigint, jsonb);
DROP FUNCTION hagane_audit_put_key(uuid, uuid, uuid, text, timestamptz);
DROP FUNCTION hagane_audit_live_keys(uuid, uuid[]);
DROP FUNCTION hagane_audit_unsealed(int);
DROP FUNCTION hagane_audit_actor_subject(uuid, uuid, text, text);
DROP FUNCTION hagane_audit_commit(bytea, text, text[]);
DROP FUNCTION hagane_audit_salt();
DROP TABLE audit_redactions, audit_shreds, audit_pii, audit_subject_keys;
DROP FUNCTION hagane_audit_pii_frozen();
DROP INDEX audit_log_unsealed;
DROP INDEX audit_log_subjects;
ALTER TABLE audit_log DROP COLUMN pii_shredded, DROP COLUMN pii_commits, DROP COLUMN pii_salts, DROP COLUMN pii_subjects,
  DROP COLUMN pii_version;
