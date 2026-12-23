-- +goose Up
-- IP allowlists (S2). An org's owners, and an enterprise's for every org of
-- it, keep a list of networks and turn it on: then a request from outside
-- it reaches nothing of the org's that the public can't, in the browser,
-- with a token, or over git. It's enforced where SSO is
-- (hagane_sso_satisfied, which every permission function asks), so no
-- endpoint can forget it. The request's address is the transaction's
-- hagane.client_ip, which every request sets; work that isn't a request
-- (jobs, the CLI) has none and is let be. Actions' job tokens, and Hagane
-- acting for someone (an editor write, which the request it came from
-- already passed), aren't checked: they aren't a person at an address.

ALTER TABLE orgs ADD COLUMN ip_allowlist boolean NOT NULL DEFAULT false;
ALTER TABLE enterprises ADD COLUMN ip_allowlist boolean NOT NULL DEFAULT false;

-- org_id NULL is the enterprise's own list.
CREATE TABLE ip_allowlist_entries (
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  org_id        uuid REFERENCES orgs ON DELETE CASCADE,
  cidr          cidr NOT NULL,
  description   text NOT NULL DEFAULT '' CHECK (length(description) <= 255),
  created_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE NULLS NOT DISTINCT (enterprise_id, org_id, cidr)
);
ALTER TABLE ip_allowlist_entries ENABLE ROW LEVEL SECURITY;
-- No policies: the app reads and writes them only through the functions below.

-- +goose StatementBegin
CREATE FUNCTION hagane_client_ip() RETURNS inet
LANGUAGE sql STABLE SET search_path = public, pg_temp AS $$
  SELECT nullif(current_setting('hagane.client_ip', true), '')::inet
$$;

-- Whether ip may reach org oid: inside the org's list when it's on, and the
-- enterprise's when that's on. No address, or no such org, is let be.
CREATE FUNCTION hagane_ip_allows(oid uuid, ip inet) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT ip IS NULL OR coalesce((
    SELECT (NOT o.ip_allowlist OR EXISTS (SELECT 1 FROM ip_allowlist_entries x WHERE x.org_id = o.id AND ip <<= x.cidr))
       AND (NOT e.ip_allowlist OR EXISTS (SELECT 1 FROM ip_allowlist_entries x
                                         WHERE x.enterprise_id = e.id AND x.org_id IS NULL AND ip <<= x.cidr))
    FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id WHERE o.id = oid), true)
$$;

-- Whether the request may reach the enterprise eid itself.
CREATE FUNCTION hagane_ip_allows_enterprise(eid uuid, ip inet) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT ip IS NULL OR coalesce((
    SELECT NOT e.ip_allowlist OR EXISTS (SELECT 1 FROM ip_allowlist_entries x
                                        WHERE x.enterprise_id = e.id AND x.org_id IS NULL AND ip <<= x.cidr)
    FROM enterprises e WHERE e.id = eid), true)
$$;

-- An org's access conditions: its single sign-on (00029), and now its IP
-- allowlist. A job token's credential isn't held to the allowlist.
CREATE OR REPLACE FUNCTION hagane_sso_satisfied(p uuid, c uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT o.sso_provider_id IS NULL OR pr.id IS NULL OR pr.kind = 'bot' OR CASE
      WHEN pr.kind = 'user' AND cr.kind = 'session' THEN cr.provider_id IS NOT DISTINCT FROM o.sso_provider_id
      ELSE EXISTS (SELECT 1 FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id
                   WHERE x.provider_id = o.sso_provider_id AND ip.disabled_at IS NULL
                     AND x.principal_id = coalesce(pr.on_behalf_of, pr.id)) END
    FROM orgs o LEFT JOIN principals pr ON pr.id = p LEFT JOIN credentials cr ON cr.id = c
    WHERE o.id = oid), true)
  AND (hagane_ip_allows(oid, hagane_client_ip())
       OR EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL))
$$;

-- Why the conditions aren't met: the provider to sign in with, or '!ip'
-- for an address outside the allowlist (a slug never starts with '!').
CREATE OR REPLACE FUNCTION hagane_sso_unmet(p uuid, c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN hagane_sso_satisfied(p, c, oid) THEN ''
    WHEN NOT hagane_ip_allows(oid, hagane_client_ip())
         AND NOT EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL) THEN '!ip'
    ELSE coalesce((SELECT ip.slug FROM orgs o JOIN identity_providers ip ON ip.id = o.sso_provider_id WHERE o.id = oid), '') END
$$;

-- The enterprise itself: from outside its list, only what every member holds.
CREATE OR REPLACE FUNCTION hagane_authorize_enterprise(slug_ text)
RETURNS TABLE (enterprise_id uuid, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH e AS (SELECT id FROM enterprises WHERE lower(slug) = lower(slug_) AND id = hagane_current_enterprise()),
  held AS (SELECT e.id, hagane_principal_enterprise_perms(hagane_current_principal(), e.id) AS perms FROM e),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential()),
  member AS (SELECT hagane_role_perms(ARRAY(SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'enterprise'
             AND name = 'member')) AS perms)
  SELECT held.id,
         hagane_intersect(
           CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
                ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
           CASE WHEN hagane_ip_allows_enterprise(held.id, hagane_client_ip()) THEN held.perms ELSE (SELECT perms FROM member) END),
         held.perms
  FROM held
$$;

-- Git: hagane_gitdb_check, from address ip. From outside the repo's org's
-- allowlist the caller is anonymous (it reads a public repo, as anyone
-- may), and ip_refused says why. Actions' bot isn't held to it.
CREATE FUNCTION hagane_gitdb_check_from(gp bigint, grid bigint, ip inet,
  OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[], OUT ip_refused boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  rid uuid;
  oid uuid;
BEGIN
  SELECT c.known, c.kind, c.default_branch, c.perms INTO known, kind, default_branch, perms FROM hagane_gitdb_check(gp, grid) c;
  ip_refused := false;
  IF ip IS NULL OR gp = 0 OR EXISTS (SELECT 1 FROM enterprises e JOIN principals pr ON pr.id = e.actions_bot WHERE pr.gitdb_id = gp) THEN
    RETURN;
  END IF;
  SELECT r.id, r.org_id INTO rid, oid FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF oid IS NOT NULL AND NOT hagane_ip_allows(oid, ip) THEN
    perms := coalesce(hagane_visibility_repo_perms(NULL, rid), '{}');
    ip_refused := true;
  END IF;
END $$;

-- Whether ip may reach gitdb repo grid's org (for deploy keys).
CREATE FUNCTION hagane_gitdb_ip_allows(grid bigint, ip inet) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT hagane_ip_allows(r.org_id, ip) FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL), true)
$$;

-- An org's list (org_login set) or its enterprise's (org_login ''), for a
-- caller who may read it: enabled, and the entries in order.
CREATE FUNCTION hagane_ip_allowlist(org_login text)
RETURNS TABLE (found boolean, enabled boolean, cidrs text[], descriptions text[], created timestamptz[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  oid uuid;
BEGIN
  IF org_login <> '' THEN
    SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.ipallowlist.read' = ANY(a.effective);
    IF oid IS NULL THEN
      RETURN QUERY SELECT false, false, '{}'::text[], '{}'::text[], '{}'::timestamptz[];
      RETURN;
    END IF;
  ELSIF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                    WHERE e.id = eid AND 'enterprise.ipallowlist.read' = ANY(a.effective)) THEN
    RETURN QUERY SELECT false, false, '{}'::text[], '{}'::text[], '{}'::timestamptz[];
    RETURN;
  END IF;
  RETURN QUERY SELECT true,
    CASE WHEN oid IS NULL THEN (SELECT e.ip_allowlist FROM enterprises e WHERE e.id = eid)
         ELSE (SELECT o.ip_allowlist FROM orgs o WHERE o.id = oid) END,
    coalesce(array_agg(x.cidr::text ORDER BY x.cidr), '{}'),
    coalesce(array_agg(x.description ORDER BY x.cidr), '{}'),
    coalesce(array_agg(x.created_at ORDER BY x.cidr), '{}')
  FROM ip_allowlist_entries x WHERE x.enterprise_id = eid AND x.org_id IS NOT DISTINCT FROM oid;
END $$;

-- Replaces an org's list (or its enterprise's), for a caller who may: ''
-- when done, else why not. It refuses a list that would leave on and shut
-- out the caller's own address ('lockout'): they couldn't undo it.
CREATE FUNCTION hagane_set_ip_allowlist(org_login text, on_ boolean, cidrs_ cidr[], descriptions_ text[]) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  oid uuid;
  ip inet := hagane_client_ip();
BEGIN
  IF cardinality(cidrs_) <> cardinality(descriptions_) THEN
    RETURN 'invalid';
  END IF;
  IF org_login <> '' THEN
    SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.ipallowlist.write' = ANY(a.effective);
    IF oid IS NULL THEN
      RETURN 'forbidden';
    END IF;
  ELSIF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                    WHERE e.id = eid AND 'enterprise.ipallowlist.write' = ANY(a.effective)) THEN
    RETURN 'forbidden';
  END IF;
  IF on_ AND ip IS NOT NULL AND NOT EXISTS (SELECT 1 FROM unnest(cidrs_) c WHERE ip <<= c) THEN
    RETURN 'lockout';
  END IF;
  DELETE FROM ip_allowlist_entries x WHERE x.enterprise_id = eid AND x.org_id IS NOT DISTINCT FROM oid;
  INSERT INTO ip_allowlist_entries (enterprise_id, org_id, cidr, description)
    SELECT DISTINCT ON (c) eid, oid, c, d FROM unnest(cidrs_, descriptions_) AS u(c, d) ORDER BY c;
  IF oid IS NULL THEN
    UPDATE enterprises SET ip_allowlist = on_ WHERE id = eid;
  ELSE
    UPDATE orgs SET ip_allowlist = on_ WHERE id = oid;
  END IF;
  RETURN '';
END $$;

-- For the CLI, as the schema owner: turns a list off whatever the address,
-- for an owner who is shut out anyway.
CREATE FUNCTION hagane_disable_ip_allowlist(ent_slug text, org_login text) RETURNS boolean
LANGUAGE plpgsql VOLATILE SET search_path = public, pg_temp AS $$
BEGIN
  IF org_login = '' THEN
    UPDATE enterprises SET ip_allowlist = false WHERE lower(slug) = lower(ent_slug);
  ELSE
    UPDATE orgs o SET ip_allowlist = false FROM enterprises e
      WHERE e.id = o.enterprise_id AND lower(e.slug) = lower(ent_slug) AND lower(o.login) = lower(org_login) AND o.deleted_at IS NULL;
  END IF;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

-- Who may reach what over git changes with these, so gitdb is told.
CREATE TRIGGER orgs_ip_allowlist_authz AFTER UPDATE OF ip_allowlist ON orgs
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_rulesets_authz_notify();
CREATE TRIGGER enterprises_ip_allowlist_authz AFTER UPDATE OF ip_allowlist ON enterprises
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_rulesets_authz_notify();
CREATE TRIGGER ip_allowlist_entries_authz AFTER INSERT OR UPDATE OR DELETE ON ip_allowlist_entries
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_rulesets_authz_notify();

REVOKE ALL ON FUNCTION hagane_ip_allows(uuid, inet),
  hagane_gitdb_check_from(bigint, bigint, inet), hagane_gitdb_ip_allows(bigint, inet),
  hagane_ip_allowlist(text), hagane_set_ip_allowlist(text, boolean, cidr[], text[]),
  hagane_disable_ip_allowlist(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_gitdb_check_from(bigint, bigint, inet), hagane_gitdb_ip_allows(bigint, inet),
  hagane_ip_allowlist(text), hagane_set_ip_allowlist(text, boolean, cidr[], text[]), hagane_ip_allows_enterprise(uuid, inet) TO hagane_app;

-- +goose Down
DROP TRIGGER ip_allowlist_entries_authz ON ip_allowlist_entries;
DROP TRIGGER enterprises_ip_allowlist_authz ON enterprises;
DROP TRIGGER orgs_ip_allowlist_authz ON orgs;
DROP FUNCTION hagane_disable_ip_allowlist(text, text);
DROP FUNCTION hagane_set_ip_allowlist(text, boolean, cidr[], text[]);
DROP FUNCTION hagane_ip_allowlist(text);
DROP FUNCTION hagane_gitdb_ip_allows(bigint, inet);
DROP FUNCTION hagane_gitdb_check_from(bigint, bigint, inet);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_authorize_enterprise(slug_ text)
RETURNS TABLE (enterprise_id uuid, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH e AS (SELECT id FROM enterprises WHERE lower(slug) = lower(slug_) AND id = hagane_current_enterprise()),
  held AS (SELECT e.id, hagane_principal_enterprise_perms(hagane_current_principal(), e.id) AS perms FROM e),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential())
  SELECT held.id,
         CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
              ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
         held.perms
  FROM held
$$;
CREATE OR REPLACE FUNCTION hagane_sso_unmet(p uuid, c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN hagane_sso_satisfied(p, c, oid) THEN ''
    ELSE coalesce((SELECT ip.slug FROM orgs o JOIN identity_providers ip ON ip.id = o.sso_provider_id WHERE o.id = oid), '') END
$$;
CREATE OR REPLACE FUNCTION hagane_sso_satisfied(p uuid, c uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT o.sso_provider_id IS NULL OR pr.id IS NULL OR pr.kind = 'bot' OR CASE
      WHEN pr.kind = 'user' AND cr.kind = 'session' THEN cr.provider_id IS NOT DISTINCT FROM o.sso_provider_id
      ELSE EXISTS (SELECT 1 FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id
                   WHERE x.provider_id = o.sso_provider_id AND ip.disabled_at IS NULL
                     AND x.principal_id = coalesce(pr.on_behalf_of, pr.id)) END
    FROM orgs o LEFT JOIN principals pr ON pr.id = p LEFT JOIN credentials cr ON cr.id = c
    WHERE o.id = oid), true)
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_ip_allows_enterprise(uuid, inet);
DROP FUNCTION hagane_ip_allows(uuid, inet);
DROP FUNCTION hagane_client_ip();
DROP TABLE ip_allowlist_entries;
ALTER TABLE enterprises DROP COLUMN ip_allowlist;
ALTER TABLE orgs DROP COLUMN ip_allowlist;
