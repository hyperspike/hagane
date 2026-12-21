-- +goose Up
-- The audit log leaves the database: anchors, SIEM streams and retention.
--
--   - anchors: the background worker writes each enterprise's chain head
--     (seq and hash) to object storage under Object Lock, where nobody,
--     the database's owner included, can change or remove it before it
--     expires, and records it here. Verifying the chain checks every
--     anchored record against its anchor, so rewriting the whole chain
--     from some record on (which the hashes alone can't show) shows.
--   - streams push each enterprise's records, in order, to its SIEM (an
--     HTTPS endpoint with HMAC-signed JSON lines, or a Splunk HTTP Event
--     Collector). delivered_seq is how far each has got.
--   - retention (enterprises.audit_retention_days) removes records older
--     than that, but only through an anchored record that every enabled
--     stream has delivered. audit_chain_starts keeps the last removed
--     record's seq and hash, an anchor's, so the chain still verifies from
--     the first record kept.
--
-- The worker has no principal; the hagane_audit_* functions it calls do
-- nothing for a request that has one.

CREATE TABLE audit_anchors (
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  seq           bigint NOT NULL,
  hash          bytea NOT NULL,
  at            timestamptz NOT NULL,
  location      text NOT NULL,
  retain_until  timestamptz NOT NULL,
  PRIMARY KEY (enterprise_id, seq)
);

CREATE TABLE audit_chain_starts (
  enterprise_id uuid PRIMARY KEY REFERENCES enterprises,
  seq           bigint NOT NULL,
  hash          bytea NOT NULL
);

CREATE TABLE audit_streams (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id   uuid NOT NULL REFERENCES enterprises,
  name            text NOT NULL CHECK (name ~ '^[A-Za-z0-9][A-Za-z0-9 ._-]{0,99}$'),
  kind            text NOT NULL CHECK (kind IN ('https', 'splunk_hec')),
  url             text NOT NULL CHECK (url ~ '^https://'),
  secret          text NOT NULL,
  enabled         boolean NOT NULL DEFAULT true,
  delivered_seq   bigint NOT NULL DEFAULT 0,
  last_error      text NOT NULL DEFAULT '',
  last_attempt_at timestamptz,
  last_success_at timestamptz,
  created_by      uuid REFERENCES principals,
  created_at      timestamptz NOT NULL,
  updated_at      timestamptz NOT NULL,
  deleted_at      timestamptz
);
CREATE UNIQUE INDEX audit_streams_name ON audit_streams (enterprise_id, lower(name)) WHERE deleted_at IS NULL;

ALTER TABLE enterprises ADD COLUMN audit_retention_days int CHECK (audit_retention_days >= 30);

-- Anchors and chain starts are written only by the worker's functions.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_never_changed() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_TABLE_NAME = 'audit_chain_starts' AND TG_OP = 'UPDATE' AND NEW.seq > OLD.seq THEN
    RETURN NEW;
  END IF;
  RAISE EXCEPTION '% rows are never changed or deleted', TG_TABLE_NAME USING ERRCODE = 'insufficient_privilege';
END $$;
-- +goose StatementEnd
CREATE TRIGGER audit_anchors_immutable BEFORE UPDATE OR DELETE ON audit_anchors
  FOR EACH ROW EXECUTE FUNCTION hagane_audit_never_changed();
CREATE TRIGGER audit_chain_starts_forward BEFORE UPDATE OR DELETE ON audit_chain_starts
  FOR EACH ROW EXECUTE FUNCTION hagane_audit_never_changed();

ALTER TABLE audit_anchors ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_chain_starts ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_streams ENABLE ROW LEVEL SECURITY;
CREATE POLICY audit_anchors_read ON audit_anchors FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.audit.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY audit_chain_starts_read ON audit_chain_starts FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());
CREATE POLICY audit_streams_read ON audit_streams FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.audit.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY audit_streams_insert ON audit_streams FOR INSERT TO hagane_app
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.audit.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY audit_streams_update ON audit_streams FOR UPDATE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.audit.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
GRANT SELECT ON audit_anchors, audit_chain_starts TO hagane_app;
GRANT SELECT, INSERT, UPDATE ON audit_streams TO hagane_app;

-- Chaining continues from the chain's start when retention has removed
-- every record.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_chain() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  last_seq bigint;
  last_hash bytea;
BEGIN
  -- One insert per enterprise at a time, until the transaction ends.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_audit:' || NEW.enterprise_id::text, 0));
  SELECT seq, hash INTO last_seq, last_hash FROM audit_log WHERE enterprise_id = NEW.enterprise_id ORDER BY seq DESC LIMIT 1;
  IF last_seq IS NULL THEN
    SELECT seq, hash INTO last_seq, last_hash FROM audit_chain_starts WHERE enterprise_id = NEW.enterprise_id;
  END IF;
  NEW.seq := coalesce(last_seq, 0) + 1;
  NEW.prev_hash := coalesce(last_hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea);
  NEW.hash := hagane_audit_hash(NEW.prev_hash, NEW);
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- Sets enterprise eid's retention (NULL keeps records forever), for one
-- with enterprise.audit.write.
-- +goose StatementBegin
CREATE FUNCTION hagane_set_audit_retention(eid uuid, days int) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.audit.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN false;
  END IF;
  UPDATE enterprises SET audit_retention_days = days WHERE id = eid;
  RETURN true;
END $$;
-- +goose StatementEnd

-- The request's enterprise's audit settings and where its chain stands.
CREATE FUNCTION hagane_audit_status(eid uuid,
  OUT retention_days int, OUT head_seq bigint, OUT anchored_seq bigint, OUT anchored_at timestamptz,
  OUT pruned_through bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT e.audit_retention_days,
    coalesce((SELECT max(seq) FROM audit_log WHERE enterprise_id = e.id), 0),
    coalesce((SELECT max(seq) FROM audit_anchors WHERE enterprise_id = e.id), 0),
    (SELECT at FROM audit_anchors WHERE enterprise_id = e.id ORDER BY seq DESC LIMIT 1),
    coalesce((SELECT seq FROM audit_chain_starts WHERE enterprise_id = e.id), 0)
  FROM enterprises e
  WHERE e.id = eid AND (eid = hagane_current_enterprise() OR hagane_current_principal() IS NULL)
$$;

-- ---- The worker's ----

-- Each enterprise's chain head where it is past its last anchor.
CREATE FUNCTION hagane_audit_unanchored()
RETURNS TABLE (enterprise_id uuid, slug text, seq bigint, hash bytea)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT e.id, e.slug, h.seq, h.hash
  FROM enterprises e
  CROSS JOIN LATERAL (SELECT a.seq, a.hash FROM audit_log a WHERE a.enterprise_id = e.id ORDER BY a.seq DESC LIMIT 1) h
  WHERE hagane_current_principal() IS NULL
    AND h.seq > coalesce((SELECT max(an.seq) FROM audit_anchors an WHERE an.enterprise_id = e.id), 0)
$$;

-- Records an anchor, if the hash is the record's.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_record_anchor(eid uuid, s bigint, h bytea, at timestamptz, loc text, until timestamptz)
RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL
     OR NOT EXISTS (SELECT 1 FROM audit_log WHERE enterprise_id = eid AND seq = s AND hash = h) THEN
    RETURN false;
  END IF;
  INSERT INTO audit_anchors (enterprise_id, seq, hash, at, location, retain_until) VALUES (eid, s, h, at, loc, until)
  ON CONFLICT DO NOTHING;
  RETURN true;
END $$;
-- +goose StatementEnd

-- The enabled streams with records to deliver.
CREATE FUNCTION hagane_audit_pending_streams()
RETURNS TABLE (id uuid, enterprise_id uuid, slug text, kind text, url text, secret text, delivered_seq bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.enterprise_id, e.slug, s.kind, s.url, s.secret, s.delivered_seq
  FROM audit_streams s JOIN enterprises e ON e.id = s.enterprise_id
  WHERE hagane_current_principal() IS NULL AND s.enabled AND s.deleted_at IS NULL
    AND EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = s.enterprise_id AND a.seq > s.delivered_seq)
$$;

-- The next records a stream is to deliver, in order.
CREATE FUNCTION hagane_audit_stream_batch(sid uuid, lim int)
RETURNS SETOF audit_log
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.* FROM audit_streams s JOIN audit_log a ON a.enterprise_id = s.enterprise_id AND a.seq > s.delivered_seq
  WHERE hagane_current_principal() IS NULL AND s.id = sid
  ORDER BY a.seq
  LIMIT lim
$$;

-- Records a delivery attempt: through seq on success (err ''), or the error.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_stream_result(sid uuid, through bigint, err text, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  IF err = '' THEN
    UPDATE audit_streams SET delivered_seq = greatest(delivered_seq, through), last_error = '', last_attempt_at = at,
      last_success_at = at
    WHERE id = sid;
  ELSE
    UPDATE audit_streams SET last_error = left(err, 1000), last_attempt_at = at WHERE id = sid;
  END IF;
END $$;
-- +goose StatementEnd

-- Removes each enterprise's records past its retention, through the
-- newest anchored record that old which every enabled stream has
-- delivered, and records that it did (audit.pruned, at the chain's end).
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_prune(now_ timestamptz)
RETURNS TABLE (enterprise_id uuid, through bigint, removed bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  e enterprises;
  upto bigint;
  h bytea;
  n bigint;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  FOR e IN SELECT * FROM enterprises WHERE audit_retention_days IS NOT NULL LOOP
    SELECT an.seq, an.hash INTO upto, h
    FROM audit_anchors an JOIN audit_log a ON a.enterprise_id = an.enterprise_id AND a.seq = an.seq
    WHERE an.enterprise_id = e.id AND a.at < now_ - make_interval(days => e.audit_retention_days)
      AND an.seq <= coalesce((SELECT min(s.delivered_seq) FROM audit_streams s
                              WHERE s.enterprise_id = e.id AND s.enabled AND s.deleted_at IS NULL), an.seq)
    ORDER BY an.seq DESC LIMIT 1;
    IF upto IS NULL OR upto <= coalesce((SELECT c.seq FROM audit_chain_starts c WHERE c.enterprise_id = e.id), 0) THEN
      CONTINUE;
    END IF;
    PERFORM set_config('hagane.audit_maintenance', 'on', true);
    DELETE FROM audit_log a WHERE a.enterprise_id = e.id AND a.seq <= upto;
    GET DIAGNOSTICS n = ROW_COUNT;
    PERFORM set_config('hagane.audit_maintenance', 'off', true);
    INSERT INTO audit_chain_starts AS c (enterprise_id, seq, hash) VALUES (e.id, upto, h)
    ON CONFLICT ON CONSTRAINT audit_chain_starts_pkey DO UPDATE SET seq = EXCLUDED.seq, hash = EXCLUDED.hash;
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
    VALUES (e.id, now_, 'audit.pruned', 'retention', 'hagane', 'system', 'enterprise:' || e.id,
      jsonb_build_object('through_seq', upto, 'removed', n, 'retention_days', e.audit_retention_days));
    enterprise_id := e.id; through := upto; removed := n;
    RETURN NEXT;
  END LOOP;
END $$;
-- +goose StatementEnd

-- Verify, again: from the chain's start when records were pruned, and
-- each anchored record against its anchor.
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
    SELECT hash INTO prev FROM audit_log WHERE enterprise_id = eid AND seq = want - 1;
    IF NOT FOUND THEN
      broken_at := want - 1;
      RETURN;
    END IF;
  ELSE
    prev := '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea;
  END IF;
  first_seq := want;
  FOR r IN SELECT * FROM audit_log WHERE enterprise_id = eid AND seq >= want ORDER BY seq LOOP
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

REVOKE ALL ON FUNCTION hagane_set_audit_retention(uuid, int), hagane_audit_status(uuid), hagane_audit_unanchored(),
  hagane_audit_record_anchor(uuid, bigint, bytea, timestamptz, text, timestamptz), hagane_audit_pending_streams(),
  hagane_audit_stream_batch(uuid, int), hagane_audit_stream_result(uuid, bigint, text, timestamptz),
  hagane_audit_prune(timestamptz), hagane_audit_verify(uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_set_audit_retention(uuid, int), hagane_audit_status(uuid), hagane_audit_unanchored(),
  hagane_audit_record_anchor(uuid, bigint, bytea, timestamptz, text, timestamptz), hagane_audit_pending_streams(),
  hagane_audit_stream_batch(uuid, int), hagane_audit_stream_result(uuid, bigint, text, timestamptz),
  hagane_audit_prune(timestamptz), hagane_audit_verify(uuid, bigint) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_audit_verify(uuid, bigint);
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_verify(eid uuid, from_seq bigint,
  OUT checked bigint, OUT broken_at bigint, OUT last_seq bigint, OUT last_hash bytea)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r audit_log;
  prev bytea;
  want bigint := greatest(from_seq, 1);
BEGIN
  checked := 0;
  IF eid IS DISTINCT FROM hagane_current_enterprise() AND hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  IF want > 1 THEN
    SELECT hash INTO prev FROM audit_log WHERE enterprise_id = eid AND seq = want - 1;
    IF NOT FOUND THEN
      broken_at := want - 1;
      RETURN;
    END IF;
  ELSE
    prev := '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea;
  END IF;
  FOR r IN SELECT * FROM audit_log WHERE enterprise_id = eid AND seq >= want ORDER BY seq LOOP
    IF r.seq <> want OR r.prev_hash <> prev OR r.hash <> hagane_audit_hash(prev, r) THEN
      broken_at := least(r.seq, want);
      RETURN;
    END IF;
    checked := checked + 1;
    last_seq := r.seq;
    last_hash := r.hash;
    prev := r.hash;
    want := want + 1;
  END LOOP;
END $$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION hagane_audit_verify(uuid, bigint) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_chain() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  last audit_log;
BEGIN
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_audit:' || NEW.enterprise_id::text, 0));
  SELECT * INTO last FROM audit_log WHERE enterprise_id = NEW.enterprise_id ORDER BY seq DESC LIMIT 1;
  NEW.seq := coalesce(last.seq, 0) + 1;
  NEW.prev_hash := coalesce(last.hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea);
  NEW.hash := hagane_audit_hash(NEW.prev_hash, NEW);
  RETURN NEW;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_audit_prune(timestamptz);
DROP FUNCTION hagane_audit_stream_result(uuid, bigint, text, timestamptz);
DROP FUNCTION hagane_audit_stream_batch(uuid, int);
DROP FUNCTION hagane_audit_pending_streams();
DROP FUNCTION hagane_audit_record_anchor(uuid, bigint, bytea, timestamptz, text, timestamptz);
DROP FUNCTION hagane_audit_unanchored();
DROP FUNCTION hagane_audit_status(uuid);
DROP FUNCTION hagane_set_audit_retention(uuid, int);
ALTER TABLE enterprises DROP COLUMN audit_retention_days;
DROP TABLE audit_streams, audit_chain_starts, audit_anchors;
DROP FUNCTION hagane_audit_never_changed();
