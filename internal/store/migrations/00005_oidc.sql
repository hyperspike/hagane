-- +goose Up
-- OIDC sign-in. Each enterprise names its identity providers; a person is
-- linked to a provider's subject (external_identities), by SCIM or, where
-- the provider allows it, on first sign-in. A sign-in makes a session
-- credential, bounded by the provider's lifetime and idle timeout.
CREATE TABLE identity_providers (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id  uuid NOT NULL REFERENCES enterprises,
  slug           text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
  issuer         text NOT NULL,
  client_id      text NOT NULL,
  -- client_secret moves to a secret store reference with S3's KMS work.
  client_secret  text NOT NULL DEFAULT '',
  scopes         text[] NOT NULL DEFAULT '{openid,profile,email}',
  auto_provision boolean NOT NULL DEFAULT false,
  session_ttl    interval NOT NULL DEFAULT '12 hours',
  idle_timeout   interval NOT NULL DEFAULT '2 hours',
  disabled_at    timestamptz,
  UNIQUE (enterprise_id, issuer, client_id)
);

CREATE TABLE external_identities (
  provider_id  uuid NOT NULL REFERENCES identity_providers,
  subject      text NOT NULL,
  principal_id uuid NOT NULL REFERENCES principals,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (provider_id, subject),
  UNIQUE (provider_id, principal_id)
);

-- A sign-in in progress: the browser holds the state (hashed here), the
-- server the nonce and the PKCE verifier. Taken once.
CREATE TABLE login_states (
  state_hash   bytea PRIMARY KEY,
  provider_id  uuid NOT NULL REFERENCES identity_providers,
  nonce        text NOT NULL,
  verifier     text NOT NULL,
  return_to    text NOT NULL,
  expires_at   timestamptz NOT NULL
);

ALTER TABLE credentials
  ADD COLUMN provider_id  uuid REFERENCES identity_providers,
  ADD COLUMN idle_timeout interval,
  ADD COLUMN last_used_at timestamptz,
  ADD COLUMN amr          text[],
  ADD COLUMN acr          text;

-- Authentication events carry where they came from and what the IdP said.
ALTER TABLE audit_log
  ADD COLUMN source_ip  text NOT NULL DEFAULT '',
  ADD COLUMN user_agent text NOT NULL DEFAULT '',
  ADD COLUMN detail     jsonb NOT NULL DEFAULT '{}';

-- Logins follow gitdb's name rules (a gitdb user and its personal org
-- carry the lowercased login), as repo names do.
ALTER TABLE principals ADD CONSTRAINT principals_login_gitdb CHECK (
  login ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$' AND login !~ '\.\.' AND lower(login) !~ '(\.|\.git)$');
ALTER TABLE orgs ADD CONSTRAINT orgs_login_gitdb CHECK (
  login ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$' AND login !~ '\.\.' AND lower(login) !~ '(\.|\.git)$');

ALTER TABLE identity_providers ENABLE ROW LEVEL SECURITY;
ALTER TABLE external_identities ENABLE ROW LEVEL SECURITY;
ALTER TABLE login_states ENABLE ROW LEVEL SECURITY;

-- An idle session stops working; the server touches last_used_at (at most
-- once a minute) on use.
DROP FUNCTION hagane_authenticate(bytea, timestamptz);
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text, last_used_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, ''), c.last_used_at
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
$$;

CREATE FUNCTION hagane_touch_credential(cid uuid, at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials SET last_used_at = at
  WHERE id = cid AND (last_used_at IS NULL OR last_used_at < at - interval '1 minute')
$$;

-- The provider a sign-in starts at, by slug.
CREATE FUNCTION hagane_identity_provider(provider_slug text)
RETURNS TABLE (id uuid, enterprise_id uuid, issuer text, client_id text, client_secret text, scopes text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, enterprise_id, issuer, client_id, client_secret, scopes
  FROM identity_providers WHERE slug = provider_slug AND disabled_at IS NULL
$$;

-- +goose StatementBegin
CREATE FUNCTION hagane_login_begin(state_hash bytea, provider uuid, nonce text, verifier text,
  return_to text, expires timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM login_states WHERE expires_at < now() - interval '1 hour';
  INSERT INTO login_states VALUES (state_hash, provider, nonce, verifier, return_to, expires);
$$;
-- +goose StatementEnd

CREATE FUNCTION hagane_login_take(hash bytea, at timestamptz)
RETURNS TABLE (provider_id uuid, nonce text, verifier text, return_to text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM login_states s WHERE s.state_hash = hash AND s.expires_at > at
  RETURNING s.provider_id, s.nonce, s.verifier, s.return_to
$$;

-- hagane_login finishes a sign-in: the linked principal or, where the
-- provider allows it, a new user named login, then a session. outcome is
-- signed_in, provisioned, unknown_user, taken_login (a provisioning name
-- someone has), invalid_login (one gitdb's rules refuse), or disabled (the
-- principal is deleted).
-- +goose StatementBegin
CREATE FUNCTION hagane_login(provider uuid, sub text, login text, display_name text, secret bytea,
  amr text[], acr text, at timestamptz,
  OUT outcome text, OUT principal_id uuid, OUT credential_id uuid, OUT principal_login text,
  OUT enterprise_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ip identity_providers;
  p principals;
BEGIN
  SELECT * INTO STRICT ip FROM identity_providers WHERE id = provider;
  enterprise_id := ip.enterprise_id;
  SELECT pr.* INTO p FROM external_identities x JOIN principals pr ON pr.id = x.principal_id
  WHERE x.provider_id = provider AND x.subject = sub;
  IF FOUND THEN
    IF p.deleted_at IS NOT NULL THEN
      outcome := 'disabled'; principal_id := p.id; principal_login := p.login;
      RETURN;
    END IF;
    outcome := 'signed_in';
  ELSIF NOT ip.auto_provision THEN
    outcome := 'unknown_user';
    RETURN;
  ELSE
    BEGIN
      INSERT INTO principals (id, enterprise_id, login, kind, display_name)
      VALUES (gen_random_uuid(), ip.enterprise_id, login, 'user', coalesce(display_name, ''))
      RETURNING * INTO p;
    EXCEPTION
      WHEN unique_violation THEN
        outcome := 'taken_login';
        RETURN;
      WHEN check_violation THEN
        outcome := 'invalid_login';
        RETURN;
    END;
    INSERT INTO external_identities (provider_id, subject, principal_id) VALUES (provider, sub, p.id);
    outcome := 'provisioned';
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, created_at, expires_at, provider_id,
    idle_timeout, last_used_at, amr, acr)
  VALUES (p.id, 'session', secret, at, at + ip.session_ttl, provider, ip.idle_timeout, at, amr, acr)
  RETURNING id INTO credential_id;
  principal_id := p.id; principal_login := p.login;
END $$;
-- +goose StatementEnd

-- Sign out: revoke the session the secret names. Returns its id.
CREATE FUNCTION hagane_logout(secret bytea, at timestamptz) RETURNS uuid
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials SET revoked_at = at
  WHERE secret_hash = secret AND kind = 'session' AND revoked_at IS NULL
  RETURNING id
$$;

-- Authentication events are written before there is a request principal,
-- so through this: the enterprise and actor come from the credential (a
-- sign-in or sign-out) or the IdP (a refused sign-in), never the caller,
-- and only auth.* events.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_auth(provider uuid, credential uuid, ev text, attempted_login text,
  ip text, ua text, detail jsonb, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ent uuid;
  p principals;
BEGIN
  IF ev NOT LIKE 'auth.%' THEN
    RAISE EXCEPTION 'hagane_audit_auth: % is not an authentication event', ev;
  END IF;
  IF credential IS NOT NULL THEN
    SELECT pr.* INTO STRICT p FROM credentials c JOIN principals pr ON pr.id = c.principal_id WHERE c.id = credential;
    ent := p.enterprise_id;
  ELSE
    SELECT enterprise_id INTO STRICT ent FROM identity_providers WHERE id = provider;
  END IF;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id,
    resource, source_ip, user_agent, detail)
  VALUES (ent, at, ev, ev, p.id, coalesce(p.login, attempted_login, ''), coalesce(p.kind, ''), credential,
    CASE WHEN provider IS NULL THEN '' ELSE 'idp:' || provider END, coalesce(ip, ''), coalesce(ua, ''), detail);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_audit_auth(uuid, uuid, text, text, text, text, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_auth(uuid, uuid, text, text, text, text, jsonb, timestamptz) TO hagane_app;

REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz), hagane_touch_credential(uuid, timestamptz),
  hagane_identity_provider(text), hagane_login_begin(bytea, uuid, text, text, text, timestamptz),
  hagane_login_take(bytea, timestamptz), hagane_login(uuid, text, text, text, bytea, text[], text, timestamptz),
  hagane_logout(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz), hagane_touch_credential(uuid, timestamptz),
  hagane_identity_provider(text), hagane_login_begin(bytea, uuid, text, text, text, timestamptz),
  hagane_login_take(bytea, timestamptz), hagane_login(uuid, text, text, text, bytea, text[], text, timestamptz),
  hagane_logout(bytea, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_audit_auth(uuid, uuid, text, text, text, text, jsonb, timestamptz);
DROP FUNCTION hagane_logout(bytea, timestamptz);
DROP FUNCTION hagane_login(uuid, text, text, text, bytea, text[], text, timestamptz);
DROP FUNCTION hagane_login_take(bytea, timestamptz);
DROP FUNCTION hagane_login_begin(bytea, uuid, text, text, text, timestamptz);
DROP FUNCTION hagane_identity_provider(text);
DROP FUNCTION hagane_touch_credential(uuid, timestamptz);
DROP FUNCTION hagane_authenticate(bytea, timestamptz);
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, '')
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
$$;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;
ALTER TABLE orgs DROP CONSTRAINT orgs_login_gitdb;
ALTER TABLE principals DROP CONSTRAINT principals_login_gitdb;
ALTER TABLE audit_log DROP COLUMN detail, DROP COLUMN user_agent, DROP COLUMN source_ip;
ALTER TABLE credentials DROP COLUMN acr, DROP COLUMN amr, DROP COLUMN last_used_at,
  DROP COLUMN idle_timeout, DROP COLUMN provider_id;
DROP TABLE login_states;
DROP TABLE external_identities;
DROP TABLE identity_providers;
