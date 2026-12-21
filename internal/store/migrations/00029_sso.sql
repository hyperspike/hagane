-- +goose Up
-- Single sign-on, managed through the API.
--
-- The enterprise's owners manage its identity providers (enterprise.idps.*,
-- write only through the enterprise:sso scope): what hagane idp add does,
-- but the client secret, which stays with the CLI until it moves to a
-- secret store with KMS. A provider may require an authentication context
-- (required_acr: any of): sign-in asks for it (acr_values) and refuses an ID
-- token that doesn't carry one.
--
-- An org may require one of them (orgs.sso_provider_id, set by the
-- enterprise's owners). A person reaches the org's teams and repos, past
-- what anyone may see, only with a session from that provider, or with a
-- token while they have an identity there (as SCIM or a sign-in made it;
-- deprovisioning takes it away). An agent is held to its human's identity,
-- and bots, which have none, aren't held. The request's effective
-- permissions (hagane_effective_repo_perms, hagane_authorize_org and
-- _team) and gitdb's check fall back to the public ones otherwise, and the
-- authorize functions name the provider (sso) so the API can say how to
-- get in. Enterprise-level operations aren't held, so the enterprise's
-- owners can always change or lift the requirement.

ALTER TABLE identity_providers ADD COLUMN required_acr text[] NOT NULL DEFAULT '{}'
  CHECK (cardinality(required_acr) <= 10);
ALTER TABLE orgs ADD COLUMN sso_provider_id uuid REFERENCES identity_providers;

-- Whether principal p, with credential c (NULL: no request, as for git),
-- meets org oid's single sign-on requirement.
-- +goose StatementBegin
CREATE FUNCTION hagane_sso_satisfied(p uuid, c uuid, oid uuid) RETURNS boolean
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

-- The slug of the provider org oid requires and p with c hasn't met; ''.
-- +goose StatementBegin
CREATE FUNCTION hagane_sso_unmet(p uuid, c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN hagane_sso_satisfied(p, c, oid) THEN ''
    ELSE coalesce((SELECT ip.slug FROM orgs o JOIN identity_providers ip ON ip.id = o.sso_provider_id WHERE o.id = oid), '') END
$$;
-- +goose StatementEnd

-- 00001's, again: a request that doesn't meet the repo's org's sign-on
-- has what anyone may.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[] := hagane_principal_repo_perms(p, rid);
  cred credentials;
BEGIN
  IF c IS NULL THEN
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM repos WHERE id = rid)) THEN
    perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_authorize_repo(text, text, uuid);
-- +goose StatementBegin
CREATE FUNCTION hagane_authorize_repo(owner text, repo_name text, rid uuid)
RETURNS TABLE (repo_id uuid, deleted boolean, effective text[], held text[], sso text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH r AS (
    SELECT r.id, r.org_id, r.deleted_at IS NOT NULL AS deleted
    FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE o.deleted_at IS NULL
      AND ((rid IS NOT NULL AND r.id = rid)
        OR (rid IS NULL AND lower(o.login) = lower(owner) AND lower(r.name) = lower(repo_name)))
    ORDER BY r.deleted_at IS NOT NULL, r.deleted_at DESC
    LIMIT 1
  )
  SELECT r.id, r.deleted,
         hagane_effective_repo_perms(hagane_current_principal(), hagane_current_credential(), r.id),
         hagane_principal_repo_perms(hagane_current_principal(), r.id),
         hagane_sso_unmet(hagane_current_principal(), hagane_current_credential(), r.org_id)
  FROM r
$$;
-- +goose StatementEnd

DROP FUNCTION hagane_authorize_org(text);
-- +goose StatementBegin
CREATE FUNCTION hagane_authorize_org(org_login text)
RETURNS TABLE (org_id uuid, effective text[], held text[], sso text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH o AS (SELECT id FROM orgs WHERE lower(login) = lower(org_login) AND deleted_at IS NULL),
  held AS (SELECT o.id, hagane_principal_org_perms(hagane_current_principal(), o.id) AS perms,
             hagane_sso_unmet(hagane_current_principal(), hagane_current_credential(), o.id) AS sso FROM o),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential()),
  anyone AS (SELECT hagane_role_perms(ARRAY(SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'org'
             AND name = 'viewer')) AS perms)
  SELECT held.id,
         hagane_intersect(
           CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
                ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
           CASE WHEN held.sso = '' THEN held.perms ELSE (SELECT perms FROM anyone) END),
         held.perms, held.sso
  FROM held
$$;
-- +goose StatementEnd

DROP FUNCTION hagane_authorize_team(text, text);
-- +goose StatementBegin
CREATE FUNCTION hagane_authorize_team(org_login text, team_slug text)
RETURNS TABLE (team_id uuid, effective text[], held text[], sso text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (
    SELECT t.id, t.org_id FROM teams t JOIN orgs o ON o.id = t.org_id
    WHERE lower(o.login) = lower(org_login) AND o.deleted_at IS NULL
      AND t.slug = team_slug AND t.deleted_at IS NULL AND t.enterprise_id = hagane_current_enterprise()
  ),
  held AS (SELECT t.id, hagane_principal_team_perms(hagane_current_principal(), t.id) AS perms,
             hagane_sso_unmet(hagane_current_principal(), hagane_current_credential(), t.org_id) AS sso FROM t),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential())
  SELECT held.id,
         CASE WHEN held.sso <> '' THEN '{}'::text[]
              WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
              ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
         held.perms, held.sso
  FROM held
$$;
-- +goose StatementEnd

-- 00004's, again: over git there is no session, so a person needs an
-- identity at the org's provider.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_gitdb_check(gp bigint, grid bigint,
  OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p uuid;
  rid uuid;
  oid uuid;
BEGIN
  known := gp = 0;
  IF gp <> 0 THEN
    SELECT pr.id, pr.kind INTO p, kind FROM principals pr WHERE pr.gitdb_id = gp AND pr.deleted_at IS NULL;
    known := FOUND;
  END IF;
  SELECT r.id, r.default_branch, r.org_id INTO rid, default_branch, oid FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF known AND rid IS NOT NULL THEN
    perms := coalesce(hagane_principal_repo_perms(p, rid), '{}');
    IF NOT hagane_sso_satisfied(p, NULL, oid) THEN
      perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
    END IF;
  END IF;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_identity_provider(text);
-- +goose StatementBegin
CREATE FUNCTION hagane_identity_provider(provider_slug text)
RETURNS TABLE (id uuid, enterprise_id uuid, issuer text, client_id text, client_secret text, scopes text[],
               subject_claim text, kind text, tenant_id text, required_acr text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, enterprise_id, issuer, client_id, client_secret, scopes, subject_claim, kind, coalesce(tenant_id, ''), required_acr
  FROM identity_providers WHERE slug = provider_slug AND disabled_at IS NULL
$$;
-- +goose StatementEnd

-- ---- Administration, for the enterprise's owners ----

-- +goose StatementBegin
CREATE FUNCTION hagane_idp_admin(eid uuid, perm text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT eid = hagane_current_enterprise()
    AND perm = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid))
    AND coalesce((SELECT kind <> 'agent' FROM principals WHERE id = hagane_current_principal()), false)
$$;
-- +goose StatementEnd

-- The enterprise's providers, without their secrets.
-- +goose StatementBegin
CREATE FUNCTION hagane_idps(eid uuid)
RETURNS TABLE (id uuid, slug text, kind text, issuer text, tenant_id text, client_id text, subject_claim text,
               scopes text[], display_name text, auto_provision boolean, session_ttl integer, idle_timeout integer,
               required_acr text[], has_client_secret boolean, disabled boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, slug, kind, issuer, coalesce(tenant_id, ''), client_id, subject_claim, scopes, display_name, auto_provision,
    extract(epoch FROM session_ttl)::integer, extract(epoch FROM idle_timeout)::integer, required_acr,
    client_secret <> '', disabled_at IS NOT NULL
  FROM identity_providers
  WHERE enterprise_id = eid AND hagane_idp_admin(eid, 'enterprise.idps.read')
  ORDER BY slug
$$;
-- +goose StatementEnd

-- Adds a provider (no secret); NULL when the caller may not.
-- +goose StatementBegin
CREATE FUNCTION hagane_create_idp(eid uuid, slug_ text, kind_ text, issuer_ text, tenant text, client text,
  claim text, scopes_ text[], display text, auto boolean, ttl integer, idle integer, acr text[]) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  id_ uuid;
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    RETURN NULL;
  END IF;
  INSERT INTO identity_providers (enterprise_id, slug, kind, issuer, tenant_id, client_id, subject_claim, scopes,
    display_name, auto_provision, session_ttl, idle_timeout, required_acr)
  VALUES (eid, slug_, kind_, issuer_, nullif(tenant, ''), client, claim, scopes_, display, auto,
    make_interval(secs => ttl), make_interval(secs => idle), acr)
  RETURNING id INTO id_;
  RETURN id_;
END $$;
-- +goose StatementEnd

-- Changes a provider. Its kind, issuer and subject claim stay: the
-- identities linked to it are subjects at that issuer.
-- +goose StatementBegin
CREATE FUNCTION hagane_update_idp(eid uuid, slug_ text, client text, scopes_ text[], display text, auto boolean,
  ttl integer, idle integer, acr text[], disabled boolean, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    RETURN false;
  END IF;
  UPDATE identity_providers SET client_id = client, scopes = scopes_, display_name = display, auto_provision = auto,
    session_ttl = make_interval(secs => ttl), idle_timeout = make_interval(secs => idle), required_acr = acr,
    disabled_at = CASE WHEN disabled THEN coalesce(disabled_at, at) END
  WHERE enterprise_id = eid AND slug = slug_;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

-- The provider org org_login requires ('' for none), for the enterprise's
-- owners; NULL when the caller may not or there's no such org.
-- +goose StatementBegin
CREATE FUNCTION hagane_org_sso(eid uuid, org_login text) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(ip.slug, '') FROM orgs o LEFT JOIN identity_providers ip ON ip.id = o.sso_provider_id
  WHERE o.enterprise_id = eid AND lower(o.login) = lower(org_login) AND o.deleted_at IS NULL
    AND hagane_idp_admin(eid, 'enterprise.idps.read')
$$;
-- +goose StatementEnd

-- Requires provider idp ('' for none) of org org_login. Returns '' or a
-- problem: forbidden, no_org, no_provider, disabled.
-- +goose StatementBegin
CREATE FUNCTION hagane_set_org_sso(eid uuid, org_login text, idp text) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  oid uuid;
  ip identity_providers;
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    RETURN 'forbidden';
  END IF;
  SELECT id INTO oid FROM orgs WHERE enterprise_id = eid AND lower(login) = lower(org_login) AND deleted_at IS NULL;
  IF oid IS NULL THEN
    RETURN 'no_org';
  END IF;
  IF idp <> '' THEN
    SELECT * INTO ip FROM identity_providers WHERE enterprise_id = eid AND slug = idp;
    IF ip.id IS NULL THEN
      RETURN 'no_provider';
    END IF;
    IF ip.disabled_at IS NOT NULL THEN
      RETURN 'disabled';
    END IF;
  END IF;
  UPDATE orgs SET sso_provider_id = ip.id WHERE id = oid;
  RETURN '';
END $$;
-- +goose StatementEnd

-- Who may reach what over git changes with these, so gitdb is told.
CREATE TRIGGER orgs_sso_authz AFTER UPDATE OF sso_provider_id ON orgs
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_rulesets_authz_notify();
CREATE TRIGGER identity_providers_authz AFTER UPDATE OF disabled_at ON identity_providers
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_rulesets_authz_notify();
CREATE TRIGGER external_identities_authz AFTER INSERT OR UPDATE OR DELETE ON external_identities
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_rulesets_authz_notify();

REVOKE ALL ON FUNCTION hagane_sso_satisfied(uuid, uuid, uuid), hagane_sso_unmet(uuid, uuid, uuid),
  hagane_authorize_repo(text, text, uuid), hagane_authorize_org(text), hagane_authorize_team(text, text),
  hagane_identity_provider(text), hagane_idp_admin(uuid, text), hagane_idps(uuid),
  hagane_create_idp(uuid, text, text, text, text, text, text, text[], text, boolean, integer, integer, text[]),
  hagane_update_idp(uuid, text, text, text[], text, boolean, integer, integer, text[], boolean, timestamptz),
  hagane_org_sso(uuid, text), hagane_set_org_sso(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_sso_satisfied(uuid, uuid, uuid), hagane_sso_unmet(uuid, uuid, uuid),
  hagane_authorize_repo(text, text, uuid), hagane_authorize_org(text), hagane_authorize_team(text, text),
  hagane_identity_provider(text), hagane_idps(uuid),
  hagane_create_idp(uuid, text, text, text, text, text, text, text[], text, boolean, integer, integer, text[]),
  hagane_update_idp(uuid, text, text, text[], text, boolean, integer, integer, text[], boolean, timestamptz),
  hagane_org_sso(uuid, text), hagane_set_org_sso(uuid, text, text) TO hagane_app;

-- +goose Down
DROP TRIGGER external_identities_authz ON external_identities;
DROP TRIGGER identity_providers_authz ON identity_providers;
DROP TRIGGER orgs_sso_authz ON orgs;
DROP FUNCTION hagane_set_org_sso(uuid, text, text);
DROP FUNCTION hagane_org_sso(uuid, text);
DROP FUNCTION hagane_update_idp(uuid, text, text, text[], text, boolean, integer, integer, text[], boolean, timestamptz);
DROP FUNCTION hagane_create_idp(uuid, text, text, text, text, text, text, text[], text, boolean, integer, integer, text[]);
DROP FUNCTION hagane_idps(uuid);
DROP FUNCTION hagane_idp_admin(uuid, text);
DROP FUNCTION hagane_identity_provider(text);
-- +goose StatementBegin
CREATE FUNCTION hagane_identity_provider(provider_slug text)
RETURNS TABLE (id uuid, enterprise_id uuid, issuer text, client_id text, client_secret text, scopes text[],
               subject_claim text, kind text, tenant_id text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, enterprise_id, issuer, client_id, client_secret, scopes, subject_claim, kind, coalesce(tenant_id, '')
  FROM identity_providers WHERE slug = provider_slug AND disabled_at IS NULL
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_identity_provider(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_identity_provider(text) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_gitdb_check(gp bigint, grid bigint,
  OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p uuid;
  rid uuid;
BEGIN
  known := gp = 0;
  IF gp <> 0 THEN
    SELECT pr.id, pr.kind INTO p, kind FROM principals pr WHERE pr.gitdb_id = gp AND pr.deleted_at IS NULL;
    known := FOUND;
  END IF;
  SELECT r.id, r.default_branch INTO rid, default_branch FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF known AND rid IS NOT NULL THEN
    perms := coalesce(hagane_principal_repo_perms(p, rid), '{}');
  END IF;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_authorize_team(text, text);
-- +goose StatementBegin
CREATE FUNCTION hagane_authorize_team(org_login text, team_slug text)
RETURNS TABLE (team_id uuid, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (
    SELECT t.id FROM teams t JOIN orgs o ON o.id = t.org_id
    WHERE lower(o.login) = lower(org_login) AND o.deleted_at IS NULL
      AND t.slug = team_slug AND t.deleted_at IS NULL AND t.enterprise_id = hagane_current_enterprise()
  ),
  held AS (SELECT t.id, hagane_principal_team_perms(hagane_current_principal(), t.id) AS perms FROM t),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential())
  SELECT held.id,
         CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
              ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
         held.perms
  FROM held
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_authorize_org(text);
-- +goose StatementBegin
CREATE FUNCTION hagane_authorize_org(org_login text)
RETURNS TABLE (org_id uuid, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH o AS (SELECT id FROM orgs WHERE lower(login) = lower(org_login) AND deleted_at IS NULL),
  held AS (SELECT o.id, hagane_principal_org_perms(hagane_current_principal(), o.id) AS perms FROM o),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential())
  SELECT held.id,
         CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
              ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
         held.perms
  FROM held
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_authorize_repo(text, text, uuid);
-- +goose StatementBegin
CREATE FUNCTION hagane_authorize_repo(owner text, repo_name text, rid uuid)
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_authorize_repo(text, text, uuid), hagane_authorize_org(text),
  hagane_authorize_team(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authorize_repo(text, text, uuid), hagane_authorize_org(text),
  hagane_authorize_team(text, text) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[] := hagane_principal_repo_perms(p, rid);
  cred credentials;
BEGIN
  IF c IS NULL THEN
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_sso_unmet(uuid, uuid, uuid);
DROP FUNCTION hagane_sso_satisfied(uuid, uuid, uuid);
ALTER TABLE orgs DROP COLUMN sso_provider_id;
ALTER TABLE identity_providers DROP COLUMN required_acr;
