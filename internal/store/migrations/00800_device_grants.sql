-- +goose Up
-- Signing in from a device (RFC 8628, the OAuth device flow), for hags.
--
-- hags asks for a device code at POST /oauth/device/code. The person signs
-- in to the web page /device, types the user code it shows, and approves.
-- hags polls POST /oauth/token with the device code and gets an access
-- token, which is an ordinary personal token (credentials kind 'token')
-- that lives 8 hours, and a refresh token. A refresh token is used once:
-- it gives a new access token and a new refresh token. One presented a
-- second time ends the grant, because then someone else has a copy.
--
-- A grant is the device: it's what the person sees and revokes in their
-- settings. It lasts while it is refreshed at least every 90 days, and at
-- most 366 days from its approval, as a personal token does.

CREATE TABLE device_grants (
  id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  client_id          text NOT NULL CHECK (client_id IN ('hags')),
  device_name        text NOT NULL DEFAULT '' CHECK (length(device_name) <= 100),
  device_code_hash   bytea NOT NULL UNIQUE,
  -- The user code: 8 letters, without the hyphen it is shown with.
  user_code          text NOT NULL CHECK (user_code ~ '^[A-Z]{8}$'),
  -- What it asked for: NULL is everything the person may.
  scopes             text[],
  state              text NOT NULL DEFAULT 'pending'
                     CHECK (state IN ('pending', 'approved', 'denied', 'issued', 'revoked')),
  source_ip          text NOT NULL DEFAULT '',
  user_agent         text NOT NULL DEFAULT '' CHECK (length(user_agent) <= 512),
  created_at         timestamptz NOT NULL,
  -- When the device code expires, until it is used.
  expires_at         timestamptz NOT NULL,
  polled_at          timestamptz,
  -- Set when the person decides.
  principal_id       uuid REFERENCES principals ON DELETE CASCADE,
  enterprise_id      uuid REFERENCES enterprises ON DELETE CASCADE,
  permissions        text[],
  decided_at         timestamptz,
  -- Set when the device has its tokens.
  refresh_hash       bytea UNIQUE,
  prev_refresh_hash  bytea UNIQUE,
  refresh_expires_at timestamptz,
  refreshed_at       timestamptz,
  credential_id      uuid,
  revoked_at         timestamptz,
  revoke_reason      text NOT NULL DEFAULT '' CHECK (revoke_reason IN ('', 'person', 'reused', 'credential')),
  CHECK (state = 'pending' OR principal_id IS NOT NULL)
);
CREATE UNIQUE INDEX device_grants_pending_code ON device_grants (user_code) WHERE state = 'pending';
CREATE INDEX device_grants_principal ON device_grants (principal_id, created_at DESC) WHERE principal_id IS NOT NULL;
ALTER TABLE device_grants ENABLE ROW LEVEL SECURITY;
-- People see their own devices; everything else goes through the
-- functions below.
CREATE POLICY device_grants_own ON device_grants FOR SELECT TO hagane_app
  USING (principal_id = hagane_current_principal());
GRANT SELECT ON device_grants TO hagane_app;

-- The access tokens a grant was given. They are personal tokens, but the
-- token list leaves them out: the device stands for them.
ALTER TABLE credentials ADD COLUMN device_grant_id uuid REFERENCES device_grants ON DELETE CASCADE;
ALTER TABLE device_grants ADD CONSTRAINT device_grants_credential
  FOREIGN KEY (credential_id) REFERENCES credentials ON DELETE SET NULL;
CREATE INDEX credentials_device_grant ON credentials (device_grant_id) WHERE device_grant_id IS NOT NULL;

INSERT INTO namespaces (name, kind, owner_id) VALUES ('device', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT DO NOTHING;

-- +goose StatementBegin
-- A device asks to sign in. False when the user code is taken by another
-- pending grant: the caller picks another. Old grants go first.
CREATE FUNCTION hagane_device_start(dc_hash bytea, code text, client text, device text, scopes_ text[],
  ip text, ua text, expires timestamptz, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM device_grants WHERE state IN ('pending', 'approved', 'denied') AND expires_at < at - interval '1 day';
  DELETE FROM device_grants WHERE state = 'pending' AND user_code = code AND expires_at <= at;
  DELETE FROM device_grants WHERE state = 'revoked' AND revoked_at < at - interval '30 days';
  DELETE FROM device_grants WHERE state = 'issued' AND refresh_expires_at < at - interval '30 days';
  INSERT INTO device_grants (client_id, device_name, device_code_hash, user_code, scopes, source_ip, user_agent,
    created_at, expires_at)
  VALUES (client, left(device, 100), dc_hash, code, scopes_, ip, left(ua, 512), at, expires)
  ON CONFLICT DO NOTHING;
  RETURN FOUND;
END $$;

-- The pending grant a user code names, for the person to decide on. Only
-- a signed-in person's session may look.
CREATE FUNCTION hagane_device_pending(code text, at timestamptz)
RETURNS TABLE (id uuid, client_id text, device_name text, scopes text[], source_ip text, user_agent text,
  created_at timestamptz, expires_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT g.id, g.client_id, g.device_name, g.scopes, g.source_ip, g.user_agent, g.created_at, g.expires_at
  FROM device_grants g
  WHERE g.user_code = code AND g.state = 'pending' AND g.expires_at > at
    AND EXISTS (SELECT 1 FROM credentials c JOIN principals p ON p.id = c.principal_id
                WHERE c.id = hagane_current_credential() AND c.kind = 'session'
                  AND p.id = hagane_current_principal() AND p.kind = 'user' AND p.deleted_at IS NULL)
$$;

-- The signed-in person approves (with the permissions the device will
-- have) or denies the pending grant gid. False when there is no such
-- pending grant, or the caller isn't a person's session.
CREATE FUNCTION hagane_device_decide(gid uuid, approve boolean, perms text[], at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  eid uuid;
BEGIN
  SELECT p.enterprise_id INTO eid FROM principals p JOIN credentials c ON c.principal_id = p.id
  WHERE p.id = me AND p.kind = 'user' AND p.deleted_at IS NULL
    AND c.id = hagane_current_credential() AND c.kind = 'session';
  IF eid IS NULL THEN
    RETURN false;
  END IF;
  UPDATE device_grants SET state = CASE WHEN approve THEN 'approved' ELSE 'denied' END,
    principal_id = me, enterprise_id = eid, permissions = CASE WHEN approve THEN perms END, decided_at = at
  WHERE id = gid AND state = 'pending' AND expires_at > at;
  RETURN FOUND;
END $$;

-- The device polls with its device code. The answer is the grant's
-- state: pending, slow_down (polled again within interval_), denied,
-- expired or invalid; or issued, once, with the new access credential,
-- whose secret and the refresh token's the caller made.
CREATE FUNCTION hagane_device_poll(dc_hash bytea, access_hash bytea, rt_hash bytea, access_expires timestamptz,
  refresh_life interval, max_life interval, interval_ interval, at timestamptz)
RETURNS TABLE (state text, grant_id uuid, credential_id uuid, principal_id uuid, permissions text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  g device_grants;
  cid uuid;
  last timestamptz;
BEGIN
  SELECT * INTO g FROM device_grants d WHERE d.device_code_hash = dc_hash FOR UPDATE;
  IF NOT FOUND OR g.state IN ('issued', 'revoked') THEN
    RETURN QUERY SELECT 'invalid'::text, g.id, NULL::uuid, NULL::uuid, NULL::text[];
    RETURN;
  END IF;
  IF g.expires_at <= at THEN
    RETURN QUERY SELECT 'expired'::text, g.id, NULL::uuid, NULL::uuid, NULL::text[];
    RETURN;
  END IF;
  last := g.polled_at;
  UPDATE device_grants d SET polled_at = at WHERE d.id = g.id;
  IF g.state = 'denied' THEN
    RETURN QUERY SELECT 'denied'::text, g.id, NULL::uuid, NULL::uuid, NULL::text[];
    RETURN;
  END IF;
  IF last IS NOT NULL AND last > at - interval_ THEN
    RETURN QUERY SELECT 'slow_down'::text, g.id, NULL::uuid, NULL::uuid, NULL::text[];
    RETURN;
  END IF;
  IF g.state = 'pending' THEN
    RETURN QUERY SELECT 'pending'::text, g.id, NULL::uuid, NULL::uuid, NULL::text[];
    RETURN;
  END IF;
  -- Approved: the person must still be able to act.
  IF NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = g.principal_id AND p.deleted_at IS NULL AND p.frozen_at IS NULL) THEN
    UPDATE device_grants d SET state = 'denied' WHERE d.id = g.id;
    RETURN QUERY SELECT 'denied'::text, g.id, NULL::uuid, NULL::uuid, NULL::text[];
    RETURN;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, created_at, expires_at, name, created_by, device_grant_id)
  VALUES (g.principal_id, 'token', access_hash, g.permissions, at, access_expires, 'hags: ' || g.device_name, g.principal_id, g.id)
  RETURNING id INTO cid;
  UPDATE device_grants d SET state = 'issued', refresh_hash = rt_hash, refreshed_at = at, credential_id = cid,
    refresh_expires_at = least(at + refresh_life, g.decided_at + max_life)
  WHERE d.id = g.id;
  RETURN QUERY SELECT 'issued'::text, g.id, cid, g.principal_id, g.permissions;
END $$;

-- A device trades its refresh token for new tokens. The problem is ''
-- (with the new credential), invalid, expired, frozen, or reused: a
-- refresh token already traded, which ends the grant.
CREATE FUNCTION hagane_device_refresh(old_rt bytea, access_hash bytea, rt_hash bytea, access_expires timestamptz,
  refresh_life interval, max_life interval, at timestamptz)
RETURNS TABLE (problem text, grant_id uuid, credential_id uuid, principal_id uuid, permissions text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  g device_grants;
  cid uuid;
BEGIN
  SELECT * INTO g FROM device_grants d WHERE d.refresh_hash = old_rt AND d.state = 'issued' FOR UPDATE;
  IF NOT FOUND THEN
    SELECT * INTO g FROM device_grants d WHERE d.prev_refresh_hash = old_rt AND d.state = 'issued' FOR UPDATE;
    IF FOUND THEN
      PERFORM hagane_device_end(g.id, 'reused', at);
      RETURN QUERY SELECT 'reused'::text, g.id, NULL::uuid, g.principal_id, NULL::text[];
      RETURN;
    END IF;
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text[];
    RETURN;
  END IF;
  IF g.refresh_expires_at <= at THEN
    RETURN QUERY SELECT 'expired'::text, g.id, NULL::uuid, g.principal_id, NULL::text[];
    RETURN;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = g.principal_id AND p.deleted_at IS NULL AND p.frozen_at IS NULL) THEN
    RETURN QUERY SELECT 'invalid'::text, g.id, NULL::uuid, g.principal_id, NULL::text[];
    RETURN;
  END IF;
  IF EXISTS (SELECT 1 FROM credentials c WHERE c.id = g.credential_id AND c.frozen_at IS NOT NULL) THEN
    RETURN QUERY SELECT 'frozen'::text, g.id, NULL::uuid, g.principal_id, NULL::text[];
    RETURN;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, created_at, expires_at, name, created_by, device_grant_id)
  VALUES (g.principal_id, 'token', access_hash, g.permissions, at, access_expires, 'hags: ' || g.device_name, g.principal_id, g.id)
  RETURNING id INTO cid;
  -- Orgs' approvals of the device's token carry over to its next one.
  UPDATE token_approvals SET credential_id = cid WHERE token_approvals.credential_id = g.credential_id;
  -- The token it replaces stops a minute from now, for requests in flight.
  UPDATE credentials c SET expires_at = least(c.expires_at, at + interval '1 minute')
  WHERE c.id = g.credential_id AND c.revoked_at IS NULL;
  UPDATE device_grants d SET prev_refresh_hash = g.refresh_hash, refresh_hash = rt_hash, refreshed_at = at,
    credential_id = cid, refresh_expires_at = least(at + refresh_life, g.decided_at + max_life)
  WHERE d.id = g.id;
  RETURN QUERY SELECT ''::text, g.id, cid, g.principal_id, g.permissions;
END $$;

-- Ends grant gid and revokes its tokens.
CREATE FUNCTION hagane_device_end(gid uuid, reason text, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE device_grants SET state = 'revoked', revoked_at = at, revoke_reason = reason,
    refresh_hash = NULL, prev_refresh_hash = NULL
  WHERE id = gid AND state <> 'revoked';
  UPDATE credentials SET revoked_at = at WHERE device_grant_id = gid AND revoked_at IS NULL;
END $$;

-- The caller revokes one of their own devices.
CREATE FUNCTION hagane_device_revoke(gid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM device_grants g JOIN principals p ON p.id = g.principal_id
                 WHERE g.id = gid AND g.state = 'issued' AND p.id = hagane_current_principal() AND p.kind = 'user') THEN
    RETURN false;
  END IF;
  PERFORM hagane_device_end(gid, 'person', at);
  RETURN true;
END $$;

-- Revoking a device's token any other way (freezing out a person, a
-- finding's revoke-all, offboarding) ends the device too, so its refresh
-- token can't mint another.
CREATE FUNCTION hagane_device_credential_revoked() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_device_end(NEW.device_grant_id, 'credential', NEW.revoked_at);
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER credentials_device_revoked AFTER UPDATE OF revoked_at ON credentials
  FOR EACH ROW WHEN (NEW.device_grant_id IS NOT NULL AND OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL)
  EXECUTE FUNCTION hagane_device_credential_revoked();

REVOKE ALL ON FUNCTION hagane_device_start(bytea, text, text, text, text[], text, text, timestamptz, timestamptz),
  hagane_device_pending(text, timestamptz), hagane_device_decide(uuid, boolean, text[], timestamptz),
  hagane_device_poll(bytea, bytea, bytea, timestamptz, interval, interval, interval, timestamptz),
  hagane_device_refresh(bytea, bytea, bytea, timestamptz, interval, interval, timestamptz),
  hagane_device_end(uuid, text, timestamptz), hagane_device_revoke(uuid, timestamptz),
  hagane_device_credential_revoked() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_device_start(bytea, text, text, text, text[], text, text, timestamptz, timestamptz),
  hagane_device_pending(text, timestamptz), hagane_device_decide(uuid, boolean, text[], timestamptz),
  hagane_device_poll(bytea, bytea, bytea, timestamptz, interval, interval, interval, timestamptz),
  hagane_device_refresh(bytea, bytea, bytea, timestamptz, interval, interval, timestamptz),
  hagane_device_revoke(uuid, timestamptz) TO hagane_app;

-- A restore re-revokes the devices people revoked after its cut, as it
-- does their tokens (00211).
ALTER FUNCTION hagane_restore_replay(jsonb, timestamptz) RENAME TO hagane_restore_replay_00520;
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_replay(rec jsonb, at timestamptz) RETURNS TABLE (outcome text, gitdb_action text, gitdb_ref text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  d    jsonb := coalesce(rec->'detail', '{}');
  out_ text := 'unchanged';
BEGIN
  PERFORM hagane_worker_only();
  IF rec->>'event' IS DISTINCT FROM 'user.device.revoked' OR NOT d ? 'device_id' THEN
    RETURN QUERY SELECT * FROM hagane_restore_replay_00520(rec, at);
    RETURN;
  END IF;
  IF EXISTS (SELECT 1 FROM device_grants WHERE id = (d->>'device_id')::uuid AND state <> 'revoked') THEN
    PERFORM hagane_device_end((d->>'device_id')::uuid, 'person', at);
    out_ := 'applied';
  END IF;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES ((rec->>'enterprise_id')::uuid, at, 'system.restore.replayed', 'restore', 'restore', 'system', coalesce(rec->>'resource', ''),
    jsonb_build_object('replays', jsonb_build_object('seq', (rec->>'seq')::bigint, 'event', rec->>'event', 'hash', rec->>'hash'),
                       'outcome', out_));
  RETURN QUERY SELECT out_, ''::text, ''::text;
EXCEPTION WHEN invalid_text_representation THEN
  RETURN QUERY SELECT 'cannot: ' || SQLERRM, ''::text, ''::text;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_restore_replay(jsonb, timestamptz), hagane_restore_replay_00520(jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_restore_replay(jsonb, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_restore_replay(jsonb, timestamptz);
ALTER FUNCTION hagane_restore_replay_00520(jsonb, timestamptz) RENAME TO hagane_restore_replay;
GRANT EXECUTE ON FUNCTION hagane_restore_replay(jsonb, timestamptz) TO hagane_app;
DROP TRIGGER credentials_device_revoked ON credentials;
DROP FUNCTION hagane_device_credential_revoked();
DROP FUNCTION hagane_device_revoke(uuid, timestamptz);
DROP FUNCTION hagane_device_end(uuid, text, timestamptz);
DROP FUNCTION hagane_device_refresh(bytea, bytea, bytea, timestamptz, interval, interval, timestamptz);
DROP FUNCTION hagane_device_poll(bytea, bytea, bytea, timestamptz, interval, interval, interval, timestamptz);
DROP FUNCTION hagane_device_decide(uuid, boolean, text[], timestamptz);
DROP FUNCTION hagane_device_pending(text, timestamptz);
DROP FUNCTION hagane_device_start(bytea, text, text, text, text[], text, text, timestamptz, timestamptz);
DELETE FROM namespaces WHERE name = 'device' AND kind = 'reserved';
ALTER TABLE device_grants DROP CONSTRAINT device_grants_credential;
ALTER TABLE credentials DROP COLUMN device_grant_id;
DROP TABLE device_grants;
