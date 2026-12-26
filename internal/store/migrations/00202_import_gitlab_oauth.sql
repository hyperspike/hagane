-- +goose Up
-- GitLab connections by OAuth application (docs/design/importers.md §8):
-- the admin makes the application on GitLab, authorizes it once, and the
-- connection acts as them. Its secret is the application's id and secret
-- and the pair of tokens, sealed together. Renewing a pair ends the old
-- one at once, so a connection is renewed under its row's lock, and never
-- while someone is still using the old token (token_in_use_until).
ALTER TABLE import_connections DROP CONSTRAINT import_connections_auth_check,
  ADD CONSTRAINT import_connections_auth_check CHECK (auth IN ('app', 'token', 'oauth')),
  DROP CONSTRAINT import_connections_gitlab_token,
  ADD CONSTRAINT import_connections_forge_auth CHECK (kind = 'github' AND auth IN ('app', 'token') OR kind = 'gitlab' AND auth IN ('token', 'oauth')),
  ADD COLUMN token_in_use_until timestamptz;

-- A flow is GitHub's (an App being registered) or GitLab's (an
-- application being authorized, with its secret and the PKCE verifier,
-- sealed).
ALTER TABLE import_app_flows ADD COLUMN kind text NOT NULL DEFAULT 'github' CHECK (kind IN ('github', 'gitlab')),
  ADD COLUMN secret text NOT NULL DEFAULT '' CHECK (secret = '' OR starts_with(secret, 'hgs1:'));

DROP FUNCTION hagane_import_app_take(uuid, bytea, timestamptz);
DROP FUNCTION hagane_import_app_begin(uuid, bytea, text, text, timestamptz, timestamptz);

-- +goose StatementBegin
CREATE FUNCTION hagane_import_app_begin(eid uuid, hash bytea, kind_ text, name_ text, host_ text, sealed text, expires timestamptz,
  now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.imports.write') THEN
    RAISE EXCEPTION 'not an owner' USING ERRCODE = 'insufficient_privilege';
  END IF;
  DELETE FROM import_app_flows WHERE expires_at < now_at;
  INSERT INTO import_app_flows (state_hash, enterprise_id, principal_id, credential_id, kind, name, host, secret, expires_at)
  VALUES (hash, eid, hagane_current_principal(), hagane_current_credential(), kind_, name_, host_, sealed, expires);
END $$;
-- +goose StatementEnd

-- Takes a flow of a kind, once, for the session that began it.
-- +goose StatementBegin
CREATE FUNCTION hagane_import_app_take(eid uuid, hash bytea, kind_ text, now_at timestamptz)
RETURNS TABLE (name text, host text, secret text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM import_app_flows f WHERE f.state_hash = hash AND f.enterprise_id = eid AND f.kind = kind_ AND f.expires_at >= now_at
    AND f.principal_id = hagane_current_principal() AND f.credential_id = hagane_current_credential()
    AND hagane_idp_admin(eid, 'enterprise.imports.write')
  RETURNING f.name, f.host, f.secret
$$;
-- +goose StatementEnd

-- An OAuth connection's sealed secret and until when its token is in use,
-- locking its row until the transaction ends: whoever holds it may renew
-- the pair. For the worker and for whoever was let use the connection.
-- +goose StatementBegin
CREATE FUNCTION hagane_import_oauth_hold(cid uuid) RETURNS TABLE (secret text, in_use_until timestamptz)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.secret, coalesce(c.token_in_use_until, 'epoch') FROM import_connections c
  WHERE c.id = cid AND c.kind = 'gitlab' AND c.auth = 'oauth'
  FOR UPDATE
$$;
-- +goose StatementEnd

-- Stores a renewed pair (sealed, if any) and until when the token is in
-- use. A failure to renew is the connection's problem.
-- +goose StatementBegin
CREATE FUNCTION hagane_import_oauth_set(cid uuid, sealed text, in_use timestamptz, err text, now_at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE import_connections SET secret = coalesce(sealed, secret), token_in_use_until = in_use,
    updated_at = CASE WHEN sealed IS NULL THEN updated_at ELSE now_at END,
    check_error = CASE WHEN err IS NULL THEN check_error ELSE err END,
    checked_at = CASE WHEN err IS NULL THEN checked_at ELSE now_at END
  WHERE id = cid AND kind = 'gitlab' AND auth = 'oauth'
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_import_app_begin(uuid, bytea, text, text, text, text, timestamptz, timestamptz),
  hagane_import_app_take(uuid, bytea, text, timestamptz), hagane_import_oauth_hold(uuid),
  hagane_import_oauth_set(uuid, text, timestamptz, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_app_begin(uuid, bytea, text, text, text, text, timestamptz, timestamptz),
  hagane_import_app_take(uuid, bytea, text, timestamptz), hagane_import_oauth_hold(uuid),
  hagane_import_oauth_set(uuid, text, timestamptz, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_import_oauth_set(uuid, text, timestamptz, text, timestamptz);
DROP FUNCTION hagane_import_oauth_hold(uuid);
DROP FUNCTION hagane_import_app_take(uuid, bytea, text, timestamptz);
DROP FUNCTION hagane_import_app_begin(uuid, bytea, text, text, text, text, timestamptz, timestamptz);

-- +goose StatementBegin
CREATE FUNCTION hagane_import_app_begin(eid uuid, hash bytea, name_ text, host_ text, expires timestamptz, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.imports.write') THEN
    RAISE EXCEPTION 'not an owner' USING ERRCODE = 'insufficient_privilege';
  END IF;
  DELETE FROM import_app_flows WHERE expires_at < now_at;
  INSERT INTO import_app_flows (state_hash, enterprise_id, principal_id, credential_id, name, host, expires_at)
  VALUES (hash, eid, hagane_current_principal(), hagane_current_credential(), name_, host_, expires);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_import_app_take(eid uuid, hash bytea, now_at timestamptz) RETURNS TABLE (name text, host text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM import_app_flows f WHERE f.state_hash = hash AND f.enterprise_id = eid AND f.expires_at >= now_at
    AND f.principal_id = hagane_current_principal() AND f.credential_id = hagane_current_credential()
    AND hagane_idp_admin(eid, 'enterprise.imports.write')
  RETURNING f.name, f.host
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_import_app_begin(uuid, bytea, text, text, timestamptz, timestamptz), hagane_import_app_take(uuid, bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_app_begin(uuid, bytea, text, text, timestamptz, timestamptz), hagane_import_app_take(uuid, bytea, timestamptz) TO hagane_app;

DELETE FROM import_app_flows WHERE kind <> 'github';
ALTER TABLE import_app_flows DROP COLUMN secret, DROP COLUMN kind;
DELETE FROM import_connections WHERE auth = 'oauth';
ALTER TABLE import_connections DROP COLUMN token_in_use_until,
  DROP CONSTRAINT import_connections_forge_auth,
  ADD CONSTRAINT import_connections_gitlab_token CHECK (kind = 'github' OR auth = 'token'),
  DROP CONSTRAINT import_connections_auth_check,
  ADD CONSTRAINT import_connections_auth_check CHECK (auth IN ('app', 'token'));
