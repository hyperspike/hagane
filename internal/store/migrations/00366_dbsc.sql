-- +goose Up
-- Device-bound sessions (DBSC, docs/design/step-up-ssf-dbsc.md §3). Opt-in
-- per enterprise. A session bound to a browser's key keeps the key, the
-- DBSC session identifier, and the hashes of its short-lived bound
-- cookie: the current one and, until it expires, the one before, so a
-- request sent while a refresh was answered still goes through.
ALTER TABLE enterprises ADD COLUMN device_bound_sessions boolean NOT NULL DEFAULT false;
ALTER TABLE credentials
  ADD COLUMN dbsc_session_id      text CHECK (length(dbsc_session_id) <= 100),
  ADD COLUMN dbsc_key             jsonb,
  ADD COLUMN dbsc_cookie_hash     bytea,
  ADD COLUMN dbsc_cookie_expires  timestamptz,
  ADD COLUMN dbsc_prev_hash       bytea,
  ADD COLUMN dbsc_prev_expires    timestamptz;

CREATE TRIGGER enterprises_dbsc_auth AFTER UPDATE OF device_bound_sessions ON enterprises
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_auth_changed('*');

-- 00364's, with what DBSC needs: whether the enterprise has it on, and a
-- bound session's cookies.
DROP FUNCTION hagane_authenticate(bytea, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text, last_used_at timestamptz, gitdb_user text,
               frozen text, frozen_reason text, valid_until timestamptz,
               authenticated_at timestamptz, step_up_pending boolean, provider_slug text, step_up_max_age integer,
               dbsc_enabled boolean, dbsc_bound boolean, dbsc_cookie_hash bytea, dbsc_cookie_expires timestamptz,
               dbsc_prev_hash bytea, dbsc_prev_expires timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, ''), c.last_used_at,
         CASE WHEN p.kind = 'agent' THEN CASE WHEN h.gitdb_id IS NOT NULL THEN lower(h.login) ELSE '' END
              WHEN p.gitdb_id IS NOT NULL THEN lower(p.login) ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN 'credential' WHEN p.frozen_at IS NOT NULL THEN 'principal'
              WHEN h.frozen_at IS NOT NULL THEN 'human' ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN c.frozen_reason WHEN p.frozen_at IS NOT NULL THEN p.frozen_reason
              WHEN h.frozen_at IS NOT NULL THEN h.frozen_reason ELSE '' END,
         least(c.expires_at, coalesce(c.last_used_at, c.created_at) + c.idle_timeout),
         coalesce(c.authenticated_at, c.created_at),
         CASE WHEN c.kind = 'session'
              THEN coalesce(greatest(c.step_up_after, p.step_up_after) > coalesce(c.authenticated_at, c.created_at), false)
              ELSE coalesce(p.step_up_after > coalesce(p.stepped_up_at, '-infinity'), false)
                OR coalesce(h.step_up_after > coalesce(h.stepped_up_at, '-infinity'), false) END,
         CASE WHEN c.kind = 'session' THEN coalesce(ip.slug, '') ELSE '' END,
         e.step_up_max_age,
         e.device_bound_sessions AND c.kind = 'session',
         c.dbsc_key IS NOT NULL,
         c.dbsc_cookie_hash, c.dbsc_cookie_expires, c.dbsc_prev_hash, c.dbsc_prev_expires
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  JOIN enterprises e ON e.id = p.enterprise_id
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;

-- +goose StatementBegin
-- The live session the secret names, for DBSC's endpoints (no principal
-- yet): whether its enterprise has DBSC on, and its binding if any.
CREATE FUNCTION hagane_dbsc_session(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, enabled boolean, bound boolean, session_id text, public_key jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, e.device_bound_sessions, c.dbsc_key IS NOT NULL, coalesce(c.dbsc_session_id, ''), coalesce(c.dbsc_key, 'null')
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL AND p.frozen_at IS NULL
  JOIN enterprises e ON e.id = p.enterprise_id
  WHERE c.secret_hash = secret AND c.kind = 'session' AND c.revoked_at IS NULL AND c.frozen_at IS NULL
    AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Binds a session to a key, once: false when it is bound already, or its
-- enterprise has DBSC off.
CREATE FUNCTION hagane_dbsc_bind(credential uuid, sid text, key jsonb, cookie bytea, expires timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE credentials c SET dbsc_session_id = sid, dbsc_key = key, dbsc_cookie_hash = cookie, dbsc_cookie_expires = expires
  FROM principals p JOIN enterprises e ON e.id = p.enterprise_id
  WHERE c.id = credential AND c.kind = 'session' AND c.dbsc_key IS NULL AND c.revoked_at IS NULL
    AND p.id = c.principal_id AND e.device_bound_sessions;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A refresh's new bound cookie; the one before stays good until it expires.
CREATE FUNCTION hagane_dbsc_refresh(credential uuid, cookie bytea, expires timestamptz, at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials SET dbsc_prev_hash = CASE WHEN dbsc_cookie_expires > at THEN dbsc_cookie_hash END,
    dbsc_prev_expires = CASE WHEN dbsc_cookie_expires > at THEN dbsc_cookie_expires END,
    dbsc_cookie_hash = cookie, dbsc_cookie_expires = expires
  WHERE id = credential AND kind = 'session' AND dbsc_key IS NOT NULL AND revoked_at IS NULL
$$;
-- +goose StatementEnd

-- 00364's, with device_bound_sessions.
DROP FUNCTION hagane_set_session_settings(uuid, int);
-- +goose StatementBegin
CREATE FUNCTION hagane_set_session_settings(eid uuid, max_age int, dbsc boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.idps.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN false;
  END IF;
  UPDATE enterprises SET step_up_max_age = coalesce(max_age, step_up_max_age),
    device_bound_sessions = coalesce(dbsc, device_bound_sessions) WHERE id = eid;
  RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_dbsc_session(bytea, timestamptz), hagane_dbsc_bind(uuid, text, jsonb, bytea, timestamptz),
  hagane_dbsc_refresh(uuid, bytea, timestamptz, timestamptz), hagane_set_session_settings(uuid, int, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_dbsc_session(bytea, timestamptz), hagane_dbsc_bind(uuid, text, jsonb, bytea, timestamptz),
  hagane_dbsc_refresh(uuid, bytea, timestamptz, timestamptz), hagane_set_session_settings(uuid, int, boolean) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_set_session_settings(uuid, int, boolean);
-- +goose StatementBegin
CREATE FUNCTION hagane_set_session_settings(eid uuid, max_age int) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.idps.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN false;
  END IF;
  UPDATE enterprises SET step_up_max_age = coalesce(max_age, step_up_max_age) WHERE id = eid;
  RETURN true;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_set_session_settings(uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_set_session_settings(uuid, int) TO hagane_app;
DROP FUNCTION hagane_dbsc_refresh(uuid, bytea, timestamptz, timestamptz);
DROP FUNCTION hagane_dbsc_bind(uuid, text, jsonb, bytea, timestamptz);
DROP FUNCTION hagane_dbsc_session(bytea, timestamptz);

DROP FUNCTION hagane_authenticate(bytea, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text, last_used_at timestamptz, gitdb_user text,
               frozen text, frozen_reason text, valid_until timestamptz,
               authenticated_at timestamptz, step_up_pending boolean, provider_slug text, step_up_max_age integer)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, ''), c.last_used_at,
         CASE WHEN p.kind = 'agent' THEN CASE WHEN h.gitdb_id IS NOT NULL THEN lower(h.login) ELSE '' END
              WHEN p.gitdb_id IS NOT NULL THEN lower(p.login) ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN 'credential' WHEN p.frozen_at IS NOT NULL THEN 'principal'
              WHEN h.frozen_at IS NOT NULL THEN 'human' ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN c.frozen_reason WHEN p.frozen_at IS NOT NULL THEN p.frozen_reason
              WHEN h.frozen_at IS NOT NULL THEN h.frozen_reason ELSE '' END,
         least(c.expires_at, coalesce(c.last_used_at, c.created_at) + c.idle_timeout),
         coalesce(c.authenticated_at, c.created_at),
         CASE WHEN c.kind = 'session'
              THEN coalesce(greatest(c.step_up_after, p.step_up_after) > coalesce(c.authenticated_at, c.created_at), false)
              ELSE coalesce(p.step_up_after > coalesce(p.stepped_up_at, '-infinity'), false)
                OR coalesce(h.step_up_after > coalesce(h.stepped_up_at, '-infinity'), false) END,
         CASE WHEN c.kind = 'session' THEN coalesce(ip.slug, '') ELSE '' END,
         e.step_up_max_age
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  JOIN enterprises e ON e.id = p.enterprise_id
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;

DROP TRIGGER enterprises_dbsc_auth ON enterprises;
ALTER TABLE credentials DROP COLUMN dbsc_prev_expires, DROP COLUMN dbsc_prev_hash, DROP COLUMN dbsc_cookie_expires,
  DROP COLUMN dbsc_cookie_hash, DROP COLUMN dbsc_key, DROP COLUMN dbsc_session_id;
ALTER TABLE enterprises DROP COLUMN device_bound_sessions;
