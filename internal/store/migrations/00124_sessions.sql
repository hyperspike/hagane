-- +goose Up
-- Your sessions: where you're signed in, and signing those out. A session
-- keeps the address and browser that signed in; the audit log has them
-- too, but its rows go when their retention ends.
ALTER TABLE credentials
  ADD COLUMN source_ip  text NOT NULL DEFAULT '',
  ADD COLUMN user_agent text NOT NULL DEFAULT '';

-- +goose StatementBegin
-- Notes where a sign-in's new session came from, once.
CREATE FUNCTION hagane_session_origin(cid uuid, ip text, ua text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials SET source_ip = coalesce(ip, ''), user_agent = left(coalesce(ua, ''), 512)
  WHERE id = cid AND kind = 'session' AND source_ip = '' AND user_agent = ''
$$;

-- The caller's sessions that still work, as hagane_authenticate decides.
-- ends_at is when one stops if it isn't used again; NULL: never.
CREATE FUNCTION hagane_sessions(at timestamptz)
RETURNS TABLE (id uuid, created_at timestamptz, last_used_at timestamptz, ends_at timestamptz,
               provider text, source_ip text, user_agent text, current boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.created_at, coalesce(c.last_used_at, c.created_at),
    least(c.expires_at, coalesce(c.last_used_at, c.created_at) + c.idle_timeout),
    coalesce(nullif(ip.display_name, ''), ip.slug, ''), c.source_ip, c.user_agent,
    c.id IS NOT DISTINCT FROM hagane_current_credential()
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.principal_id = hagane_current_principal() AND c.kind = 'session' AND c.revoked_at IS NULL
    AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
$$;

-- Signs out one of the caller's sessions: false if it isn't theirs or has
-- ended already.
CREATE FUNCTION hagane_revoke_session(cid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE credentials SET revoked_at = at WHERE id = (SELECT s.id FROM hagane_sessions(at) s WHERE s.id = cid);
  RETURN FOUND;
END $$;

-- Signs out every session of the caller's but the one asking. Returns how
-- many; NULL when it isn't a session that asks.
CREATE FUNCTION hagane_revoke_other_sessions(at timestamptz) RETURNS integer
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  n integer;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM hagane_sessions(at) s WHERE s.current) THEN
    RETURN NULL;
  END IF;
  UPDATE credentials SET revoked_at = at WHERE id IN (SELECT s.id FROM hagane_sessions(at) s WHERE NOT s.current);
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_session_origin(uuid, text, text), hagane_sessions(timestamptz),
  hagane_revoke_session(uuid, timestamptz), hagane_revoke_other_sessions(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_session_origin(uuid, text, text), hagane_sessions(timestamptz),
  hagane_revoke_session(uuid, timestamptz), hagane_revoke_other_sessions(timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_revoke_other_sessions(timestamptz);
DROP FUNCTION hagane_revoke_session(uuid, timestamptz);
DROP FUNCTION hagane_sessions(timestamptz);
DROP FUNCTION hagane_session_origin(uuid, text, text);
ALTER TABLE credentials DROP COLUMN user_agent, DROP COLUMN source_ip;
