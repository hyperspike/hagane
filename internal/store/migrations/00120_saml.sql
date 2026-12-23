-- +goose Up
-- SAML 2.0 sign-in (S2's last sign-in gap): an identity provider of kind
-- saml is a SAML IdP. Its issuer is the IdP's entity ID, its metadata (the
-- SSO endpoint and the certificates its responses are signed with) is
-- saml_metadata, and its subject is the assertion's NameID, or the
-- attribute subject_claim names. Hagane is the service provider at
-- /login/{slug}/saml: it sends unsigned AuthnRequests by HTTP-Redirect and
-- takes signed responses by HTTP-POST. Everything after the assertion is
-- OIDC's: the same external identities, SCIM, sessions, org SSO and audit.

ALTER TABLE identity_providers DROP CONSTRAINT identity_providers_kind_check;
ALTER TABLE identity_providers ADD CONSTRAINT identity_providers_kind_check CHECK (kind IN ('oidc', 'entra', 'saml'));
ALTER TABLE identity_providers ADD COLUMN saml_metadata text NOT NULL DEFAULT ''
  CHECK (length(saml_metadata) <= 200000);

-- Each assertion signs in once (saml-profiles §4.1.4.5): its ID is kept
-- until it would have expired anyway.
CREATE TABLE saml_assertions (
  provider_id uuid NOT NULL REFERENCES identity_providers ON DELETE CASCADE,
  id_hash     bytea NOT NULL CHECK (length(id_hash) = 32),
  expires_at  timestamptz NOT NULL,
  PRIMARY KEY (provider_id, id_hash)
);
CREATE INDEX saml_assertions_expires ON saml_assertions (expires_at);
ALTER TABLE saml_assertions ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- A SAML provider's metadata, for sign-in (it's public: the IdP publishes it).
CREATE FUNCTION hagane_saml_metadata(provider_slug text) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT saml_metadata FROM identity_providers WHERE slug = provider_slug AND kind = 'saml' AND disabled_at IS NULL
$$;

-- Records that an assertion was used: false if it already was. Forgets
-- the ones that have expired.
CREATE FUNCTION hagane_saml_consume(provider uuid, id_hash_ bytea, expires timestamptz, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM saml_assertions WHERE expires_at < at;
  INSERT INTO saml_assertions (provider_id, id_hash, expires_at) VALUES (provider, id_hash_, greatest(expires, at))
    ON CONFLICT DO NOTHING;
  RETURN FOUND;
END $$;

-- Sets a SAML provider's metadata, for the enterprise's owners: its entity
-- ID must stay its issuer (the identities linked to it are its subjects).
CREATE FUNCTION hagane_set_idp_saml(eid uuid, slug_ text, entity_id text, metadata text) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p identity_providers;
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    RETURN 'forbidden';
  END IF;
  SELECT * INTO p FROM identity_providers WHERE enterprise_id = eid AND slug = slug_;
  IF p.id IS NULL OR p.kind <> 'saml' THEN
    RETURN 'not_saml';
  END IF;
  IF p.issuer <> entity_id THEN
    RETURN 'other_entity';
  END IF;
  UPDATE identity_providers SET saml_metadata = metadata WHERE id = p.id;
  RETURN '';
END $$;

-- The metadata of the enterprise's SAML providers, for their owners.
CREATE FUNCTION hagane_idps_saml(eid uuid) RETURNS TABLE (slug text, metadata text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT slug, saml_metadata FROM identity_providers
  WHERE enterprise_id = eid AND kind = 'saml' AND hagane_idp_admin(eid, 'enterprise.idps.read')
  ORDER BY slug
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_saml_metadata(text), hagane_saml_consume(uuid, bytea, timestamptz, timestamptz),
  hagane_set_idp_saml(uuid, text, text, text), hagane_idps_saml(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_saml_metadata(text), hagane_saml_consume(uuid, bytea, timestamptz, timestamptz),
  hagane_set_idp_saml(uuid, text, text, text), hagane_idps_saml(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_idps_saml(uuid);
DROP FUNCTION hagane_set_idp_saml(uuid, text, text, text);
DROP FUNCTION hagane_saml_consume(uuid, bytea, timestamptz, timestamptz);
DROP FUNCTION hagane_saml_metadata(text);
DROP TABLE saml_assertions;
DELETE FROM identity_providers WHERE kind = 'saml';
ALTER TABLE identity_providers DROP COLUMN saml_metadata;
ALTER TABLE identity_providers DROP CONSTRAINT identity_providers_kind_check;
ALTER TABLE identity_providers ADD CONSTRAINT identity_providers_kind_check CHECK (kind IN ('oidc', 'entra'));
