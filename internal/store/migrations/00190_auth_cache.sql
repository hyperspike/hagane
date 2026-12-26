-- +goose Up
-- Caching credentials and repo metadata (docs/design/caching.md §4, C8).
--
-- Each process keeps what hagane_authenticate and GetRepo answered, for
-- at most 30 seconds, and only while it listens on hagane_auth. These
-- triggers send a notice for every change those answers depend on, and
-- the listener drops what the notice names. A notice is sent at commit,
-- whatever made the change, so a revoke in SQL (a trigger's, WAG's)
-- reaches the cache as one through the API does. Payloads:
--   c:<credential id>  a credential changed or went (its use alone,
--                      last_used_at, is not a change)
--   p:<principal id>   a principal changed or went: its credentials, and
--                      its agents', which carry its login and freeze
--   *                  an identity provider was disabled, enabled or
--                      deleted: its sessions
--   r:<repo id>        a repo changed or went
--   o:<org id>         an org changed or went: its repos carry its login

-- +goose StatementBegin
CREATE FUNCTION hagane_auth_changed() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF TG_ARGV[0] = '*' THEN
    PERFORM pg_notify('hagane_auth', '*');
  ELSIF TG_OP = 'DELETE' THEN
    PERFORM pg_notify('hagane_auth', TG_ARGV[0] || ':' || OLD.id);
  ELSE
    PERFORM pg_notify('hagane_auth', TG_ARGV[0] || ':' || NEW.id);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER credentials_auth AFTER UPDATE ON credentials
  FOR EACH ROW WHEN ((to_jsonb(OLD) - 'last_used_at') IS DISTINCT FROM (to_jsonb(NEW) - 'last_used_at'))
  EXECUTE FUNCTION hagane_auth_changed('c');
CREATE TRIGGER credentials_auth_delete AFTER DELETE ON credentials
  FOR EACH ROW EXECUTE FUNCTION hagane_auth_changed('c');
CREATE TRIGGER principals_auth AFTER UPDATE OR DELETE ON principals
  FOR EACH ROW EXECUTE FUNCTION hagane_auth_changed('p');
CREATE TRIGGER identity_providers_auth AFTER UPDATE OF disabled_at OR DELETE ON identity_providers
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_auth_changed('*');
CREATE TRIGGER repos_auth AFTER UPDATE OR DELETE ON repos
  FOR EACH ROW EXECUTE FUNCTION hagane_auth_changed('r');
CREATE TRIGGER orgs_auth AFTER UPDATE OR DELETE ON orgs
  FOR EACH ROW EXECUTE FUNCTION hagane_auth_changed('o');

REVOKE ALL ON FUNCTION hagane_auth_changed() FROM PUBLIC;

-- valid_until: the earlier of the credential's expiry and its idle
-- deadline (null: neither), past which a cached answer must not be used.
DROP FUNCTION hagane_authenticate(bytea, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text, last_used_at timestamptz, gitdb_user text,
               frozen text, frozen_reason text, valid_until timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, ''), c.last_used_at,
         CASE WHEN p.kind = 'agent' THEN CASE WHEN h.gitdb_id IS NOT NULL THEN lower(h.login) ELSE '' END
              WHEN p.gitdb_id IS NOT NULL THEN lower(p.login) ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN 'credential' WHEN p.frozen_at IS NOT NULL THEN 'principal'
              WHEN h.frozen_at IS NOT NULL THEN 'human' ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN c.frozen_reason WHEN p.frozen_at IS NOT NULL THEN p.frozen_reason
              WHEN h.frozen_at IS NOT NULL THEN h.frozen_reason ELSE '' END,
         least(c.expires_at, coalesce(c.last_used_at, c.created_at) + c.idle_timeout)
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_authenticate(bytea, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text, last_used_at timestamptz, gitdb_user text,
               frozen text, frozen_reason text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, ''), c.last_used_at,
         CASE WHEN p.kind = 'agent' THEN CASE WHEN h.gitdb_id IS NOT NULL THEN lower(h.login) ELSE '' END
              WHEN p.gitdb_id IS NOT NULL THEN lower(p.login) ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN 'credential' WHEN p.frozen_at IS NOT NULL THEN 'principal'
              WHEN h.frozen_at IS NOT NULL THEN 'human' ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN c.frozen_reason WHEN p.frozen_at IS NOT NULL THEN p.frozen_reason
              WHEN h.frozen_at IS NOT NULL THEN h.frozen_reason ELSE '' END
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;

DROP TRIGGER orgs_auth ON orgs;
DROP TRIGGER repos_auth ON repos;
DROP TRIGGER identity_providers_auth ON identity_providers;
DROP TRIGGER principals_auth ON principals;
DROP TRIGGER credentials_auth_delete ON credentials;
DROP TRIGGER credentials_auth ON credentials;
DROP FUNCTION hagane_auth_changed();
