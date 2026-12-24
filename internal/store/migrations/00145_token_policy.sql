-- +goose Up
-- Token policy (docs/design/token-policy.md). An org's owners, and an
-- enterprise's for every org of it, limit which API tokens reach the org:
-- how long a token may have been made to live, and which scopes it may
-- carry. Both layers hold, so the stricter wins. It's checked each time a
-- token touches the org, beside the IP allowlist in hagane_sso_satisfied,
-- so a limit set today binds tokens made before it. Sessions, Actions' job
-- tokens and SVIDs aren't API tokens, and aren't checked.

-- The spec's scopes, synced at startup like the built-in roles
-- (store.SyncScopes), so a policy's scopes can be expanded here.
CREATE TABLE token_scopes (
  name        text PRIMARY KEY,
  permissions text[] NOT NULL
);
GRANT SELECT ON token_scopes TO hagane_app;

-- NULL: no limit. allowed_scopes '{}' allows no token at all.
ALTER TABLE orgs
  ADD COLUMN token_max_lifetime_days integer CHECK (token_max_lifetime_days BETWEEN 1 AND 366),
  ADD COLUMN token_allowed_scopes    text[],
  ADD COLUMN token_policy_workloads  boolean NOT NULL DEFAULT true;
ALTER TABLE enterprises
  ADD COLUMN token_max_lifetime_days integer CHECK (token_max_lifetime_days BETWEEN 1 AND 366),
  ADD COLUMN token_allowed_scopes    text[],
  ADD COLUMN token_policy_workloads  boolean NOT NULL DEFAULT true;

-- +goose StatementBegin
-- The permissions scopes carry.
CREATE FUNCTION hagane_scope_perms(scopes text[]) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(array_agg(DISTINCT p ORDER BY p), '{}')
  FROM token_scopes s CROSS JOIN LATERAL unnest(s.permissions) p WHERE s.name = ANY(scopes)
$$;

-- Why credential c breaks one layer's policy: 'lifetime', 'scopes', or ''.
CREATE FUNCTION hagane_token_policy_layer(c uuid, days integer, scopes text[], workloads boolean) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT CASE
      WHEN cr.kind <> 'token' OR cr.task_id IS NOT NULL OR (pr.kind <> 'user' AND NOT workloads) THEN ''
      WHEN days IS NOT NULL AND (cr.expires_at IS NULL OR cr.expires_at - cr.created_at > make_interval(days => days)) THEN 'lifetime'
      WHEN scopes IS NOT NULL AND (cr.permissions IS NULL OR NOT cr.permissions <@ hagane_scope_perms(scopes)) THEN 'scopes'
      ELSE '' END
    FROM credentials cr JOIN principals pr ON pr.id = cr.principal_id
    WHERE cr.id = c), '')
$$;

-- Why credential c may not reach org oid: its own policy's or its
-- enterprise's reason, or '' when it may.
CREATE FUNCTION hagane_token_policy_unmet(c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN c IS NULL THEN '' ELSE coalesce((
    SELECT CASE
      WHEN o.token_max_lifetime_days IS NULL AND o.token_allowed_scopes IS NULL
       AND e.token_max_lifetime_days IS NULL AND e.token_allowed_scopes IS NULL THEN ''
      ELSE coalesce(nullif(hagane_token_policy_layer(c, e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads), ''),
                    hagane_token_policy_layer(c, o.token_max_lifetime_days, o.token_allowed_scopes, o.token_policy_workloads)) END
    FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id WHERE o.id = oid), '') END
$$;

-- The enterprise's layer alone, for its own operations.
CREATE FUNCTION hagane_token_policy_unmet_enterprise(c uuid, eid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN c IS NULL THEN '' ELSE coalesce((
    SELECT CASE WHEN e.token_max_lifetime_days IS NULL AND e.token_allowed_scopes IS NULL THEN ''
      ELSE hagane_token_policy_layer(c, e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads) END
    FROM enterprises e WHERE e.id = eid), '') END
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
  AND (hagane_ip_allows(oid, hagane_client_ip())
       OR EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL))
  AND hagane_token_policy_unmet(c, oid) = ''
$$;

-- Why the conditions aren't met: the provider to sign in with, '!ip' for
-- an address outside the allowlist, or '!token:<why>' for a token the
-- policy refuses (a slug never starts with '!').
CREATE OR REPLACE FUNCTION hagane_sso_unmet(p uuid, c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN hagane_sso_satisfied(p, c, oid) THEN ''
    WHEN NOT hagane_ip_allows(oid, hagane_client_ip())
         AND NOT EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL) THEN '!ip'
    WHEN hagane_token_policy_unmet(c, oid) <> '' THEN '!token:' || hagane_token_policy_unmet(c, oid)
    ELSE coalesce((SELECT ip.slug FROM orgs o JOIN identity_providers ip ON ip.id = o.sso_provider_id WHERE o.id = oid), '') END
$$;

-- The enterprise itself: from outside its list, or with a token its
-- policy refuses, only what every member holds.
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
           CASE WHEN hagane_ip_allows_enterprise(held.id, hagane_client_ip())
                 AND hagane_token_policy_unmet_enterprise(hagane_current_credential(), held.id) = ''
                THEN held.perms ELSE (SELECT perms FROM member) END),
         held.perms
  FROM held
$$;

-- An org's policy (org_login set) or its enterprise's (''), when the
-- caller may read it; for an org, its enterprise's too.
CREATE FUNCTION hagane_token_policy(org_login text)
RETURNS TABLE (found boolean, max_lifetime_days integer, allowed_scopes text[], workloads boolean,
               ent_max_lifetime_days integer, ent_allowed_scopes text[], ent_workloads boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  oid uuid;
BEGIN
  IF org_login <> '' THEN
    SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.tokenpolicy.read' = ANY(a.effective);
    IF oid IS NULL THEN
      RETURN QUERY SELECT false, NULL::integer, NULL::text[], true, NULL::integer, NULL::text[], true;
      RETURN;
    END IF;
    RETURN QUERY SELECT true, o.token_max_lifetime_days, o.token_allowed_scopes, o.token_policy_workloads,
      e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads
    FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id WHERE o.id = oid;
    RETURN;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                 WHERE e.id = eid AND 'enterprise.tokenpolicy.read' = ANY(a.effective)) THEN
    RETURN QUERY SELECT false, NULL::integer, NULL::text[], true, NULL::integer, NULL::text[], true;
    RETURN;
  END IF;
  RETURN QUERY SELECT true, e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads,
    e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads
  FROM enterprises e WHERE e.id = eid;
END $$;

-- Replaces it, for a caller who may: '' when done, else 'forbidden'.
CREATE FUNCTION hagane_set_token_policy(org_login text, days integer, scopes text[], workloads boolean) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  oid uuid;
BEGIN
  IF org_login <> '' THEN
    SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.tokenpolicy.write' = ANY(a.effective);
    IF oid IS NULL THEN
      RETURN 'forbidden';
    END IF;
    UPDATE orgs SET token_max_lifetime_days = days, token_allowed_scopes = scopes, token_policy_workloads = workloads WHERE id = oid;
    RETURN '';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                 WHERE e.id = eid AND 'enterprise.tokenpolicy.write' = ANY(a.effective)) THEN
    RETURN 'forbidden';
  END IF;
  UPDATE enterprises SET token_max_lifetime_days = days, token_allowed_scopes = scopes, token_policy_workloads = workloads WHERE id = eid;
  RETURN '';
END $$;

-- The orgs of the caller's enterprise whose policy refuses the request's
-- credential. A git token can reach any repo its person can, and gitdb
-- doesn't know which credential asked for it, so a credential refused
-- anywhere gets none.
CREATE FUNCTION hagane_token_policy_refusing_orgs() RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(array_agg(o.login ORDER BY lower(o.login)), '{}')
  FROM orgs o WHERE o.enterprise_id = hagane_current_enterprise() AND o.deleted_at IS NULL
    AND hagane_token_policy_unmet(hagane_current_credential(), o.id) <> ''
$$;

-- The policies a new token is made under, which it must meet: org oid's
-- (NULL for none, as for a person's or an enterprise bot's token) and
-- enterprise eid's. No authorization: the caller is already making a
-- token there, and the policies only refuse.
CREATE FUNCTION hagane_token_policy_for(oid uuid, eid uuid)
RETURNS TABLE (layer text, max_lifetime_days integer, allowed_scopes text[], workloads boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT 'enterprise', e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads
  FROM enterprises e WHERE e.id = coalesce((SELECT o.enterprise_id FROM orgs o WHERE o.id = oid), eid)
  UNION ALL
  SELECT o.login, o.token_max_lifetime_days, o.token_allowed_scopes, o.token_policy_workloads FROM orgs o WHERE o.id = oid
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_scope_perms(text[]), hagane_token_policy_layer(uuid, integer, text[], boolean),
  hagane_token_policy_unmet(uuid, uuid), hagane_token_policy_unmet_enterprise(uuid, uuid),
  hagane_token_policy(text), hagane_set_token_policy(text, integer, text[], boolean), hagane_token_policy_for(uuid, uuid),
  hagane_token_policy_refusing_orgs() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_token_policy(text), hagane_set_token_policy(text, integer, text[], boolean),
  hagane_token_policy_for(uuid, uuid), hagane_token_policy_unmet_enterprise(uuid, uuid), hagane_token_policy_refusing_orgs() TO hagane_app;

-- +goose Down
-- +goose StatementBegin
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

CREATE OR REPLACE FUNCTION hagane_sso_unmet(p uuid, c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN hagane_sso_satisfied(p, c, oid) THEN ''
    WHEN NOT hagane_ip_allows(oid, hagane_client_ip())
         AND NOT EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL) THEN '!ip'
    ELSE coalesce((SELECT ip.slug FROM orgs o JOIN identity_providers ip ON ip.id = o.sso_provider_id WHERE o.id = oid), '') END
$$;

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
-- +goose StatementEnd
DROP FUNCTION hagane_token_policy_refusing_orgs();
DROP FUNCTION hagane_token_policy_for(uuid, uuid);
DROP FUNCTION hagane_set_token_policy(text, integer, text[], boolean);
DROP FUNCTION hagane_token_policy(text);
DROP FUNCTION hagane_token_policy_unmet_enterprise(uuid, uuid);
DROP FUNCTION hagane_token_policy_unmet(uuid, uuid);
DROP FUNCTION hagane_token_policy_layer(uuid, integer, text[], boolean);
DROP FUNCTION hagane_scope_perms(text[]);
ALTER TABLE enterprises DROP COLUMN token_policy_workloads, DROP COLUMN token_allowed_scopes, DROP COLUMN token_max_lifetime_days;
ALTER TABLE orgs DROP COLUMN token_policy_workloads, DROP COLUMN token_allowed_scopes, DROP COLUMN token_max_lifetime_days;
DROP TABLE token_scopes;
