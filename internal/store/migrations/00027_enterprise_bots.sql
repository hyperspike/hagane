-- +goose Up
-- Bots owned by the enterprise rather than an org (principals.org_id
-- NULL): a service identity that outlives any one org, such as CI or a
-- scanner working across orgs. The enterprise's owners manage them
-- (enterprise.bots.write). One belongs to no org: an org's owners add it
-- as a member (setOrgMember), and it gets access through teams and
-- collaborator roles as any bot does. Deleting an org leaves it be, with
-- its other memberships.

-- 00019's, again: an enterprise's bot is managed through the enterprise.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_can_manage(p uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT CASE
      WHEN pr.kind = 'bot' AND pr.org_id IS NULL
        THEN 'enterprise.bots.write' = ANY(hagane_principal_enterprise_perms(me.id, pr.enterprise_id))
      WHEN pr.org_id IS NULL THEN false
      WHEN pr.kind = 'bot' THEN 'org.bots.write' = ANY(hagane_principal_org_perms(me.id, pr.org_id))
      WHEN pr.kind = 'agent' THEN pr.on_behalf_of = me.id OR 'org.agents.write' = ANY(hagane_principal_org_perms(me.id, pr.org_id))
      ELSE false END
    FROM principals pr, principals me
    WHERE pr.id = p AND pr.deleted_at IS NULL
      AND me.id = hagane_current_principal() AND me.deleted_at IS NULL AND me.kind <> 'agent'
      AND pr.enterprise_id = me.enterprise_id), false)
$$;
-- +goose StatementEnd

-- Creates a bot of the caller's enterprise eid, for a holder of
-- enterprise.bots.write. Returns its id; NULL when the caller may not.
-- +goose StatementBegin
CREATE FUNCTION hagane_create_enterprise_bot(eid uuid, login_ text, display text, descr text, spiffe text, at timestamptz)
RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me principals;
  id_ uuid := gen_random_uuid();
BEGIN
  SELECT * INTO me FROM principals WHERE id = hagane_current_principal() AND deleted_at IS NULL;
  IF me.id IS NULL OR me.kind = 'agent' OR me.enterprise_id IS DISTINCT FROM eid
     OR NOT 'enterprise.bots.write' = ANY(hagane_principal_enterprise_perms(me.id, eid)) THEN
    RETURN NULL;
  END IF;
  INSERT INTO principals (id, enterprise_id, login, kind, display_name, created_at, description, spiffe_id)
  VALUES (id_, eid, login_, 'bot', display, at, descr, spiffe);
  RETURN id_;
END $$;
-- +goose StatementEnd

-- Whether enterprise eid trusts SPIFFE trust domain td.
-- +goose StatementBegin
CREATE FUNCTION hagane_enterprise_trusts_domain(eid uuid, td text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM spiffe_trust_domains t WHERE t.enterprise_id = eid AND t.name = td)
$$;
-- +goose StatementEnd

-- The orgs an enterprise's bot is a member of, for who may manage it.
-- +goose StatementBegin
CREATE FUNCTION hagane_bot_orgs(p uuid) RETURNS TABLE (login text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.login FROM org_members m JOIN orgs o ON o.id = m.org_id AND o.deleted_at IS NULL
  WHERE m.principal_id = p AND hagane_can_manage(p)
  ORDER BY o.login COLLATE "C"
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_create_enterprise_bot(uuid, text, text, text, text, timestamptz),
  hagane_enterprise_trusts_domain(uuid, text), hagane_bot_orgs(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_create_enterprise_bot(uuid, text, text, text, text, timestamptz),
  hagane_enterprise_trusts_domain(uuid, text), hagane_bot_orgs(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_bot_orgs(uuid);
DROP FUNCTION hagane_enterprise_trusts_domain(uuid, text);
DROP FUNCTION hagane_create_enterprise_bot(uuid, text, text, text, text, timestamptz);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_can_manage(p uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT CASE pr.kind
      WHEN 'bot' THEN 'org.bots.write' = ANY(hagane_principal_org_perms(me.id, pr.org_id))
      WHEN 'agent' THEN pr.on_behalf_of = me.id OR 'org.agents.write' = ANY(hagane_principal_org_perms(me.id, pr.org_id))
      ELSE false END
    FROM principals pr, principals me
    WHERE pr.id = p AND pr.deleted_at IS NULL AND pr.org_id IS NOT NULL
      AND me.id = hagane_current_principal() AND me.deleted_at IS NULL AND me.kind <> 'agent'
      AND pr.enterprise_id = me.enterprise_id), false)
$$;
-- +goose StatementEnd
