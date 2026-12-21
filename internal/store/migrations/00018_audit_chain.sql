-- +goose Up
-- The audit log becomes tamper-evident and readable through the API.
--
-- Each enterprise's records form a hash chain: seq counts them from 1, and
-- hash = sha256(prev_hash || the record's canonical form), prev_hash being
-- the previous record's hash (32 zero bytes for the first). The canonical
-- form is the UTF-8 text of a JSON array of the fields in a fixed order
-- (hagane_audit_canonical), with at as microseconds since the epoch, so a
-- verifier outside the database can recompute it. A trigger fills the
-- three columns on insert, one insert per enterprise at a time; records
-- can't be changed or deleted (hagane_audit_immutable), even by the owner,
-- unless a maintenance session says so. Anchors exported to object storage
-- come with the SIEM export.
--
-- org_id says which org a record is about, so an org's owners can read
-- the records of their org and no others.
ALTER TABLE audit_log
  ADD COLUMN org_id    uuid,
  ADD COLUMN seq       bigint,
  ADD COLUMN prev_hash bytea,
  ADD COLUMN hash      bytea;

CREATE FUNCTION hagane_audit_canonical(a audit_log) RETURNS bytea
LANGUAGE sql IMMUTABLE AS $$
  SELECT convert_to(json_build_array(
    a.enterprise_id, a.seq, (extract(epoch FROM a.at) * 1000000)::bigint, a.event, a.operation,
    a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_of, a.on_behalf_login, a.credential_id,
    a.resource, a.approval_id, a.approved_by, a.approved_by_login, a.source_ip, a.user_agent,
    a.detail, a.org_id)::text, 'UTF8')
$$;

CREATE FUNCTION hagane_audit_hash(prev bytea, a audit_log) RETURNS bytea
LANGUAGE sql IMMUTABLE AS $$
  SELECT sha256(prev || hagane_audit_canonical(a))
$$;

-- +goose StatementBegin
CREATE FUNCTION hagane_audit_chain() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  last audit_log;
BEGIN
  -- One insert per enterprise at a time, until the transaction ends.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_audit:' || NEW.enterprise_id::text, 0));
  SELECT * INTO last FROM audit_log WHERE enterprise_id = NEW.enterprise_id ORDER BY seq DESC LIMIT 1;
  NEW.seq := coalesce(last.seq, 0) + 1;
  NEW.prev_hash := coalesce(last.hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea);
  NEW.hash := hagane_audit_hash(NEW.prev_hash, NEW);
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_audit_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('hagane.audit_maintenance', true) IS DISTINCT FROM 'on' THEN
    RAISE EXCEPTION 'audit records are never changed or deleted' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN CASE TG_OP WHEN 'DELETE' THEN OLD ELSE NEW END;
END $$;
-- +goose StatementEnd

-- Chain what is there, in the order it was written.
-- +goose StatementBegin
DO $$
DECLARE
  r audit_log;
  prev bytea;
  n bigint;
  e uuid;
BEGIN
  FOR e IN SELECT DISTINCT enterprise_id FROM audit_log LOOP
    prev := '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea;
    n := 0;
    FOR r IN SELECT * FROM audit_log WHERE enterprise_id = e ORDER BY id LOOP
      n := n + 1;
      r.seq := n;
      r.prev_hash := prev;
      r.hash := hagane_audit_hash(prev, r);
      UPDATE audit_log SET seq = r.seq, prev_hash = r.prev_hash, hash = r.hash WHERE id = r.id;
      prev := r.hash;
    END LOOP;
  END LOOP;
END $$;
-- +goose StatementEnd

ALTER TABLE audit_log ALTER COLUMN seq SET NOT NULL, ALTER COLUMN prev_hash SET NOT NULL, ALTER COLUMN hash SET NOT NULL;
CREATE UNIQUE INDEX audit_log_chain ON audit_log (enterprise_id, seq);
CREATE INDEX audit_log_org ON audit_log (org_id, seq) WHERE org_id IS NOT NULL;
CREATE TRIGGER audit_log_chain BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION hagane_audit_chain();
CREATE TRIGGER audit_log_immutable BEFORE UPDATE OR DELETE ON audit_log FOR EACH ROW EXECUTE FUNCTION hagane_audit_immutable();

-- Recomputes enterprise eid's chain from seq from_seq (1 for all of it):
-- how many records it checked, the first whose hash or link is wrong (or
-- that is missing: a gap in seq), and the last seq and hash it reached.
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

-- An evaluate-mode ruleset's audit record (00017) now says which org.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_ruleset_evaluated(gp bigint, grid bigint, rs uuid, op text, ref text, rule text, at timestamptz)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pr principals;
  r  repos;
BEGIN
  SELECT * INTO pr FROM principals WHERE gitdb_id = gp;
  SELECT * INTO r FROM repos WHERE gitdb_id = grid;
  IF r.id IS NULL THEN
    RETURN;
  END IF;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, on_behalf_of,
    on_behalf_login, resource, detail)
  VALUES (r.enterprise_id, r.org_id, at, 'ruleset.evaluated', 'git', pr.id, coalesce(pr.login, ''), coalesce(pr.kind, ''),
    pr.on_behalf_of, coalesce((SELECT login FROM principals WHERE id = pr.on_behalf_of), ''), 'repo:' || r.id,
    jsonb_build_object('ruleset', rs, 'op', op, 'ref', ref, 'rule', rule));
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_audit_chain(), hagane_audit_immutable(), hagane_audit_verify(uuid, bigint),
  hagane_audit_canonical(audit_log), hagane_audit_hash(bytea, audit_log) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_verify(uuid, bigint), hagane_audit_canonical(audit_log),
  hagane_audit_hash(bytea, audit_log) TO hagane_app;

-- +goose Down
DROP TRIGGER audit_log_immutable ON audit_log;
DROP TRIGGER audit_log_chain ON audit_log;
DROP FUNCTION hagane_audit_verify(uuid, bigint);
DROP FUNCTION hagane_audit_immutable();
DROP FUNCTION hagane_audit_chain();
DROP FUNCTION hagane_audit_hash(bytea, audit_log);
DROP FUNCTION hagane_audit_canonical(audit_log);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_ruleset_evaluated(gp bigint, grid bigint, rs uuid, op text, ref text, rule text, at timestamptz)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pr principals;
  r  repos;
BEGIN
  SELECT * INTO pr FROM principals WHERE gitdb_id = gp;
  SELECT * INTO r FROM repos WHERE gitdb_id = grid;
  IF r.id IS NULL THEN
    RETURN;
  END IF;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, on_behalf_of,
    on_behalf_login, resource, detail)
  VALUES (r.enterprise_id, at, 'ruleset.evaluated', 'git', pr.id, coalesce(pr.login, ''), coalesce(pr.kind, ''),
    pr.on_behalf_of, coalesce((SELECT login FROM principals WHERE id = pr.on_behalf_of), ''), 'repo:' || r.id,
    jsonb_build_object('ruleset', rs, 'op', op, 'ref', ref, 'rule', rule));
END $$;
-- +goose StatementEnd
DROP INDEX audit_log_org;
DROP INDEX audit_log_chain;
ALTER TABLE audit_log DROP COLUMN hash, DROP COLUMN prev_hash, DROP COLUMN seq, DROP COLUMN org_id;
