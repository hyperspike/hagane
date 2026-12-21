-- +goose Up
-- A SCIM user signs in as its externalId only: the IdP's immutable id for
-- the person (Entra's objectId, Okta's user id). Falling back to the
-- userName (an email address, usually) would let whoever is given a
-- reused address sign in to the account it used to name. Rows made
-- before this keep their subject; a write to one needs an externalId.
--
-- Entra ID, as a kind of identity provider: its sub is pairwise, so the
-- subject is oid, and oid is unique only within a tenant, so an Entra
-- provider is pinned to one tenant: the tenant's own issuer (never
-- /common or /organizations), and sign-in checks the token's tid too.
ALTER TABLE scim_users ADD CONSTRAINT scim_users_external_id_required
  CHECK (external_id IS NOT NULL AND external_id <> '') NOT VALID;

ALTER TABLE identity_providers
  ADD COLUMN kind text NOT NULL DEFAULT 'oidc' CHECK (kind IN ('oidc', 'entra')),
  ADD COLUMN tenant_id text;
-- (tenant_id IS NOT NULL first: a CHECK that comes out NULL passes.)
ALTER TABLE identity_providers ADD CONSTRAINT identity_providers_entra CHECK (kind <> 'entra' OR (
  tenant_id IS NOT NULL AND tenant_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  AND issuer = 'https://login.microsoftonline.com/' || tenant_id || '/v2.0'
  AND subject_claim = 'oid'));

DROP FUNCTION hagane_identity_provider(text);
CREATE FUNCTION hagane_identity_provider(provider_slug text)
RETURNS TABLE (id uuid, enterprise_id uuid, issuer text, client_id text, client_secret text, scopes text[],
               subject_claim text, kind text, tenant_id text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, enterprise_id, issuer, client_id, client_secret, scopes, subject_claim, kind, coalesce(tenant_id, '')
  FROM identity_providers WHERE slug = provider_slug AND disabled_at IS NULL
$$;
REVOKE ALL ON FUNCTION hagane_identity_provider(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_identity_provider(text) TO hagane_app;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_scim_create_user(provider uuid, p_login text, p_user_name text, p_external_id text,
  p_display_name text, p_name jsonb, p_emails jsonb, p_active boolean, at timestamptz,
  OUT outcome text, OUT principal_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ip identity_providers;
  ext text := nullif(p_external_id, '');
  subj text := nullif(p_external_id, '');
  v_id uuid;
  v_kind text;
  change text;
BEGIN
  SELECT * INTO STRICT ip FROM identity_providers WHERE id = provider;
  IF ext IS NULL THEN
    outcome := 'no_external_id';
    RETURN;
  END IF;
  IF EXISTS (SELECT 1 FROM scim_users u WHERE u.provider_id = provider
             AND (lower(u.user_name) = lower(p_user_name) OR u.external_id = ext)) THEN
    outcome := 'exists';
    RETURN;
  END IF;
  SELECT x.principal_id, pr.kind INTO v_id, v_kind
  FROM external_identities x JOIN principals pr ON pr.id = x.principal_id
  WHERE x.provider_id = provider AND x.subject = subj;
  IF FOUND THEN
    IF v_kind <> 'user' OR EXISTS (SELECT 1 FROM scim_users u WHERE u.principal_id = v_id) THEN
      outcome := 'exists';
      RETURN;
    END IF;
    UPDATE principals SET display_name = coalesce(p_display_name, '') WHERE id = v_id;
    outcome := 'adopted';
  ELSE
    BEGIN
      INSERT INTO principals (id, enterprise_id, login, kind, display_name)
      VALUES (gen_random_uuid(), ip.enterprise_id, p_login, 'user', coalesce(p_display_name, ''))
      RETURNING id INTO v_id;
    EXCEPTION
      WHEN unique_violation THEN
        outcome := 'taken_login';
        RETURN;
      WHEN check_violation THEN
        outcome := 'invalid_login';
        RETURN;
    END;
    -- A principal has one subject per provider.
    INSERT INTO external_identities (provider_id, subject, principal_id) VALUES (provider, subj, v_id);
    outcome := 'created';
  END IF;
  INSERT INTO scim_users (principal_id, provider_id, user_name, external_id, name, emails, created_at, updated_at)
  VALUES (v_id, provider, p_user_name, ext, coalesce(p_name, '{}'), coalesce(p_emails, '[]'), at, at);
  change := hagane_scim_set_active(v_id, p_active, at);
  PERFORM hagane_scim_audit(provider, 'scim.user.created', 'principal:' || v_id,
    jsonb_build_object('outcome', outcome, 'user_name', p_user_name, 'external_id', ext, 'active', p_active), at);
  principal_id := v_id;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_scim_replace_user(provider uuid, p uuid, p_version bigint, p_user_name text,
  p_external_id text, p_display_name text, p_name jsonb, p_emails jsonb, p_active boolean, at timestamptz,
  OUT outcome text, OUT change text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  u scim_users;
  ext text := nullif(p_external_id, '');
BEGIN
  change := '';
  IF ext IS NULL THEN
    outcome := 'no_external_id';
    RETURN;
  END IF;
  SELECT * INTO u FROM scim_users WHERE principal_id = p AND provider_id = provider FOR UPDATE;
  IF NOT FOUND THEN
    outcome := 'not_found';
    RETURN;
  END IF;
  IF p_version <> 0 AND p_version <> u.version THEN
    outcome := 'stale';
    RETURN;
  END IF;
  IF EXISTS (SELECT 1 FROM scim_users o WHERE o.provider_id = provider AND o.principal_id <> p
             AND (lower(o.user_name) = lower(p_user_name) OR o.external_id = ext))
     OR EXISTS (SELECT 1 FROM external_identities x WHERE x.provider_id = provider AND x.principal_id <> p
                AND x.subject = ext) THEN
    outcome := 'exists';
    RETURN;
  END IF;
  UPDATE scim_users SET user_name = p_user_name, external_id = ext, name = coalesce(p_name, '{}'),
    emails = coalesce(p_emails, '[]'), version = version + 1, updated_at = at
  WHERE principal_id = p;
  UPDATE principals SET display_name = coalesce(p_display_name, '') WHERE id = p;
  UPDATE external_identities SET subject = ext WHERE provider_id = provider AND principal_id = p;
  change := hagane_scim_set_active(p, p_active, at);
  PERFORM hagane_scim_audit(provider, 'scim.user.updated', 'principal:' || p,
    jsonb_build_object('user_name', p_user_name, 'external_id', ext, 'active', p_active, 'change', change), at);
  outcome := 'updated';
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_scim_replace_user(provider uuid, p uuid, p_version bigint, p_user_name text,
  p_external_id text, p_display_name text, p_name jsonb, p_emails jsonb, p_active boolean, at timestamptz,
  OUT outcome text, OUT change text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  u scim_users;
  ext text := nullif(p_external_id, '');
BEGIN
  change := '';
  SELECT * INTO u FROM scim_users WHERE principal_id = p AND provider_id = provider FOR UPDATE;
  IF NOT FOUND THEN
    outcome := 'not_found';
    RETURN;
  END IF;
  IF p_version <> 0 AND p_version <> u.version THEN
    outcome := 'stale';
    RETURN;
  END IF;
  IF EXISTS (SELECT 1 FROM scim_users o WHERE o.provider_id = provider AND o.principal_id <> p
             AND (lower(o.user_name) = lower(p_user_name) OR o.external_id = ext))
     OR EXISTS (SELECT 1 FROM external_identities x WHERE x.provider_id = provider AND x.principal_id <> p
                AND x.subject = coalesce(ext, p_user_name)) THEN
    outcome := 'exists';
    RETURN;
  END IF;
  UPDATE scim_users SET user_name = p_user_name, external_id = ext, name = coalesce(p_name, '{}'),
    emails = coalesce(p_emails, '[]'), version = version + 1, updated_at = at
  WHERE principal_id = p;
  UPDATE principals SET display_name = coalesce(p_display_name, '') WHERE id = p;
  UPDATE external_identities SET subject = coalesce(ext, p_user_name) WHERE provider_id = provider AND principal_id = p;
  change := hagane_scim_set_active(p, p_active, at);
  PERFORM hagane_scim_audit(provider, 'scim.user.updated', 'principal:' || p,
    jsonb_build_object('user_name', p_user_name, 'external_id', ext, 'active', p_active, 'change', change), at);
  outcome := 'updated';
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_scim_create_user(provider uuid, p_login text, p_user_name text, p_external_id text,
  p_display_name text, p_name jsonb, p_emails jsonb, p_active boolean, at timestamptz,
  OUT outcome text, OUT principal_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ip identity_providers;
  ext text := nullif(p_external_id, '');
  subj text := coalesce(nullif(p_external_id, ''), p_user_name);
  v_id uuid;
  v_kind text;
  change text;
BEGIN
  SELECT * INTO STRICT ip FROM identity_providers WHERE id = provider;
  IF EXISTS (SELECT 1 FROM scim_users u WHERE u.provider_id = provider
             AND (lower(u.user_name) = lower(p_user_name) OR u.external_id = ext)) THEN
    outcome := 'exists';
    RETURN;
  END IF;
  SELECT x.principal_id, pr.kind INTO v_id, v_kind
  FROM external_identities x JOIN principals pr ON pr.id = x.principal_id
  WHERE x.provider_id = provider AND x.subject = subj;
  IF FOUND THEN
    IF v_kind <> 'user' OR EXISTS (SELECT 1 FROM scim_users u WHERE u.principal_id = v_id) THEN
      outcome := 'exists';
      RETURN;
    END IF;
    UPDATE principals SET display_name = coalesce(p_display_name, '') WHERE id = v_id;
    outcome := 'adopted';
  ELSE
    BEGIN
      INSERT INTO principals (id, enterprise_id, login, kind, display_name)
      VALUES (gen_random_uuid(), ip.enterprise_id, p_login, 'user', coalesce(p_display_name, ''))
      RETURNING id INTO v_id;
    EXCEPTION
      WHEN unique_violation THEN
        outcome := 'taken_login';
        RETURN;
      WHEN check_violation THEN
        outcome := 'invalid_login';
        RETURN;
    END;
    -- A principal has one subject per provider.
    INSERT INTO external_identities (provider_id, subject, principal_id) VALUES (provider, subj, v_id);
    outcome := 'created';
  END IF;
  INSERT INTO scim_users (principal_id, provider_id, user_name, external_id, name, emails, created_at, updated_at)
  VALUES (v_id, provider, p_user_name, ext, coalesce(p_name, '{}'), coalesce(p_emails, '[]'), at, at);
  change := hagane_scim_set_active(v_id, p_active, at);
  PERFORM hagane_scim_audit(provider, 'scim.user.created', 'principal:' || v_id,
    jsonb_build_object('outcome', outcome, 'user_name', p_user_name, 'external_id', ext, 'active', p_active), at);
  principal_id := v_id;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_identity_provider(text);
CREATE FUNCTION hagane_identity_provider(provider_slug text)
RETURNS TABLE (id uuid, enterprise_id uuid, issuer text, client_id text, client_secret text, scopes text[],
               subject_claim text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, enterprise_id, issuer, client_id, client_secret, scopes, subject_claim
  FROM identity_providers WHERE slug = provider_slug AND disabled_at IS NULL
$$;
REVOKE ALL ON FUNCTION hagane_identity_provider(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_identity_provider(text) TO hagane_app;

ALTER TABLE identity_providers DROP CONSTRAINT identity_providers_entra;
ALTER TABLE identity_providers DROP COLUMN tenant_id, DROP COLUMN kind;
ALTER TABLE scim_users DROP CONSTRAINT scim_users_external_id_required;
