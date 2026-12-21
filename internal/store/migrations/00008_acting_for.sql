-- +goose Up
-- hagane_authenticate also names the gitdb user Hagane's gitdb calls act
-- for: the principal's own, or an agent's human's, and only once that
-- account is synced to gitdb (gitdb refuses to act for a user it doesn't
-- have). Sync names gitdb users by the lowercased login, and logins don't
-- change, so the login is the name.
DROP FUNCTION hagane_authenticate(bytea, timestamptz);
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text, last_used_at timestamptz, gitdb_user text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, ''), c.last_used_at,
         CASE WHEN p.kind = 'agent' THEN CASE WHEN h.gitdb_id IS NOT NULL THEN lower(h.login) ELSE '' END
              WHEN p.gitdb_id IS NOT NULL THEN lower(p.login) ELSE '' END
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
$$;
REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;

-- +goose Down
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
REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;
