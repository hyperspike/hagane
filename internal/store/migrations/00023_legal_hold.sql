-- +goose Up
-- Legal hold and the purge of soft-deleted data (architecture §7). A
-- deleted repo is restorable for its enterprise's deleted_retention_days
-- (90 by default); then the purge worker erases it from gitdb and Hagane.
-- A legal hold, placed by the enterprise's owners on the enterprise, an
-- org or a repo, stops that: nothing it covers is purged while it is
-- active, and while any hold in an enterprise is active its audit log is
-- not pruned either. Holds are never edited or deleted, only released.
--
-- A repo hold names the repos the name had when it was placed, live or
-- deleted, by id, so renaming one doesn't escape it. An org hold covers
-- the org's repos and those it has transferred away. Holds are seen only
-- by those who may read them: a held repo's admins notice nothing.

ALTER TABLE enterprises ADD COLUMN deleted_retention_days int NOT NULL DEFAULT 90
  CHECK (deleted_retention_days BETWEEN 7 AND 3650);

CREATE TABLE legal_holds (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  scope         text NOT NULL CHECK (scope IN ('enterprise', 'org', 'repo')),
  org_id        uuid,
  -- For a repo hold: the name as given, and the repos it named.
  repo_name     text NOT NULL DEFAULT '',
  repo_ids      uuid[] NOT NULL DEFAULT '{}',
  reason        text NOT NULL CHECK (length(reason) BETWEEN 1 AND 2000),
  created_by    uuid REFERENCES principals,
  created_at    timestamptz NOT NULL,
  released_at   timestamptz,
  released_by   uuid REFERENCES principals,
  CHECK ((scope = 'enterprise') = (org_id IS NULL)),
  CHECK ((scope = 'repo') = (repo_name <> '')),
  CHECK (scope <> 'repo' OR cardinality(repo_ids) > 0),
  CHECK ((released_at IS NULL) = (released_by IS NULL)),
  FOREIGN KEY (org_id, enterprise_id) REFERENCES orgs (id, enterprise_id)
);
CREATE INDEX legal_holds_active ON legal_holds (enterprise_id) WHERE released_at IS NULL;

ALTER TABLE legal_holds ENABLE ROW LEVEL SECURITY;
CREATE POLICY legal_holds_read ON legal_holds FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.holds.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
GRANT SELECT ON legal_holds TO hagane_app;

-- A hold is released once and otherwise never changes or goes.
-- +goose StatementBegin
CREATE FUNCTION hagane_legal_hold_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    RAISE EXCEPTION 'legal holds are never deleted' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF OLD.released_at IS NOT NULL OR NEW.released_at IS NULL
     OR (NEW.id, NEW.enterprise_id, NEW.scope, NEW.org_id, NEW.repo_name, NEW.repo_ids, NEW.reason, NEW.created_by, NEW.created_at)
        IS DISTINCT FROM
        (OLD.id, OLD.enterprise_id, OLD.scope, OLD.org_id, OLD.repo_name, OLD.repo_ids, OLD.reason, OLD.created_by, OLD.created_at) THEN
    RAISE EXCEPTION 'a legal hold can only be released, once' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER legal_holds_immutable BEFORE UPDATE OR DELETE ON legal_holds
  FOR EACH ROW EXECUTE FUNCTION hagane_legal_hold_immutable();

-- Whether an active hold covers repo rid (of org oid, enterprise eid).
CREATE FUNCTION hagane_hold_covers(eid uuid, oid uuid, rid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (
    SELECT 1 FROM legal_holds h
    WHERE h.enterprise_id = eid AND h.released_at IS NULL
      AND (h.scope = 'enterprise'
        OR (h.scope = 'repo' AND rid = ANY(h.repo_ids))
        OR (h.scope = 'org' AND (h.org_id = oid OR EXISTS (
              SELECT 1 FROM repo_transfers t WHERE t.repo_id = rid AND t.from_org = h.org_id AND t.state = 'completed')))))
$$;

-- Holds and purges of an enterprise take turns, so a hold placed while a
-- repo is being purged waits for it, and a purge after it sees the hold.
CREATE FUNCTION hagane_hold_lock(eid uuid) RETURNS void
LANGUAGE sql VOLATILE SET search_path = public, pg_temp AS $$
  SELECT pg_advisory_xact_lock(hashtextextended('hagane_legal_hold:' || eid::text, 0))
$$;

-- Places a hold for the request's principal. problem is '' on success, or
-- forbidden, org_not_found or repo_not_found.
-- +goose StatementBegin
CREATE FUNCTION hagane_place_hold(eid uuid, scope_ text, org_login text, repo text, why text, at timestamptz,
  OUT hold_id uuid, OUT problem text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  oid uuid;
  ids uuid[] := '{}';
BEGIN
  problem := '';
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.holds.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  IF scope_ <> 'enterprise' THEN
    SELECT o.id INTO oid FROM orgs o WHERE o.enterprise_id = eid AND lower(o.login) = lower(org_login);
    IF oid IS NULL THEN
      problem := 'org_not_found';
      RETURN;
    END IF;
  END IF;
  PERFORM hagane_hold_lock(eid);
  IF scope_ = 'repo' THEN
    SELECT coalesce(array_agg(r.id ORDER BY r.created_at), '{}') INTO ids
    FROM repos r WHERE r.org_id = oid AND lower(r.name) = lower(repo);
    IF cardinality(ids) = 0 THEN
      problem := 'repo_not_found';
      RETURN;
    END IF;
  END IF;
  INSERT INTO legal_holds (enterprise_id, scope, org_id, repo_name, repo_ids, reason, created_by, created_at)
  VALUES (eid, scope_, oid, CASE WHEN scope_ = 'repo' THEN repo ELSE '' END, ids, why, hagane_current_principal(), at)
  RETURNING id INTO hold_id;
END $$;
-- +goose StatementEnd

-- Releases hold hid for the request's principal: false if it may not, or
-- there is no such active hold.
-- +goose StatementBegin
CREATE FUNCTION hagane_release_hold(eid uuid, hid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.holds.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN false;
  END IF;
  UPDATE legal_holds SET released_at = at, released_by = hagane_current_principal()
  WHERE id = hid AND enterprise_id = eid AND released_at IS NULL;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_set_deleted_retention(eid uuid, days int) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.retention.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN false;
  END IF;
  UPDATE enterprises SET deleted_retention_days = days WHERE id = eid;
  RETURN true;
END $$;
-- +goose StatementEnd

-- For the purge worker: deleted repos past their enterprise's retention
-- and not held.
CREATE FUNCTION hagane_purge_due(at timestamptz) RETURNS TABLE (id uuid, enterprise_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, r.enterprise_id FROM repos r JOIN enterprises e ON e.id = r.enterprise_id
  WHERE hagane_current_principal() IS NULL AND r.deleted_at IS NOT NULL
    AND r.deleted_at < at - make_interval(days => e.deleted_retention_days)
    AND NOT hagane_hold_covers(r.enterprise_id, r.org_id, r.id)
  ORDER BY r.deleted_at
$$;

-- Claims repo rid for purging, in the worker's transaction: locks it and
-- its enterprise's holds, and checks again that it is due and not held.
-- claimed false: leave it.
-- +goose StatementBegin
CREATE FUNCTION hagane_purge_claim(rid uuid, at timestamptz, OUT claimed boolean, OUT gitdb_id bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r repos;
  days int;
BEGIN
  claimed := false;
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  SELECT * INTO r FROM repos WHERE id = rid;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  PERFORM hagane_hold_lock(r.enterprise_id);
  SELECT * INTO r FROM repos WHERE id = rid FOR UPDATE;
  SELECT e.deleted_retention_days INTO days FROM enterprises e WHERE e.id = r.enterprise_id;
  IF r.deleted_at IS NULL OR r.deleted_at >= at - make_interval(days => days)
     OR hagane_hold_covers(r.enterprise_id, r.org_id, r.id) THEN
    RETURN;
  END IF;
  claimed := true;
  gitdb_id := r.gitdb_id;
END $$;
-- +goose StatementEnd

-- Erases claimed repo rid from Hagane, once gitdb has, and records it.
-- +goose StatementBegin
CREATE FUNCTION hagane_purge_repo(rid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r repos;
  org text;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN false;
  END IF;
  SELECT * INTO r FROM repos WHERE id = rid AND deleted_at IS NOT NULL FOR UPDATE;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  SELECT o.login INTO org FROM orgs o WHERE o.id = r.org_id;
  DELETE FROM repo_grants WHERE repo_id = rid;
  DELETE FROM team_repo_grants WHERE repo_id = rid;
  DELETE FROM deleted_branches WHERE repo_id = rid;
  DELETE FROM repo_transfers WHERE repo_id = rid;
  DELETE FROM rulesets WHERE repo_id = rid;
  DELETE FROM repos WHERE id = rid;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (r.enterprise_id, at, 'repo.purged', 'retention', 'hagane', 'system', 'repo:' || org || '/' || r.name,
    jsonb_build_object('repo_id', r.id, 'deleted_at', r.deleted_at, 'gitdb_id', r.gitdb_id));
  RETURN true;
END $$;
-- +goose StatementEnd

-- Forgets the restore points of branches deleted past retention, but not
-- in held repos.
CREATE FUNCTION hagane_purge_branches(at timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH d AS (
    DELETE FROM deleted_branches b USING repos r, enterprises e
    WHERE hagane_current_principal() IS NULL AND r.id = b.repo_id AND e.id = r.enterprise_id
      AND b.deleted_at < at - make_interval(days => e.deleted_retention_days)
      AND NOT hagane_hold_covers(r.enterprise_id, r.org_id, r.id)
    RETURNING 1)
  SELECT count(*) FROM d
$$;

-- The audit log's retention (00020), again: not while a hold is active.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_prune(now_ timestamptz)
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
  FOR e IN SELECT * FROM enterprises en WHERE en.audit_retention_days IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM legal_holds lh WHERE lh.enterprise_id = en.id AND lh.released_at IS NULL) LOOP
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

REVOKE ALL ON FUNCTION hagane_hold_covers(uuid, uuid, uuid), hagane_hold_lock(uuid),
  hagane_place_hold(uuid, text, text, text, text, timestamptz), hagane_release_hold(uuid, uuid, timestamptz),
  hagane_set_deleted_retention(uuid, int), hagane_purge_due(timestamptz), hagane_purge_claim(uuid, timestamptz),
  hagane_purge_repo(uuid, timestamptz), hagane_purge_branches(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_place_hold(uuid, text, text, text, text, timestamptz),
  hagane_release_hold(uuid, uuid, timestamptz), hagane_set_deleted_retention(uuid, int), hagane_purge_due(timestamptz),
  hagane_purge_claim(uuid, timestamptz), hagane_purge_repo(uuid, timestamptz), hagane_purge_branches(timestamptz)
  TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_prune(now_ timestamptz)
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
DROP FUNCTION hagane_purge_branches(timestamptz);
DROP FUNCTION hagane_purge_repo(uuid, timestamptz);
DROP FUNCTION hagane_purge_claim(uuid, timestamptz);
DROP FUNCTION hagane_purge_due(timestamptz);
DROP FUNCTION hagane_set_deleted_retention(uuid, int);
DROP FUNCTION hagane_release_hold(uuid, uuid, timestamptz);
DROP FUNCTION hagane_place_hold(uuid, text, text, text, text, timestamptz);
DROP FUNCTION hagane_hold_lock(uuid);
DROP FUNCTION hagane_hold_covers(uuid, uuid, uuid);
DROP TABLE legal_holds;
DROP FUNCTION hagane_legal_hold_immutable();
ALTER TABLE enterprises DROP COLUMN deleted_retention_days;
