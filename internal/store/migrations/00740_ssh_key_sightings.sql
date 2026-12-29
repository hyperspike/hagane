-- +goose Up
-- SSH keys are sighted (docs/design/security-signals.md §3.1): gitdb's git
-- access stream names the credential a fetch or push authenticated with,
-- and for an SSH key that is the key's gitdb_id (00108). The stream's
-- consumer writes credential.use for it, as authenticate does for tokens
-- and sessions, so the key gets sightings, a sparkline and the rules that
-- read credential.use (new-network, dormant-credential, impossible-travel).
--
-- last_used_at is when the stream last saw the key used. It says whether
-- a use wakes a dormant key, and the security pages show it. It lags the
-- use by as much as the stream does.
--
-- sighted_since is when the forge began sighting a key added before this
-- migration. A first_seen rule's learning period runs from it, not from
-- the key's adding: every such key's first place would otherwise look new.
ALTER TABLE user_ssh_keys ADD COLUMN last_used_at timestamptz, ADD COLUMN sighted_since timestamptz;
UPDATE user_ssh_keys SET sighted_since = now();

-- +goose StatementBegin
-- The live user SSH key that gitdb knows as credential cred, with its
-- owner and when it was last used before at; and the use at at recorded.
-- No row for a deploy key, or a key since removed.
CREATE FUNCTION hagane_signal_ssh_key(cred bigint, at_ timestamptz)
RETURNS TABLE (id uuid, principal_id uuid, enterprise_id uuid, kind text, on_behalf_of uuid, created_at timestamptz,
               last_used_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH k AS (SELECT x.id, x.principal_id, x.created_at, x.last_used_at FROM user_ssh_keys x
             WHERE x.gitdb_id = cred AND x.deleted_at IS NULL),
  u AS (UPDATE user_ssh_keys x SET last_used_at = at_ FROM k
        WHERE x.id = k.id AND (x.last_used_at IS NULL OR x.last_used_at < at_) RETURNING x.id)
  SELECT k.id, p.id, p.enterprise_id, p.kind, p.on_behalf_of, k.created_at, k.last_used_at
  FROM k JOIN principals p ON p.id = k.principal_id AND p.deleted_at IS NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- hagane_security_credential (00159), knowing SSH keys too: a first_seen
-- rule's learning period runs from a key's adding, or from when sighting
-- began for an older key.
CREATE OR REPLACE FUNCTION hagane_security_credential(cid uuid,
  OUT known boolean, OUT kind text, OUT job boolean, OUT created_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  SELECT true, c.kind, c.task_id IS NOT NULL, c.created_at INTO known, kind, job, created_at FROM credentials c WHERE c.id = cid;
  IF known IS NULL THEN
    SELECT true, 'ssh_key', false, greatest(k.created_at, k.sighted_since) INTO known, kind, job, created_at
    FROM user_ssh_keys k WHERE k.id = cid;
  END IF;
  known := coalesce(known, false);
  kind := coalesce(kind, '');
  job := coalesce(job, false);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- hagane_member_credentials (00159), with an SSH key's last use.
CREATE OR REPLACE FUNCTION hagane_member_credentials(oid uuid, login_ text)
RETURNS TABLE (found boolean, id uuid, kind text, name text, created_at timestamptz, last_used_at timestamptz,
               expires_at timestamptz, frozen_at timestamptz, frozen_reason text, org_frozen boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pid uuid;
BEGIN
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.read' ELSE 'org.security.read' END) THEN
    RETURN QUERY SELECT false, NULL::uuid, ''::text, ''::text, NULL::timestamptz, NULL::timestamptz, NULL::timestamptz,
      NULL::timestamptz, ''::text, false;
    RETURN;
  END IF;
  SELECT p.id INTO pid FROM principals p WHERE lower(p.login) = lower(login_) AND p.enterprise_id = hagane_current_enterprise()
    AND p.deleted_at IS NULL AND (oid IS NULL OR EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = oid AND m.principal_id = p.id));
  IF pid IS NULL THEN
    RETURN QUERY SELECT false, NULL::uuid, ''::text, ''::text, NULL::timestamptz, NULL::timestamptz, NULL::timestamptz,
      NULL::timestamptz, ''::text, false;
    RETURN;
  END IF;
  RETURN QUERY SELECT x.* FROM (
  -- The member themselves first, as kind 'member'.
  SELECT true, p.id, 'member'::text, p.login, p.created_at, NULL::timestamptz, NULL::timestamptz, p.frozen_at, p.frozen_reason,
    oid IS NOT NULL AND hagane_org_frozen(pid, NULL, oid)
  FROM principals p WHERE p.id = pid
  UNION ALL
  SELECT true, c.id, c.kind, coalesce(c.name, ''), c.created_at, c.last_used_at, c.expires_at, c.frozen_at, c.frozen_reason,
    EXISTS (SELECT 1 FROM org_freezes f WHERE f.org_id = oid AND f.credential_id = c.id)
  FROM credentials c
  WHERE c.principal_id = pid AND c.revoked_at IS NULL AND c.kind IN ('session', 'token') AND c.task_id IS NULL
    AND (c.expires_at IS NULL OR c.expires_at > now())
    AND (oid IS NULL OR c.repo_ids IS NULL OR EXISTS (SELECT 1 FROM repos r WHERE r.id = ANY(c.repo_ids) AND r.org_id = oid))
  UNION ALL
  SELECT true, k.id, 'ssh_key'::text, k.title, k.created_at, k.last_used_at, NULL::timestamptz, k.frozen_at, k.frozen_reason, false
  FROM user_ssh_keys k WHERE k.principal_id = pid AND k.deleted_at IS NULL
  ) AS x (f, i, k, n, ca, lu, ea, fa, fr, ofz)
  ORDER BY x.k = 'member' DESC, x.ca DESC;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_signal_ssh_key(bigint, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_signal_ssh_key(bigint, timestamptz) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_member_credentials(oid uuid, login_ text)
RETURNS TABLE (found boolean, id uuid, kind text, name text, created_at timestamptz, last_used_at timestamptz,
               expires_at timestamptz, frozen_at timestamptz, frozen_reason text, org_frozen boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pid uuid;
BEGIN
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.read' ELSE 'org.security.read' END) THEN
    RETURN QUERY SELECT false, NULL::uuid, ''::text, ''::text, NULL::timestamptz, NULL::timestamptz, NULL::timestamptz,
      NULL::timestamptz, ''::text, false;
    RETURN;
  END IF;
  SELECT p.id INTO pid FROM principals p WHERE lower(p.login) = lower(login_) AND p.enterprise_id = hagane_current_enterprise()
    AND p.deleted_at IS NULL AND (oid IS NULL OR EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = oid AND m.principal_id = p.id));
  IF pid IS NULL THEN
    RETURN QUERY SELECT false, NULL::uuid, ''::text, ''::text, NULL::timestamptz, NULL::timestamptz, NULL::timestamptz,
      NULL::timestamptz, ''::text, false;
    RETURN;
  END IF;
  RETURN QUERY SELECT x.* FROM (
  SELECT true, p.id, 'member'::text, p.login, p.created_at, NULL::timestamptz, NULL::timestamptz, p.frozen_at, p.frozen_reason,
    oid IS NOT NULL AND hagane_org_frozen(pid, NULL, oid)
  FROM principals p WHERE p.id = pid
  UNION ALL
  SELECT true, c.id, c.kind, coalesce(c.name, ''), c.created_at, c.last_used_at, c.expires_at, c.frozen_at, c.frozen_reason,
    EXISTS (SELECT 1 FROM org_freezes f WHERE f.org_id = oid AND f.credential_id = c.id)
  FROM credentials c
  WHERE c.principal_id = pid AND c.revoked_at IS NULL AND c.kind IN ('session', 'token') AND c.task_id IS NULL
    AND (c.expires_at IS NULL OR c.expires_at > now())
    AND (oid IS NULL OR c.repo_ids IS NULL OR EXISTS (SELECT 1 FROM repos r WHERE r.id = ANY(c.repo_ids) AND r.org_id = oid))
  UNION ALL
  SELECT true, k.id, 'ssh_key'::text, k.title, k.created_at, NULL::timestamptz, NULL::timestamptz, k.frozen_at, k.frozen_reason, false
  FROM user_ssh_keys k WHERE k.principal_id = pid AND k.deleted_at IS NULL
  ) AS x (f, i, k, n, ca, lu, ea, fa, fr, ofz)
  ORDER BY x.k = 'member' DESC, x.ca DESC;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_security_credential(cid uuid,
  OUT known boolean, OUT kind text, OUT job boolean, OUT created_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  SELECT true, c.kind, c.task_id IS NOT NULL, c.created_at INTO known, kind, job, created_at FROM credentials c WHERE c.id = cid;
  known := coalesce(known, false);
  kind := coalesce(kind, '');
  job := coalesce(job, false);
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_signal_ssh_key(bigint, timestamptz);
ALTER TABLE user_ssh_keys DROP COLUMN sighted_since, DROP COLUMN last_used_at;
