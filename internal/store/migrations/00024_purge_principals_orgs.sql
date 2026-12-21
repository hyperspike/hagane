-- +goose Up
-- Deleting orgs, and purging users, bots, agents and orgs once their
-- enterprise's deleted_retention_days have passed (00023 did repos).
--
-- Deleting an org (its owners) soft-deletes it with its live repos, bots
-- and agents, marking them deleted_with_org, and revokes the bots' and
-- agents' credentials. Nothing is reachable while it is deleted, over the
-- API or git (gitdb asks Hagane, which refuses deleted repos), so gitdb is
-- not told. The enterprise's owners may restore it, with exactly what went
-- with it, until its retention passes; credentials stay revoked.
--
-- Purging a principal erases it from gitdb (EraseUser) and leaves a
-- tombstone here, so the many rows naming it still resolve: login
-- deleted-<id>, no display name, description or SPIFFE ID, and no
-- credentials, identities, SCIM record, memberships or grants. Its login
-- is free again. The audit log keeps the login it had when it acted, until
-- the audit log's own retention removes those records.
--
-- Purging an org waits for its repos and principals to be purged, then
-- erases it from gitdb (EraseOrg: its replicas, pools, backups and key)
-- and leaves a tombstone, deleted-org-<id>, without teams, members or
-- rulesets.
--
-- Legal holds gain a user scope, which also covers the user's agents; an
-- org hold covers the org's bots and agents and the org itself.

ALTER TABLE orgs ADD COLUMN purged_at timestamptz;
ALTER TABLE repos ADD COLUMN deleted_with_org boolean NOT NULL DEFAULT false;
ALTER TABLE principals ADD COLUMN purged_at timestamptz,
  ADD COLUMN deleted_with_org boolean NOT NULL DEFAULT false;

ALTER TABLE legal_holds ADD COLUMN principal_id uuid REFERENCES principals;
ALTER TABLE legal_holds DROP CONSTRAINT legal_holds_scope_check,
  ADD CONSTRAINT legal_holds_scope_check CHECK (scope IN ('enterprise', 'org', 'repo', 'user'));
ALTER TABLE legal_holds DROP CONSTRAINT legal_holds_check,
  ADD CONSTRAINT legal_holds_org CHECK ((scope IN ('enterprise', 'user')) = (org_id IS NULL)),
  ADD CONSTRAINT legal_holds_user CHECK ((scope = 'user') = (principal_id IS NOT NULL));

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_legal_hold_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    RAISE EXCEPTION 'legal holds are never deleted' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF OLD.released_at IS NOT NULL OR NEW.released_at IS NULL
     OR (NEW.id, NEW.enterprise_id, NEW.scope, NEW.org_id, NEW.repo_name, NEW.repo_ids, NEW.principal_id, NEW.reason,
         NEW.created_by, NEW.created_at)
        IS DISTINCT FROM
        (OLD.id, OLD.enterprise_id, OLD.scope, OLD.org_id, OLD.repo_name, OLD.repo_ids, OLD.principal_id, OLD.reason,
         OLD.created_by, OLD.created_at) THEN
    RAISE EXCEPTION 'a legal hold can only be released, once' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- Whether an active hold covers principal pid: the enterprise, the
-- principal, the human an agent acts for, or the org a bot or agent
-- belongs to.
CREATE FUNCTION hagane_principal_held(pid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (
    SELECT 1 FROM principals p JOIN legal_holds h ON h.enterprise_id = p.enterprise_id AND h.released_at IS NULL
    WHERE p.id = pid
      AND (h.scope = 'enterprise'
        OR (h.scope = 'user' AND h.principal_id IN (p.id, p.on_behalf_of))
        OR (h.scope = 'org' AND h.org_id = p.org_id)))
$$;

CREATE FUNCTION hagane_org_held(oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (
    SELECT 1 FROM orgs o JOIN legal_holds h ON h.enterprise_id = o.enterprise_id AND h.released_at IS NULL
    WHERE o.id = oid AND (h.scope = 'enterprise' OR (h.scope = 'org' AND h.org_id = o.id)))
$$;

-- An org's repos are found under it only while it is live: a repo deleted
-- with its org comes back only with the org (00001's function, again).
CREATE OR REPLACE FUNCTION hagane_authorize_repo(owner text, repo_name text, rid uuid)
RETURNS TABLE (repo_id uuid, deleted boolean, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH r AS (
    SELECT r.id, r.deleted_at IS NOT NULL AS deleted
    FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE o.deleted_at IS NULL
      AND ((rid IS NOT NULL AND r.id = rid)
        OR (rid IS NULL AND lower(o.login) = lower(owner) AND lower(r.name) = lower(repo_name)))
    ORDER BY r.deleted_at IS NOT NULL, r.deleted_at DESC
    LIMIT 1
  )
  SELECT r.id, r.deleted,
         hagane_effective_repo_perms(hagane_current_principal(), hagane_current_credential(), r.id),
         hagane_principal_repo_perms(hagane_current_principal(), r.id)
  FROM r
$$;

-- Deletes org oid for the request's principal, an owner of it. false: it
-- may not.
-- +goose StatementBegin
CREATE FUNCTION hagane_delete_org(oid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT 'org.delete' = ANY(hagane_principal_org_perms(hagane_current_principal(), oid)) THEN
    RETURN false;
  END IF;
  UPDATE orgs SET deleted_at = at WHERE id = oid AND deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  UPDATE repos SET deleted_at = at, deleted_with_org = true, version = version + 1
  WHERE org_id = oid AND deleted_at IS NULL;
  UPDATE principals SET deleted_at = at, deleted_with_org = true WHERE org_id = oid AND deleted_at IS NULL;
  UPDATE credentials c SET revoked_at = at FROM principals p
  WHERE c.principal_id = p.id AND p.org_id = oid AND c.revoked_at IS NULL;
  UPDATE repo_transfers SET state = 'cancelled', decided_at = at, decided_by = hagane_current_principal()
  WHERE state = 'pending' AND (from_org = oid OR to_org = oid);
  RETURN true;
END $$;
-- +goose StatementEnd

-- The request's enterprise's deleted orgs, for its owners.
CREATE FUNCTION hagane_deleted_orgs(eid uuid)
RETURNS TABLE (id uuid, login text, name text, deleted_at timestamptz, purge_after timestamptz, repos bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.id, o.login, o.name, o.deleted_at, o.deleted_at + make_interval(days => e.deleted_retention_days),
    (SELECT count(*) FROM repos r WHERE r.org_id = o.id AND r.deleted_with_org)
  FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id
  WHERE o.enterprise_id = eid AND eid = hagane_current_enterprise() AND o.deleted_at IS NOT NULL AND o.purged_at IS NULL
    AND 'enterprise.orgs.restore' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid))
  ORDER BY o.deleted_at DESC, o.login
$$;

-- Restores a deleted org of the request's enterprise, with what was
-- deleted with it. problem: '' on success, forbidden, not_found or
-- expired (past retention: being purged).
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_org(eid uuid, org_login text, at timestamptz, OUT org_id uuid, OUT problem text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  o orgs;
  days int;
BEGIN
  problem := '';
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.orgs.restore' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  PERFORM hagane_hold_lock(eid);
  SELECT * INTO o FROM orgs WHERE enterprise_id = eid AND lower(login) = lower(org_login)
    AND deleted_at IS NOT NULL AND purged_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    problem := 'not_found';
    RETURN;
  END IF;
  SELECT deleted_retention_days INTO days FROM enterprises WHERE id = eid;
  IF o.deleted_at < at - make_interval(days => days) THEN
    problem := 'expired';
    RETURN;
  END IF;
  UPDATE orgs SET deleted_at = NULL WHERE id = o.id;
  UPDATE repos SET deleted_at = NULL, deleted_with_org = false, version = version + 1, updated_at = at
  WHERE repos.org_id = o.id AND deleted_with_org;
  UPDATE principals SET deleted_at = NULL, deleted_with_org = false WHERE principals.org_id = o.id AND deleted_with_org;
  org_id := o.id;
END $$;
-- +goose StatementEnd

-- Holds, again (00023's, with users).
DROP FUNCTION hagane_place_hold(uuid, text, text, text, text, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_place_hold(eid uuid, scope_ text, org_login text, repo text, user_login text, why text,
  at timestamptz, OUT hold_id uuid, OUT problem text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  oid uuid;
  pid uuid;
  ids uuid[] := '{}';
BEGIN
  problem := '';
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.holds.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  IF scope_ IN ('org', 'repo') THEN
    SELECT o.id INTO oid FROM orgs o WHERE o.enterprise_id = eid AND lower(o.login) = lower(org_login) AND o.purged_at IS NULL;
    IF oid IS NULL THEN
      problem := 'org_not_found';
      RETURN;
    END IF;
  END IF;
  IF scope_ = 'user' THEN
    SELECT p.id INTO pid FROM principals p WHERE p.enterprise_id = eid AND lower(p.login) = lower(user_login) AND p.purged_at IS NULL;
    IF pid IS NULL THEN
      problem := 'user_not_found';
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
  INSERT INTO legal_holds (enterprise_id, scope, org_id, repo_name, repo_ids, principal_id, reason, created_by, created_at)
  VALUES (eid, scope_, oid, CASE WHEN scope_ = 'repo' THEN repo ELSE '' END, ids, pid, why, hagane_current_principal(), at)
  RETURNING id INTO hold_id;
END $$;
-- +goose StatementEnd

-- For the purge worker: deleted principals and orgs past their
-- enterprise's retention and not held. An org is due only once nothing in
-- it is left to purge.
CREATE FUNCTION hagane_purge_due_principals(at timestamptz) RETURNS TABLE (id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id FROM principals p JOIN enterprises e ON e.id = p.enterprise_id
  WHERE hagane_current_principal() IS NULL AND p.deleted_at IS NOT NULL AND p.purged_at IS NULL
    AND p.deleted_at < at - make_interval(days => e.deleted_retention_days)
    AND NOT hagane_principal_held(p.id)
  ORDER BY p.deleted_at
$$;

CREATE FUNCTION hagane_purge_due_orgs(at timestamptz) RETURNS TABLE (id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.id FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id
  WHERE hagane_current_principal() IS NULL AND o.deleted_at IS NOT NULL AND o.purged_at IS NULL
    AND o.deleted_at < at - make_interval(days => e.deleted_retention_days)
    AND NOT hagane_org_held(o.id)
    AND NOT EXISTS (SELECT 1 FROM repos r WHERE r.org_id = o.id)
    AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.org_id = o.id AND p.purged_at IS NULL)
  ORDER BY o.deleted_at
$$;

-- Claims principal pid for purging in the worker's transaction, as
-- hagane_purge_claim does a repo.
-- +goose StatementBegin
CREATE FUNCTION hagane_purge_claim_principal(pid uuid, at timestamptz, OUT claimed boolean, OUT gitdb_id bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p principals;
  days int;
BEGIN
  claimed := false;
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  SELECT * INTO p FROM principals WHERE id = pid;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  PERFORM hagane_hold_lock(p.enterprise_id);
  SELECT * INTO p FROM principals WHERE id = pid FOR UPDATE;
  SELECT e.deleted_retention_days INTO days FROM enterprises e WHERE e.id = p.enterprise_id;
  IF p.deleted_at IS NULL OR p.purged_at IS NOT NULL OR p.deleted_at >= at - make_interval(days => days)
     OR hagane_principal_held(p.id) THEN
    RETURN;
  END IF;
  claimed := true;
  gitdb_id := p.gitdb_id;
END $$;
-- +goose StatementEnd

-- Leaves claimed principal pid a tombstone, once gitdb has erased it.
-- +goose StatementBegin
CREATE FUNCTION hagane_purge_principal(pid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p principals;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN false;
  END IF;
  SELECT * INTO p FROM principals WHERE id = pid AND deleted_at IS NOT NULL AND purged_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  DELETE FROM credentials WHERE principal_id = pid;
  DELETE FROM external_identities WHERE principal_id = pid;
  DELETE FROM scim_users WHERE principal_id = pid;
  DELETE FROM idp_group_members WHERE principal_id = pid;
  DELETE FROM team_members WHERE principal_id = pid;
  DELETE FROM org_members WHERE principal_id = pid;
  DELETE FROM enterprise_members WHERE principal_id = pid;
  DELETE FROM repo_grants WHERE principal_id = pid;
  DELETE FROM idempotency_keys WHERE principal_id = pid;
  UPDATE principals SET login = 'deleted-' || id, display_name = '', description = '', spiffe_id = NULL,
    gitdb_id = NULL, gitdb_issuer = NULL, purged_at = at
  WHERE id = pid;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (p.enterprise_id, at, 'principal.purged', 'retention', 'hagane', 'system', 'principal:' || pid,
    jsonb_build_object('kind', p.kind, 'deleted_at', p.deleted_at, 'gitdb_id', p.gitdb_id));
  RETURN true;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_purge_claim_org(oid uuid, at timestamptz, OUT claimed boolean, OUT gitdb_org text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  o orgs;
  days int;
BEGIN
  claimed := false;
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  SELECT * INTO o FROM orgs WHERE id = oid;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  PERFORM hagane_hold_lock(o.enterprise_id);
  SELECT * INTO o FROM orgs WHERE id = oid FOR UPDATE;
  SELECT e.deleted_retention_days INTO days FROM enterprises e WHERE e.id = o.enterprise_id;
  IF o.deleted_at IS NULL OR o.purged_at IS NOT NULL OR o.deleted_at >= at - make_interval(days => days)
     OR hagane_org_held(o.id)
     OR EXISTS (SELECT 1 FROM repos r WHERE r.org_id = o.id)
     OR EXISTS (SELECT 1 FROM principals p WHERE p.org_id = o.id AND p.purged_at IS NULL) THEN
    RETURN;
  END IF;
  claimed := true;
  gitdb_org := o.gitdb_org;
END $$;
-- +goose StatementEnd

-- Leaves claimed org oid a tombstone, once gitdb has erased it.
-- +goose StatementBegin
CREATE FUNCTION hagane_purge_org(oid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  o orgs;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN false;
  END IF;
  SELECT * INTO o FROM orgs WHERE id = oid AND deleted_at IS NOT NULL AND purged_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  DELETE FROM team_members WHERE team_id IN (SELECT t.id FROM teams t WHERE t.org_id = oid);
  DELETE FROM team_repo_grants WHERE team_id IN (SELECT t.id FROM teams t WHERE t.org_id = oid);
  UPDATE teams SET parent_id = NULL WHERE org_id = oid;
  DELETE FROM teams WHERE org_id = oid;
  DELETE FROM org_members WHERE org_id = oid;
  DELETE FROM rulesets WHERE org_id = oid;
  UPDATE orgs SET login = 'deleted-org-' || id, name = '', gitdb_org = 'deleted-org-' || id, purged_at = at WHERE id = oid;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (o.enterprise_id, at, 'org.purged', 'retention', 'hagane', 'system', 'org:' || o.login,
    jsonb_build_object('org_id', o.id, 'deleted_at', o.deleted_at, 'gitdb_org', o.gitdb_org));
  RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_principal_held(uuid), hagane_org_held(uuid), hagane_delete_org(uuid, timestamptz),
  hagane_deleted_orgs(uuid), hagane_restore_org(uuid, text, timestamptz),
  hagane_place_hold(uuid, text, text, text, text, text, timestamptz), hagane_purge_due_principals(timestamptz),
  hagane_purge_due_orgs(timestamptz), hagane_purge_claim_principal(uuid, timestamptz),
  hagane_purge_principal(uuid, timestamptz), hagane_purge_claim_org(uuid, timestamptz), hagane_purge_org(uuid, timestamptz)
  FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_delete_org(uuid, timestamptz), hagane_deleted_orgs(uuid),
  hagane_restore_org(uuid, text, timestamptz), hagane_place_hold(uuid, text, text, text, text, text, timestamptz),
  hagane_purge_due_principals(timestamptz), hagane_purge_due_orgs(timestamptz),
  hagane_purge_claim_principal(uuid, timestamptz), hagane_purge_principal(uuid, timestamptz),
  hagane_purge_claim_org(uuid, timestamptz), hagane_purge_org(uuid, timestamptz)
  TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_purge_org(uuid, timestamptz);
DROP FUNCTION hagane_purge_claim_org(uuid, timestamptz);
DROP FUNCTION hagane_purge_principal(uuid, timestamptz);
DROP FUNCTION hagane_purge_claim_principal(uuid, timestamptz);
DROP FUNCTION hagane_purge_due_orgs(timestamptz);
DROP FUNCTION hagane_purge_due_principals(timestamptz);
DROP FUNCTION hagane_place_hold(uuid, text, text, text, text, text, timestamptz);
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
REVOKE ALL ON FUNCTION hagane_place_hold(uuid, text, text, text, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_place_hold(uuid, text, text, text, text, timestamptz) TO hagane_app;
DROP FUNCTION hagane_restore_org(uuid, text, timestamptz);
DROP FUNCTION hagane_deleted_orgs(uuid);
DROP FUNCTION hagane_delete_org(uuid, timestamptz);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_authorize_repo(owner text, repo_name text, rid uuid)
RETURNS TABLE (repo_id uuid, deleted boolean, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH r AS (
    SELECT r.id, r.deleted_at IS NOT NULL AS deleted
    FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE (rid IS NOT NULL AND r.id = rid)
       OR (rid IS NULL AND lower(o.login) = lower(owner) AND lower(r.name) = lower(repo_name))
    ORDER BY r.deleted_at IS NOT NULL, r.deleted_at DESC
    LIMIT 1
  )
  SELECT r.id, r.deleted,
         hagane_effective_repo_perms(hagane_current_principal(), hagane_current_credential(), r.id),
         hagane_principal_repo_perms(hagane_current_principal(), r.id)
  FROM r
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_org_held(uuid);
DROP FUNCTION hagane_principal_held(uuid);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_legal_hold_immutable() RETURNS trigger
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
ALTER TABLE legal_holds DROP CONSTRAINT legal_holds_user, DROP CONSTRAINT legal_holds_org,
  ADD CONSTRAINT legal_holds_check CHECK ((scope = 'enterprise') = (org_id IS NULL));
ALTER TABLE legal_holds DROP CONSTRAINT legal_holds_scope_check,
  ADD CONSTRAINT legal_holds_scope_check CHECK (scope IN ('enterprise', 'org', 'repo'));
ALTER TABLE legal_holds DROP COLUMN principal_id;
ALTER TABLE principals DROP COLUMN deleted_with_org, DROP COLUMN purged_at;
ALTER TABLE repos DROP COLUMN deleted_with_org;
ALTER TABLE orgs DROP COLUMN purged_at;
