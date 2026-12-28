-- +goose Up
-- OpenID Shared Signals: Hagane as a receiver of an enterprise's IdP's
-- CAEP and RISC events (docs/design/step-up-ssf-dbsc.md §2). One receiver
-- per identity provider: the transmitter's issuer, its JWKS (empty: from
-- its SSF configuration) and the audience its SETs name. The table is read
-- and written only through the functions below.
CREATE TABLE ssf_receivers (
  provider_id      uuid PRIMARY KEY REFERENCES identity_providers ON DELETE CASCADE,
  enterprise_id    uuid NOT NULL REFERENCES enterprises,
  issuer           text NOT NULL CHECK (issuer ~ '^https://' AND length(issuer) <= 500),
  jwks_uri         text NOT NULL DEFAULT '' CHECK (jwks_uri = '' OR (jwks_uri ~ '^https://' AND length(jwks_uri) <= 500)),
  audience         text NOT NULL CHECK (length(audience) BETWEEN 1 AND 500),
  -- A disabled or purged account's API tokens are revoked too (RISC), as
  -- not every org deprovisions through SCIM. On unless turned off.
  revoke_tokens    boolean NOT NULL DEFAULT true,
  created_at       timestamptz NOT NULL,
  updated_at       timestamptz NOT NULL,
  last_event_at    timestamptz,
  last_verified_at timestamptz
);
ALTER TABLE ssf_receivers ENABLE ROW LEVEL SECURITY;

-- Each SET's jti, once (RFC 8417 §2.2), for 7 days: an older SET is refused.
CREATE TABLE ssf_jtis (
  provider_id uuid NOT NULL REFERENCES identity_providers ON DELETE CASCADE,
  jti_hash    bytea NOT NULL,
  expires_at  timestamptz NOT NULL,
  PRIMARY KEY (provider_id, jti_hash)
);
ALTER TABLE ssf_jtis ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- The receiver a push to /ssf/{slug}/events is for, before there is a
-- principal: only a live provider's. Its own issuer too, which iss_sub
-- subjects may name.
CREATE FUNCTION hagane_ssf_receiver(slug_ text)
RETURNS TABLE (provider_id uuid, enterprise_id uuid, provider_issuer text, issuer text, jwks_uri text, audience text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.provider_id, r.enterprise_id, ip.issuer, r.issuer, r.jwks_uri, r.audience
  FROM ssf_receivers r JOIN identity_providers ip ON ip.id = r.provider_id
  WHERE ip.slug = slug_ AND ip.disabled_at IS NULL
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Applies one verified SET. jti_hash once, else replayed. verify records
-- the stream's verification. Otherwise the subject (subject_kind sub: the
-- person's subject at the provider; email: a verified email from it) is
-- found among the provider's people, and action done to them:
--   revoke_sessions  their sessions from the provider end
--   step_up          their sessions and tokens need a sign-in after at
--   revoke_step_up   both
--   freeze           every session ends, and the person is frozen; their
--                    API tokens are revoked too, unless the receiver says not
--   none             nothing (audited all the same)
-- Returns the outcome (verified, replayed, unknown_subject, or the action)
-- and the person's login.
CREATE FUNCTION hagane_ssf_apply(provider uuid, jti_hash_ bytea, event_ text, subject_kind text, subject text,
  action text, detail jsonb, at timestamptz, OUT outcome text, OUT login text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r ssf_receivers;
  p principals;
  revoked int := 0;
  tokens int := 0;
BEGIN
  login := '';
  SELECT * INTO STRICT r FROM ssf_receivers x WHERE x.provider_id = provider;
  DELETE FROM ssf_jtis j WHERE j.provider_id = provider AND j.expires_at < at;
  INSERT INTO ssf_jtis VALUES (provider, jti_hash_, at + interval '7 days') ON CONFLICT DO NOTHING;
  IF NOT FOUND THEN
    outcome := 'replayed';
    RETURN;
  END IF;
  UPDATE ssf_receivers x SET last_event_at = at WHERE x.provider_id = provider;
  IF action = 'verify' THEN
    UPDATE ssf_receivers x SET last_verified_at = at WHERE x.provider_id = provider;
    outcome := 'verified';
    RETURN;
  END IF;
  IF subject_kind = 'sub' THEN
    SELECT pr.* INTO p FROM external_identities x JOIN principals pr ON pr.id = x.principal_id
    WHERE x.provider_id = provider AND x.subject = hagane_ssf_apply.subject;
  ELSIF subject_kind = 'email' THEN
    SELECT pr.* INTO p FROM external_identities x JOIN principals pr ON pr.id = x.principal_id
    WHERE x.provider_id = provider AND x.email <> '' AND lower(x.email) = lower(hagane_ssf_apply.subject)
    ORDER BY x.principal_id LIMIT 1;
  END IF;
  IF p.id IS NULL OR p.deleted_at IS NOT NULL THEN
    outcome := 'unknown_subject';
    RETURN;
  END IF;
  login := p.login;
  IF action IN ('revoke_sessions', 'revoke_step_up') THEN
    UPDATE credentials c SET revoked_at = at
    WHERE c.principal_id = p.id AND c.kind = 'session' AND c.provider_id = provider AND c.revoked_at IS NULL;
    GET DIAGNOSTICS revoked = ROW_COUNT;
  END IF;
  IF action IN ('step_up', 'revoke_step_up') THEN
    UPDATE principals x SET step_up_after = greatest(x.step_up_after, at) WHERE x.id = p.id;
  END IF;
  IF action = 'freeze' THEN
    UPDATE credentials c SET revoked_at = at
    WHERE c.principal_id = p.id AND c.kind = 'session' AND c.revoked_at IS NULL;
    GET DIAGNOSTICS revoked = ROW_COUNT;
    IF r.revoke_tokens THEN
      UPDATE credentials c SET revoked_at = at
      WHERE c.principal_id = p.id AND c.kind = 'token' AND c.revoked_at IS NULL;
      GET DIAGNOSTICS tokens = ROW_COUNT;
    END IF;
    UPDATE principals x SET frozen_at = at, frozen_by = NULL, frozen_finding = NULL,
      frozen_reason = 'The identity provider said the account was ' ||
        CASE WHEN event_ LIKE '%account-purged' THEN 'deleted' ELSE 'disabled' END || ' (OpenID RISC).'
    WHERE x.id = p.id AND x.frozen_at IS NULL
      AND NOT EXISTS (SELECT 1 FROM enterprises e WHERE e.actions_bot = x.id);
  END IF;
  outcome := action;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (r.enterprise_id, at, 'ssf.event.received', 'ssf', 'hagane', 'bot', 'idp:' || provider,
    detail || jsonb_build_object('event', event_, 'action', action, 'principal', p.login, 'sessions_revoked', revoked, 'tokens_revoked', tokens));
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The provider slug's receiver, for a holder of enterprise.idps.read in
-- the caller's enterprise; none when it has none or they may not.
CREATE FUNCTION hagane_ssf_receiver_get(slug_ text)
RETURNS TABLE (issuer text, jwks_uri text, audience text, revoke_tokens boolean, created_at timestamptz, updated_at timestamptz,
               last_event_at timestamptz, last_verified_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.issuer, r.jwks_uri, r.audience, r.revoke_tokens, r.created_at, r.updated_at, r.last_event_at, r.last_verified_at
  FROM ssf_receivers r JOIN identity_providers ip ON ip.id = r.provider_id
  WHERE ip.slug = slug_ AND ip.enterprise_id = hagane_current_enterprise()
    AND 'enterprise.idps.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), ip.enterprise_id))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Sets the provider slug's receiver, for a holder of enterprise.idps.write:
-- false when there is no such provider in the caller's enterprise, or they
-- may not.
CREATE FUNCTION hagane_ssf_receiver_set(slug_ text, issuer_ text, jwks_ text, audience_ text, revoke_tokens_ boolean, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ip identity_providers;
BEGIN
  SELECT * INTO ip FROM identity_providers x WHERE x.slug = slug_ AND x.enterprise_id = hagane_current_enterprise();
  IF NOT FOUND OR NOT 'enterprise.idps.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), ip.enterprise_id)) THEN
    RETURN false;
  END IF;
  INSERT INTO ssf_receivers (provider_id, enterprise_id, issuer, jwks_uri, audience, revoke_tokens, created_at, updated_at)
  VALUES (ip.id, ip.enterprise_id, issuer_, jwks_, audience_, revoke_tokens_, at, at)
  ON CONFLICT (provider_id) DO UPDATE SET issuer = excluded.issuer, jwks_uri = excluded.jwks_uri,
    audience = excluded.audience, revoke_tokens = excluded.revoke_tokens, updated_at = excluded.updated_at;
  RETURN true;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_ssf_receiver_delete(slug_ text) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ip identity_providers;
BEGIN
  SELECT * INTO ip FROM identity_providers x WHERE x.slug = slug_ AND x.enterprise_id = hagane_current_enterprise();
  IF NOT FOUND OR NOT 'enterprise.idps.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), ip.enterprise_id)) THEN
    RETURN false;
  END IF;
  DELETE FROM ssf_receivers r WHERE r.provider_id = ip.id;
  DELETE FROM ssf_jtis j WHERE j.provider_id = ip.id;
  RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_ssf_receiver(text), hagane_ssf_apply(uuid, bytea, text, text, text, text, jsonb, timestamptz),
  hagane_ssf_receiver_get(text), hagane_ssf_receiver_set(text, text, text, text, boolean, timestamptz),
  hagane_ssf_receiver_delete(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_ssf_receiver(text), hagane_ssf_apply(uuid, bytea, text, text, text, text, jsonb, timestamptz),
  hagane_ssf_receiver_get(text), hagane_ssf_receiver_set(text, text, text, text, boolean, timestamptz),
  hagane_ssf_receiver_delete(text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_ssf_receiver_delete(text);
DROP FUNCTION hagane_ssf_receiver_set(text, text, text, text, boolean, timestamptz);
DROP FUNCTION hagane_ssf_receiver_get(text);
DROP FUNCTION hagane_ssf_apply(uuid, bytea, text, text, text, text, jsonb, timestamptz);
DROP FUNCTION hagane_ssf_receiver(text);
DROP TABLE ssf_jtis;
DROP TABLE ssf_receivers;
