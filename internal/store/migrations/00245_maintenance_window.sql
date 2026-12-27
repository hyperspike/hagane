-- Maintenance mode, M2 (docs/design/maintenance-and-upgrades.md, decision
-- 11): signing in while the database can't be written. Sessions made then
-- live in Valkey (internal/window), under the credential id they'll have
-- in Postgres; one replica writes them here once it can.
--
-- Such a session has no credentials row until then, so the SSO rule can't
-- read which provider it signed in through: the request says, in
-- hagane.session_provider (store.Caller.SessionProvider), and
-- hagane_sso_satisfied reads it for a session with no row.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION hagane_window_provider() RETURNS uuid
LANGUAGE sql STABLE AS $$
  SELECT nullif(current_setting('hagane.session_provider', true), '')::uuid
$$;

-- A credential id with no row that is the request's window session: the
-- permission functions take it as a session (no narrowing) instead of as
-- no credential at all.
CREATE FUNCTION hagane_window_credential(c uuid) RETURNS boolean
LANGUAGE sql STABLE AS $$
  SELECT c IS NOT NULL AND c = hagane_current_credential() AND hagane_window_provider() IS NOT NULL
$$;

-- 00104's, with a window session as a session.
CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[];
  cred credentials;
BEGIN
  IF c IS NULL THEN
    perms := hagane_principal_repo_perms(p, rid);
    IF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
      perms := array_remove(perms, 'repo.issues.confidential.read');
    END IF;
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND AND NOT hagane_window_credential(c) THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL THEN
    perms := coalesce(hagane_visibility_repo_perms(p, rid), '{}');
    IF rid = ANY(cred.repo_ids) AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running') THEN
      perms := ARRAY(SELECT DISTINCT unnest(perms || cred.permissions) ORDER BY 1);
    END IF;
    RETURN perms;
  END IF;
  perms := hagane_principal_repo_perms(p, rid);
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM repos WHERE id = rid)) THEN
    perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  ELSIF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
    perms := array_remove(perms, 'repo.issues.confidential.read');
  END IF;
  RETURN perms;
END $$;

-- 00156's, with a window session as a session.
CREATE OR REPLACE FUNCTION hagane_effective_project_perms(p uuid, c uuid, pid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[];
  cred credentials;
  vis text[] := CASE WHEN EXISTS (SELECT 1 FROM projects j JOIN orgs o ON o.id = j.org_id AND o.deleted_at IS NULL
                                  WHERE j.id = pid AND j.public)
                THEN hagane_project_role_perms('read') ELSE '{}' END;
BEGIN
  IF c IS NULL THEN
    RETURN hagane_principal_project_perms(p, pid);
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND AND NOT hagane_window_credential(c) THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL OR cred.repo_ids IS NOT NULL THEN
    perms := vis;
  ELSE
    perms := hagane_principal_project_perms(p, pid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM projects WHERE id = pid)) THEN
    perms := hagane_intersect(perms, vis);
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;

-- 00156's, with a window session as a session.
CREATE OR REPLACE FUNCTION hagane_effective_projects_perms(p uuid, c uuid, pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  cred credentials;
  readp text[] := hagane_project_role_perms('read');
BEGIN
  IF c IS NULL THEN
    RETURN QUERY SELECT x.project_id, x.perms FROM hagane_principal_projects_perms(p, pids) x;
    RETURN;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND AND NOT hagane_window_credential(c) THEN
    RETURN QUERY SELECT j.id, '{}'::text[] FROM projects j WHERE pids IS NULL OR j.id = ANY(pids);
    RETURN;
  END IF;
  RETURN QUERY
  WITH js AS (
    SELECT j.id, j.org_id, CASE WHEN j.public AND o.deleted_at IS NULL THEN readp ELSE '{}'::text[] END AS vis
    FROM projects j JOIN orgs o ON o.id = j.org_id WHERE pids IS NULL OR j.id = ANY(pids)
  ),
  held AS (
    SELECT js.id, js.org_id, js.vis,
      CASE WHEN cred.task_id IS NOT NULL OR cred.repo_ids IS NOT NULL THEN js.vis ELSE pp.perms END AS perms
    FROM js JOIN hagane_principal_projects_perms(p, pids) pp ON pp.project_id = js.id
  ),
  sso AS (SELECT o.org_id, hagane_sso_satisfied(p, c, o.org_id) AS ok FROM (SELECT DISTINCT org_id FROM held) o),
  capped AS (
    SELECT h.id, CASE WHEN s.ok IS FALSE THEN hagane_intersect(h.perms, h.vis) ELSE h.perms END AS perms
    FROM held h LEFT JOIN sso s ON s.org_id = h.org_id
  )
  SELECT x.id, CASE WHEN cred.permissions IS NOT NULL THEN hagane_intersect(x.perms, cred.permissions) ELSE x.perms END
  FROM capped x;
END $$;

-- 00167's, with a window session as a session.
CREATE OR REPLACE FUNCTION hagane_request_enterprise_perms(eid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c uuid := hagane_current_credential(); cred credentials; perms text[];
BEGIN
  perms := coalesce(hagane_principal_enterprise_perms(hagane_current_principal(), eid), '{}');
  IF c IS NULL THEN
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND AND NOT hagane_window_credential(c) OR cred.task_id IS NOT NULL THEN
    RETURN '{}';
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;

-- 00159's, with a window session's provider for a session with no row.
CREATE OR REPLACE FUNCTION hagane_sso_satisfied(p uuid, c uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT o.sso_provider_id IS NULL OR pr.id IS NULL OR pr.kind = 'bot' OR CASE
      WHEN pr.kind = 'user' AND cr.kind = 'session' THEN cr.provider_id IS NOT DISTINCT FROM o.sso_provider_id
      WHEN pr.kind = 'user' AND cr.id IS NULL AND hagane_window_provider() IS NOT NULL
        THEN hagane_window_provider() = o.sso_provider_id
      ELSE EXISTS (SELECT 1 FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id
                   WHERE x.provider_id = o.sso_provider_id AND ip.disabled_at IS NULL
                     AND x.principal_id = coalesce(pr.on_behalf_of, pr.id)) END
    FROM orgs o LEFT JOIN principals pr ON pr.id = p LEFT JOIN credentials cr ON cr.id = c
    WHERE o.id = oid), true)
  AND (hagane_ip_allows(oid, hagane_client_ip())
       OR EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL))
  AND hagane_token_policy_unmet(c, oid) = ''
  AND NOT hagane_org_frozen(p, c, oid)
$$;

-- hagane_login, reading only: who the identity is, and the provider's
-- session lifetimes. Nobody is provisioned: 'unknown_user' for an identity
-- not yet linked, whatever auto_provision says.
CREATE FUNCTION hagane_login_lookup(provider uuid, sub text,
  OUT outcome text, OUT principal_id uuid, OUT principal_login text, OUT enterprise_id uuid,
  OUT session_ttl interval, OUT idle_timeout interval)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ip identity_providers;
  p principals;
BEGIN
  SELECT * INTO STRICT ip FROM identity_providers WHERE id = provider;
  enterprise_id := ip.enterprise_id; session_ttl := ip.session_ttl; idle_timeout := ip.idle_timeout;
  SELECT pr.* INTO p FROM external_identities x JOIN principals pr ON pr.id = x.principal_id
  WHERE x.provider_id = provider AND x.subject = sub;
  IF NOT FOUND THEN
    outcome := 'unknown_user';
    RETURN;
  END IF;
  principal_id := p.id; principal_login := p.login;
  outcome := CASE WHEN p.deleted_at IS NOT NULL THEN 'disabled' ELSE 'signed_in' END;
END $$;

-- A SAML provider's slug, for signing a window session out at its IdP.
CREATE FUNCTION hagane_saml_provider_slug(pid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT slug FROM identity_providers WHERE id = pid AND kind = 'saml'
$$;

-- hagane_authenticate's principal half, for a window session.
CREATE FUNCTION hagane_window_principal(pid uuid)
RETURNS TABLE (login text, kind text, enterprise_id uuid, gitdb_user text, frozen text, frozen_reason text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.login, p.kind, p.enterprise_id, CASE WHEN p.gitdb_id IS NOT NULL THEN lower(p.login) ELSE '' END,
         CASE WHEN p.frozen_at IS NOT NULL THEN 'principal' ELSE '' END, coalesce(p.frozen_reason, '')
  FROM principals p WHERE p.id = pid AND p.kind = 'user' AND p.deleted_at IS NULL
$$;

-- The flush: a window session as a credential, under its own id; revoked
-- when it was signed out during the window. Writing it twice is harmless.
CREATE FUNCTION hagane_window_session(id_ uuid, principal_ uuid, provider_ uuid, secret bytea,
  created timestamptz, expires timestamptz, idle interval, last_used timestamptz, amr_ text[], acr_ text,
  ip text, ua text, name_id text, session_index text, revoked timestamptz)
RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO credentials (id, principal_id, kind, secret_hash, created_at, expires_at, provider_id,
    idle_timeout, last_used_at, amr, acr, source_ip, user_agent, saml_name_id, saml_session_index, revoked_at)
  SELECT id_, principal_, 'session', secret, created, expires, provider_, idle, last_used, amr_, acr_,
    coalesce(ip, ''), left(coalesce(ua, ''), 512), nullif(name_id, ''), nullif(session_index, ''), revoked
  WHERE EXISTS (SELECT 1 FROM principals WHERE id = principal_ AND deleted_at IS NULL)
  ON CONFLICT (id) DO NOTHING;
END $$;

-- The flush: a credential signed out or revoked during the window.
CREATE FUNCTION hagane_window_revoke(id_ uuid, at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_worker_only();
  UPDATE credentials SET revoked_at = at WHERE id = id_ AND revoked_at IS NULL;
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_window_provider(), hagane_window_credential(uuid), hagane_login_lookup(uuid, text), hagane_saml_provider_slug(uuid), hagane_window_principal(uuid),
  hagane_window_session(uuid, uuid, uuid, bytea, timestamptz, timestamptz, interval, timestamptz, text[], text, text, text, text, text, timestamptz),
  hagane_window_revoke(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_window_provider(), hagane_window_credential(uuid), hagane_login_lookup(uuid, text), hagane_saml_provider_slug(uuid), hagane_window_principal(uuid),
  hagane_window_session(uuid, uuid, uuid, bytea, timestamptz, timestamptz, interval, timestamptz, text[], text, text, text, text, text, timestamptz),
  hagane_window_revoke(uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_window_revoke(uuid, timestamptz);
DROP FUNCTION hagane_window_session(uuid, uuid, uuid, bytea, timestamptz, timestamptz, interval, timestamptz, text[], text, text, text, text, text, timestamptz);
DROP FUNCTION hagane_window_principal(uuid);
DROP FUNCTION hagane_saml_provider_slug(uuid);
DROP FUNCTION hagane_login_lookup(uuid, text);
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
  AND hagane_token_policy_unmet(c, oid) = ''
  AND NOT hagane_org_frozen(p, c, oid)
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[];
  cred credentials;
BEGIN
  IF c IS NULL THEN
    perms := hagane_principal_repo_perms(p, rid);
    IF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
      perms := array_remove(perms, 'repo.issues.confidential.read');
    END IF;
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL THEN
    perms := coalesce(hagane_visibility_repo_perms(p, rid), '{}');
    IF rid = ANY(cred.repo_ids) AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running') THEN
      perms := ARRAY(SELECT DISTINCT unnest(perms || cred.permissions) ORDER BY 1);
    END IF;
    RETURN perms;
  END IF;
  perms := hagane_principal_repo_perms(p, rid);
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM repos WHERE id = rid)) THEN
    perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  ELSIF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
    perms := array_remove(perms, 'repo.issues.confidential.read');
  END IF;
  RETURN perms;
END $$;

CREATE OR REPLACE FUNCTION hagane_effective_project_perms(p uuid, c uuid, pid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[];
  cred credentials;
  vis text[] := CASE WHEN EXISTS (SELECT 1 FROM projects j JOIN orgs o ON o.id = j.org_id AND o.deleted_at IS NULL
                                  WHERE j.id = pid AND j.public)
                THEN hagane_project_role_perms('read') ELSE '{}' END;
BEGIN
  IF c IS NULL THEN
    RETURN hagane_principal_project_perms(p, pid);
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL OR cred.repo_ids IS NOT NULL THEN
    perms := vis;
  ELSE
    perms := hagane_principal_project_perms(p, pid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM projects WHERE id = pid)) THEN
    perms := hagane_intersect(perms, vis);
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;

CREATE OR REPLACE FUNCTION hagane_effective_projects_perms(p uuid, c uuid, pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  cred credentials;
  readp text[] := hagane_project_role_perms('read');
BEGIN
  IF c IS NULL THEN
    RETURN QUERY SELECT x.project_id, x.perms FROM hagane_principal_projects_perms(p, pids) x;
    RETURN;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN QUERY SELECT j.id, '{}'::text[] FROM projects j WHERE pids IS NULL OR j.id = ANY(pids);
    RETURN;
  END IF;
  RETURN QUERY
  WITH js AS (
    SELECT j.id, j.org_id, CASE WHEN j.public AND o.deleted_at IS NULL THEN readp ELSE '{}'::text[] END AS vis
    FROM projects j JOIN orgs o ON o.id = j.org_id WHERE pids IS NULL OR j.id = ANY(pids)
  ),
  held AS (
    SELECT js.id, js.org_id, js.vis,
      CASE WHEN cred.task_id IS NOT NULL OR cred.repo_ids IS NOT NULL THEN js.vis ELSE pp.perms END AS perms
    FROM js JOIN hagane_principal_projects_perms(p, pids) pp ON pp.project_id = js.id
  ),
  sso AS (SELECT o.org_id, hagane_sso_satisfied(p, c, o.org_id) AS ok FROM (SELECT DISTINCT org_id FROM held) o),
  capped AS (
    SELECT h.id, CASE WHEN s.ok IS FALSE THEN hagane_intersect(h.perms, h.vis) ELSE h.perms END AS perms
    FROM held h LEFT JOIN sso s ON s.org_id = h.org_id
  )
  SELECT x.id, CASE WHEN cred.permissions IS NOT NULL THEN hagane_intersect(x.perms, cred.permissions) ELSE x.perms END
  FROM capped x;
END $$;

CREATE OR REPLACE FUNCTION hagane_request_enterprise_perms(eid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c uuid := hagane_current_credential(); cred credentials; perms text[];
BEGIN
  perms := coalesce(hagane_principal_enterprise_perms(hagane_current_principal(), eid), '{}');
  IF c IS NULL THEN
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND OR cred.task_id IS NOT NULL THEN
    RETURN '{}';
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_window_credential(uuid);
DROP FUNCTION hagane_window_provider();
