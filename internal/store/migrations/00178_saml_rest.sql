-- +goose Up
-- The rest of SAML (docs/design/saml-and-ssh-certificates.md, slice 1):
-- each SAML provider's own service-provider key, for encrypted assertions
-- and signed requests; IdP-initiated sign-in, off unless a provider turns
-- it on; and single logout, for which each SAML session keeps the NameID
-- and SessionIndex it signed in with.
ALTER TABLE identity_providers
  ADD COLUMN saml_allow_idp_initiated boolean NOT NULL DEFAULT false,
  ADD COLUMN saml_require_encrypted boolean NOT NULL DEFAULT false;

-- A provider's service-provider keys: the current one (retired_at NULL)
-- signs and decrypts; one retired less than 7 days ago still decrypts and
-- stays in the metadata, so the IdP can be given the new certificate. The
-- private key is sealed (secrets.Sealer, the key's provider and id as
-- additional data); the certificate is DER.
CREATE TABLE saml_sp_keys (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  provider_id uuid NOT NULL REFERENCES identity_providers ON DELETE CASCADE,
  sealed_key  text NOT NULL,
  certificate bytea NOT NULL,
  created_at  timestamptz NOT NULL,
  retired_at  timestamptz
);
CREATE UNIQUE INDEX saml_sp_keys_current ON saml_sp_keys (provider_id) WHERE retired_at IS NULL;
ALTER TABLE saml_sp_keys ENABLE ROW LEVEL SECURITY;
-- Written and read only through the functions below.

ALTER TABLE credentials
  ADD COLUMN saml_name_id text,
  ADD COLUMN saml_session_index text;

-- +goose StatementBegin
-- A SAML provider's options, for sign-in.
CREATE FUNCTION hagane_saml_options(provider_slug text)
RETURNS TABLE (allow_idp_initiated boolean, require_encrypted boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT saml_allow_idp_initiated, saml_require_encrypted FROM identity_providers
  WHERE slug = provider_slug AND kind = 'saml' AND disabled_at IS NULL
$$;

-- The same, for the enterprise's owners.
CREATE FUNCTION hagane_idp_saml_options(eid uuid, slug_ text)
RETURNS TABLE (allow_idp_initiated boolean, require_encrypted boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT saml_allow_idp_initiated, saml_require_encrypted FROM identity_providers
  WHERE enterprise_id = eid AND slug = slug_ AND kind = 'saml' AND hagane_idp_admin(eid, 'enterprise.idps.read')
$$;

-- Sets them, for the enterprise's owners: '' or why not.
CREATE FUNCTION hagane_set_saml_options(eid uuid, slug_ text, allow boolean, require boolean) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p identity_providers;
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    RETURN 'forbidden';
  END IF;
  SELECT * INTO p FROM identity_providers WHERE enterprise_id = eid AND slug = slug_;
  IF p.id IS NULL OR p.kind <> 'saml' THEN
    RETURN 'not_saml';
  END IF;
  UPDATE identity_providers SET saml_allow_idp_initiated = coalesce(allow, saml_allow_idp_initiated),
    saml_require_encrypted = coalesce(require, saml_require_encrypted) WHERE id = p.id;
  RETURN '';
END $$;

-- A provider's keys that still work, the current one first: for sign-in,
-- which has no principal, by the provider's id.
CREATE FUNCTION hagane_saml_sp_keys(provider uuid, at timestamptz)
RETURNS TABLE (id uuid, sealed_key text, certificate bytea, created_at timestamptz, retired_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.id, k.sealed_key, k.certificate, k.created_at, k.retired_at FROM saml_sp_keys k
  JOIN identity_providers p ON p.id = k.provider_id AND p.kind = 'saml'
  WHERE k.provider_id = provider AND (k.retired_at IS NULL OR k.retired_at > at - interval '7 days')
  ORDER BY k.retired_at IS NULL DESC, k.created_at DESC
$$;

-- The same for the enterprise's owners, without the sealed keys.
CREATE FUNCTION hagane_idp_saml_keys(eid uuid, slug_ text, at timestamptz)
RETURNS TABLE (id uuid, certificate bytea, created_at timestamptz, retired_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.id, k.certificate, k.created_at, k.retired_at
  FROM identity_providers p, hagane_saml_sp_keys(p.id, at) k
  WHERE p.enterprise_id = eid AND p.slug = slug_ AND hagane_idp_admin(eid, 'enterprise.idps.read')
$$;

-- A provider's first key, made on first use: it's the current one unless
-- another request made one first, which is then returned instead.
CREATE FUNCTION hagane_saml_sp_key_init(provider uuid, kid uuid, sealed text, cert bytea, at timestamptz)
RETURNS TABLE (id uuid, sealed_key text, certificate bytea)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM identity_providers p WHERE p.id = provider AND p.kind = 'saml') THEN
    RETURN;
  END IF;
  INSERT INTO saml_sp_keys (id, provider_id, sealed_key, certificate, created_at) VALUES (kid, provider, sealed, cert, at)
  ON CONFLICT (provider_id) WHERE retired_at IS NULL DO NOTHING;
  RETURN QUERY SELECT k.id, k.sealed_key, k.certificate FROM saml_sp_keys k WHERE k.provider_id = provider AND k.retired_at IS NULL;
END $$;

-- Rotates a provider's key, for the enterprise's owners: the new key is
-- current, and the old one retired now. '' or why not.
CREATE FUNCTION hagane_saml_sp_key_rotate(eid uuid, slug_ text, kid uuid, sealed text, cert bytea, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p identity_providers;
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    RETURN 'forbidden';
  END IF;
  SELECT * INTO p FROM identity_providers WHERE enterprise_id = eid AND slug = slug_ FOR UPDATE;
  IF p.id IS NULL OR p.kind <> 'saml' THEN
    RETURN 'not_saml';
  END IF;
  UPDATE saml_sp_keys SET retired_at = at WHERE provider_id = p.id AND retired_at IS NULL;
  INSERT INTO saml_sp_keys (id, provider_id, sealed_key, certificate, created_at) VALUES (kid, p.id, sealed, cert, at);
  RETURN '';
END $$;

-- Notes the NameID and SessionIndex a SAML sign-in's new session came
-- from, once.
CREATE FUNCTION hagane_session_saml_set(cid uuid, name_id text, session_index text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials SET saml_name_id = name_id, saml_session_index = nullif(session_index, '')
  WHERE id = cid AND kind = 'session' AND saml_name_id IS NULL
$$;

-- The SAML sign-in behind the session with this secret, for signing out
-- at the IdP too: nothing for another session.
CREATE FUNCTION hagane_session_saml(secret_hash_ bytea)
RETURNS TABLE (provider_id uuid, slug text, name_id text, session_index text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id, p.slug, c.saml_name_id, coalesce(c.saml_session_index, '') FROM credentials c
  JOIN identity_providers p ON p.id = c.provider_id AND p.kind = 'saml'
  WHERE c.secret_hash = secret_hash_ AND c.kind = 'session' AND c.saml_name_id IS NOT NULL
$$;

-- An IdP's LogoutRequest: ends the provider's sessions for the NameID,
-- only those with one of the SessionIndexes when it names any, and says
-- which, for the audit log.
CREATE FUNCTION hagane_saml_logout(provider uuid, name_id text, session_indexes text[], at timestamptz)
RETURNS TABLE (credential_id uuid, login text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials c SET revoked_at = at FROM principals p
  WHERE p.id = c.principal_id AND c.provider_id = provider AND c.kind = 'session' AND c.revoked_at IS NULL
    AND c.saml_name_id = name_id
    AND (cardinality(session_indexes) = 0 OR c.saml_session_index = ANY(session_indexes))
  RETURNING c.id, p.login::text
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_saml_options(text), hagane_idp_saml_options(uuid, text), hagane_set_saml_options(uuid, text, boolean, boolean),
  hagane_saml_sp_keys(uuid, timestamptz), hagane_idp_saml_keys(uuid, text, timestamptz),
  hagane_saml_sp_key_init(uuid, uuid, text, bytea, timestamptz),
  hagane_saml_sp_key_rotate(uuid, text, uuid, text, bytea, timestamptz),
  hagane_session_saml_set(uuid, text, text), hagane_session_saml(bytea),
  hagane_saml_logout(uuid, text, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_saml_options(text), hagane_idp_saml_options(uuid, text), hagane_set_saml_options(uuid, text, boolean, boolean),
  hagane_saml_sp_keys(uuid, timestamptz), hagane_idp_saml_keys(uuid, text, timestamptz),
  hagane_saml_sp_key_init(uuid, uuid, text, bytea, timestamptz),
  hagane_saml_sp_key_rotate(uuid, text, uuid, text, bytea, timestamptz),
  hagane_session_saml_set(uuid, text, text), hagane_session_saml(bytea),
  hagane_saml_logout(uuid, text, text[], timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_saml_logout(uuid, text, text[], timestamptz);
DROP FUNCTION hagane_session_saml(bytea);
DROP FUNCTION hagane_session_saml_set(uuid, text, text);
DROP FUNCTION hagane_saml_sp_key_rotate(uuid, text, uuid, text, bytea, timestamptz);
DROP FUNCTION hagane_saml_sp_key_init(uuid, uuid, text, bytea, timestamptz);
DROP FUNCTION hagane_idp_saml_keys(uuid, text, timestamptz);
DROP FUNCTION hagane_saml_sp_keys(uuid, timestamptz);
DROP FUNCTION hagane_set_saml_options(uuid, text, boolean, boolean);
DROP FUNCTION hagane_idp_saml_options(uuid, text);
DROP FUNCTION hagane_saml_options(text);
ALTER TABLE credentials DROP COLUMN saml_session_index, DROP COLUMN saml_name_id;
DROP TABLE saml_sp_keys;
ALTER TABLE identity_providers DROP COLUMN saml_require_encrypted, DROP COLUMN saml_allow_idp_initiated;
