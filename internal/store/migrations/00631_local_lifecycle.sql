-- +goose Up
-- Local accounts, LA5: lifecycle (docs/design/local-accounts.md §7).
-- Nothing outside Hagane deprovisions a local account, so its owners do:
--
--   - the People list: each local account with its status, owner flag,
--     last sign-in, last use and passkeys, and the open invitations
--     (hagane_local_accounts, hagane_local_invitations);
--   - disabling one (principals.disabled_at) ends every session and token
--     it and its agents have, refuses its sign-in, and makes
--     hagane_authenticate refuse anything it might still hold; enabling it
--     lets it sign in again (what was ended stays ended). Unlike a
--     deactivation (deleted_at) it isn't purged, and keeps its seat;
--   - deleting one deactivates it as SCIM does a person (deleted_at, so
--     the existing retention purges it), removes its passkeys and open
--     invitations, and unlinks it from the local provider, so it is no
--     longer a local account and can't be reset;
--   - revoking an open invitation;
--   - a security notice (local_inactive) to the enterprise's owners for
--     each local account unused for 90 days, once for each stretch unused.
--
-- A restore replays disabling, deleting and revoking (hagane_restore_replay).

ALTER TABLE principals ADD COLUMN disabled_at timestamptz;

-- Last use, per person, for the People list and the inactivity sweep.
CREATE INDEX credentials_principal ON credentials (principal_id);

-- The inactivity notice's event, beside LA1's, LA2's and LA3's.
ALTER TABLE security_notices DROP CONSTRAINT security_notices_passkey_event_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_passkey_event_check
  CHECK (passkey_event IN ('', 'registered', 'removed', 'reset', 'approval', 'local_reset', 'local_reset_owner',
                           'local_recovery_used', 'local_recovery_used_owner', 'local_failures',
                           'local_break_glass', 'local_idp_added', 'local_inactive'));

-- 00366's, refusing a disabled person's credentials and their agents'.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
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
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL AND p.disabled_at IS NULL
  JOIN enterprises e ON e.id = p.enterprise_id
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
    AND (h.id IS NULL OR h.disabled_at IS NULL)
$$;
-- +goose StatementEnd

-- 00630's (LA3's, which says break_glass), and disabled while the person
-- is. hagane_local_password_account (00629) reads it too, so a disabled
-- account's password sign-in is refused as its passkey's is.
ALTER FUNCTION hagane_local_account(uuid, uuid) RENAME TO hagane_local_account_00630;
-- +goose StatementBegin
CREATE FUNCTION hagane_local_account(provider uuid, principal uuid,
  OUT outcome text, OUT login text, OUT display_name text, OUT email text, OUT break_glass boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  SELECT a.outcome, a.login, a.display_name, a.email, a.break_glass INTO outcome, login, display_name, email, break_glass
  FROM hagane_local_account_00630(provider, principal) a;
  IF outcome = 'ok' AND EXISTS (SELECT 1 FROM principals p WHERE p.id = principal AND p.disabled_at IS NOT NULL) THEN
    outcome := 'disabled';
    break_glass := false;
  END IF;
END $$;

-- When a person was last seen: the latest use (or making) of any of
-- their credentials, or when the account was made.
CREATE FUNCTION hagane_local_last_used(pid uuid, since timestamptz) RETURNS timestamptz
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT greatest(since, (SELECT max(greatest(c.created_at, c.last_used_at)) FROM credentials c WHERE c.principal_id = pid))
$$;

-- Whether p is an owner who can act: an enterprise owner, not deleted or
-- disabled.
CREATE FUNCTION hagane_local_active_owner(p uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM principals o WHERE o.id = p AND o.kind = 'user' AND o.deleted_at IS NULL
                 AND o.disabled_at IS NULL) AND hagane_local_owner(p)
$$;

-- The enterprise's local accounts, for its owners (enterprise.idps.read):
-- deleted ones aren't local accounts any more. inactive: unused for idle,
-- and not disabled.
CREATE FUNCTION hagane_local_accounts(eid uuid, at timestamptz, idle interval)
RETURNS TABLE (principal_id uuid, login text, display_name text, email text, owner boolean, disabled_at timestamptz,
               created_at timestamptz, last_sign_in_at timestamptz, last_used_at timestamptz, passkeys int, inactive boolean,
               password boolean, totp boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.read') THEN
    RAISE EXCEPTION 'enterprise.idps.read' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY
  SELECT a.id, a.login, a.display_name, a.email, a.owner, a.disabled_at, a.created_at, a.signed_in, a.used, a.passkeys,
    a.disabled_at IS NULL AND a.used < at - idle, a.password, a.totp
  FROM (
    SELECT p.id, p.login, p.display_name, coalesce(hagane_email_address(p.id, NULL), '') AS email,
      hagane_local_owner(p.id) AS owner, p.disabled_at, x.created_at,
      (SELECT max(c.created_at) FROM credentials c WHERE c.principal_id = p.id AND c.kind = 'session' AND c.provider_id = ip.id) AS signed_in,
      hagane_local_last_used(p.id, x.created_at) AS used,
      (SELECT count(*)::int FROM passkeys k WHERE k.principal_id = p.id) AS passkeys,
      EXISTS (SELECT 1 FROM local_passwords lp WHERE lp.principal_id = p.id) AS password,
      EXISTS (SELECT 1 FROM local_totp t WHERE t.principal_id = p.id) AS totp
    FROM identity_providers ip
    JOIN external_identities x ON x.provider_id = ip.id
    JOIN principals p ON p.id = x.principal_id AND x.subject = p.id::text AND p.kind = 'user' AND p.deleted_at IS NULL
    WHERE ip.enterprise_id = eid AND ip.kind = 'local'
  ) a
  ORDER BY lower(a.login);
END $$;

-- Its open invitations (neither used nor replaced), expired ones too.
CREATE FUNCTION hagane_local_invitations(eid uuid)
RETURNS TABLE (id uuid, login text, display_name text, email text, owner boolean, reset boolean,
               created_at timestamptz, expires_at timestamptz, created_by text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.read') THEN
    RAISE EXCEPTION 'enterprise.idps.read' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY
  SELECT i.id, i.login, i.display_name, i.email, i.owner, i.reset, i.created_at, i.expires_at,
    coalesce(b.login, CASE WHEN i.created_by IS NULL THEN 'hagane' ELSE '' END)
  FROM local_invitations i LEFT JOIN principals b ON b.id = i.created_by
  WHERE i.enterprise_id = eid AND i.used_at IS NULL AND i.revoked_at IS NULL
  ORDER BY i.created_at DESC, i.id;
END $$;

-- Disables local account pid: it signs in no more, and every session and
-- token it and its agents hold ends, as do its open invitations. false
-- when it was disabled already.
CREATE FUNCTION hagane_local_disable_apply(pid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE principals SET disabled_at = at WHERE id = pid AND disabled_at IS NULL;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  UPDATE credentials SET revoked_at = at
  WHERE revoked_at IS NULL AND principal_id IN (SELECT id FROM principals WHERE id = pid OR on_behalf_of = pid);
  UPDATE local_invitations SET revoked_at = at WHERE principal_id = pid AND used_at IS NULL AND revoked_at IS NULL;
  RETURN true;
END $$;

-- Deletes local account pid: deactivated as SCIM does a person (its
-- agents and credentials with it, and purged after the enterprise's
-- retention), its passkeys, password, TOTP, recovery codes and open
-- invitations gone, and no longer
-- linked to the local provider. false when it wasn't a local account.
CREATE FUNCTION hagane_local_delete_apply(pid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM external_identities x USING identity_providers ip
  WHERE ip.id = x.provider_id AND ip.kind = 'local' AND x.principal_id = pid;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  PERFORM hagane_scim_set_active(pid, false, at);
  DELETE FROM passkeys WHERE principal_id = pid;
  DELETE FROM local_passwords WHERE principal_id = pid;
  DELETE FROM local_totp WHERE principal_id = pid;
  DELETE FROM local_recovery_codes WHERE principal_id = pid;
  DELETE FROM local_sign_in_failures WHERE principal_id = pid;
  UPDATE local_invitations SET revoked_at = at WHERE principal_id = pid AND used_at IS NULL AND revoked_at IS NULL;
  RETURN true;
END $$;

-- An owner's change to the local account p_login of eid: disable, enable
-- or delete. outcome: done (changed says whether anything did);
-- forbidden; unknown (no such local account); yourself (not your own);
-- last_owner (it is the enterprise's last owner who can act).
CREATE FUNCTION hagane_local_change(eid uuid, p_login text, action text, at timestamptz,
  OUT outcome text, OUT principal_id uuid, OUT login text, OUT is_owner boolean, OUT changed boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  p principals;
BEGIN
  changed := false;
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    outcome := 'forbidden';
    RETURN;
  END IF;
  SELECT pr.* INTO p FROM identity_providers ip
  JOIN external_identities x ON x.provider_id = ip.id
  JOIN principals pr ON pr.id = x.principal_id AND x.subject = pr.id::text
  WHERE ip.enterprise_id = eid AND ip.kind = 'local' AND pr.kind = 'user' AND pr.deleted_at IS NULL
    AND lower(pr.login) = lower(p_login)
  FOR UPDATE OF pr;
  IF p.id IS NULL THEN
    outcome := 'unknown';
    RETURN;
  END IF;
  principal_id := p.id;
  login := p.login;
  is_owner := hagane_local_owner(p.id);
  IF action IN ('disable', 'delete') THEN
    IF p.id = hagane_current_principal() THEN
      outcome := 'yourself';
      RETURN;
    END IF;
    IF is_owner AND p.disabled_at IS NULL AND NOT EXISTS (
        SELECT 1 FROM principals o WHERE o.enterprise_id = eid AND o.id <> p.id AND hagane_local_active_owner(o.id)) THEN
      outcome := 'last_owner';
      RETURN;
    END IF;
  END IF;
  IF action = 'disable' THEN
    changed := hagane_local_disable_apply(p.id, at);
  ELSIF action = 'enable' THEN
    UPDATE principals SET disabled_at = NULL WHERE id = p.id AND disabled_at IS NOT NULL;
    changed := FOUND;
  ELSIF action = 'delete' THEN
    changed := hagane_local_delete_apply(p.id, at);
  ELSE
    RAISE EXCEPTION 'unknown action %', action;
  END IF;
  outcome := 'done';
END $$;

-- Revokes the open invitation inv of eid. outcome: revoked; forbidden;
-- not_found (none, another enterprise's, or used or replaced already).
CREATE FUNCTION hagane_local_revoke_invitation(eid uuid, inv uuid, at timestamptz,
  OUT outcome text, OUT principal_id uuid, OUT login text, OUT is_reset boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    outcome := 'forbidden';
    RETURN;
  END IF;
  UPDATE local_invitations i SET revoked_at = at
  WHERE i.id = inv AND i.enterprise_id = eid AND i.used_at IS NULL AND i.revoked_at IS NULL
  RETURNING i.principal_id, i.login, i.reset INTO principal_id, login, is_reset;
  outcome := CASE WHEN FOUND THEN 'revoked' ELSE 'not_found' END;
END $$;

-- The worker's: tells each enterprise's owners of each of its local
-- accounts unused for idle (a security notice, local_inactive, naming
-- it), once for each stretch unused: not again until it has been used
-- since the last one. Not while local accounts are off, nor of a
-- disabled account. Answers how many notices it made.
CREATE FUNCTION hagane_local_inactive_notices(at timestamptz, idle interval) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  n int;
BEGIN
  PERFORM hagane_worker_only();
  WITH idle_ AS (
    SELECT p.id, p.login, p.enterprise_id, hagane_local_last_used(p.id, x.created_at) AS used
    FROM identity_providers ip
    JOIN enterprises e ON e.id = ip.enterprise_id AND e.local_accounts <> 'off'
    JOIN external_identities x ON x.provider_id = ip.id
    JOIN principals p ON p.id = x.principal_id AND x.subject = p.id::text AND p.kind = 'user'
      AND p.deleted_at IS NULL AND p.disabled_at IS NULL
    WHERE ip.kind = 'local'
  ), due AS (
    SELECT o.id AS owner_id, a.login
    FROM idle_ a JOIN principals o ON o.enterprise_id = a.enterprise_id AND o.id <> a.id AND hagane_local_active_owner(o.id)
    WHERE a.used < at - idle
      AND NOT EXISTS (SELECT 1 FROM security_notices s WHERE s.principal_id = o.id AND s.reason = 'passkey'
                      AND s.passkey_event = 'local_inactive' AND lower(s.subject_login) = lower(a.login) AND s.at > a.used)
  ), made AS (
    INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, subject_login, at, email)
    SELECT owner_id, 'passkey', 'local_inactive', 'hagane', login, at, 'due' FROM due
    RETURNING 1
  )
  SELECT count(*) INTO n FROM made;
  RETURN n;
END $$;

-- The worker's: the enterprise of the person a security notice is for, by
-- its slug, for the notice's link.
CREATE FUNCTION hagane_security_notice_enterprise(notice uuid) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT e.slug FROM security_notices n JOIN principals p ON p.id = n.principal_id
          JOIN enterprises e ON e.id = p.enterprise_id WHERE n.id = notice);
END $$;
-- +goose StatementEnd

-- A restore re-applies disabling and deleting local accounts, and revoking
-- invitations, made after its cut (00211).
ALTER FUNCTION hagane_restore_replay(jsonb, timestamptz) RENAME TO hagane_restore_replay_00622;
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_replay(rec jsonb, at timestamptz) RETURNS TABLE (outcome text, gitdb_action text, gitdb_ref text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ev   text := rec->>'event';
  res  text := coalesce(rec->>'resource', '');
  kind text := split_part(res, ':', 1);
  rid  text := substr(res, length(split_part(res, ':', 1)) + 2);
  done boolean := false;
  out_ text;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT ((ev IN ('localaccount.disabled', 'localaccount.deleted') AND kind = 'principal')
          OR (ev = 'localaccount.invitation.revoked' AND kind = 'local_invitation')) THEN
    RETURN QUERY SELECT * FROM hagane_restore_replay_00622(rec, at);
    RETURN;
  END IF;
  IF ev = 'localaccount.disabled' THEN
    done := hagane_local_disable_apply(rid::uuid, at);
  ELSIF ev = 'localaccount.deleted' THEN
    done := hagane_local_delete_apply(rid::uuid, at);
  ELSE
    UPDATE local_invitations SET revoked_at = at WHERE id = rid::uuid AND used_at IS NULL AND revoked_at IS NULL;
    done := FOUND;
  END IF;
  out_ := CASE WHEN done THEN 'applied' ELSE 'unchanged' END;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES ((rec->>'enterprise_id')::uuid, at, 'system.restore.replayed', 'restore', 'restore', 'system', res,
    jsonb_build_object('replays', jsonb_build_object('seq', (rec->>'seq')::bigint, 'event', ev, 'hash', rec->>'hash'),
                       'outcome', out_));
  RETURN QUERY SELECT out_, ''::text, ''::text;
EXCEPTION WHEN invalid_text_representation THEN
  RETURN QUERY SELECT 'cannot: ' || SQLERRM, ''::text, ''::text;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_local_account_00630(uuid, uuid) FROM PUBLIC, hagane_app;
REVOKE ALL ON FUNCTION hagane_local_account(uuid, uuid), hagane_local_last_used(uuid, timestamptz),
  hagane_local_active_owner(uuid), hagane_local_accounts(uuid, timestamptz, interval), hagane_local_invitations(uuid),
  hagane_local_disable_apply(uuid, timestamptz), hagane_local_delete_apply(uuid, timestamptz),
  hagane_local_change(uuid, text, text, timestamptz), hagane_local_revoke_invitation(uuid, uuid, timestamptz),
  hagane_local_inactive_notices(timestamptz, interval), hagane_security_notice_enterprise(uuid),
  hagane_restore_replay(jsonb, timestamptz), hagane_restore_replay_00622(jsonb, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_restore_replay_00622(jsonb, timestamptz) FROM hagane_app;
GRANT EXECUTE ON FUNCTION hagane_local_account(uuid, uuid), hagane_local_accounts(uuid, timestamptz, interval),
  hagane_local_invitations(uuid), hagane_local_change(uuid, text, text, timestamptz),
  hagane_local_revoke_invitation(uuid, uuid, timestamptz), hagane_local_inactive_notices(timestamptz, interval),
  hagane_security_notice_enterprise(uuid), hagane_restore_replay(jsonb, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_restore_replay(jsonb, timestamptz);
ALTER FUNCTION hagane_restore_replay_00622(jsonb, timestamptz) RENAME TO hagane_restore_replay;
GRANT EXECUTE ON FUNCTION hagane_restore_replay(jsonb, timestamptz) TO hagane_app;
DROP FUNCTION hagane_security_notice_enterprise(uuid);
DROP FUNCTION hagane_local_inactive_notices(timestamptz, interval);
DROP FUNCTION hagane_local_revoke_invitation(uuid, uuid, timestamptz);
DROP FUNCTION hagane_local_change(uuid, text, text, timestamptz);
DROP FUNCTION hagane_local_delete_apply(uuid, timestamptz);
DROP FUNCTION hagane_local_disable_apply(uuid, timestamptz);
DROP FUNCTION hagane_local_invitations(uuid);
DROP FUNCTION hagane_local_accounts(uuid, timestamptz, interval);
DROP FUNCTION hagane_local_active_owner(uuid);
DROP FUNCTION hagane_local_last_used(uuid, timestamptz);
DROP FUNCTION hagane_local_account(uuid, uuid);
ALTER FUNCTION hagane_local_account_00630(uuid, uuid) RENAME TO hagane_local_account;
GRANT EXECUTE ON FUNCTION hagane_local_account(uuid, uuid) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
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
DELETE FROM security_notices WHERE passkey_event = 'local_inactive';
ALTER TABLE security_notices DROP CONSTRAINT security_notices_passkey_event_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_passkey_event_check
  CHECK (passkey_event IN ('', 'registered', 'removed', 'reset', 'approval', 'local_reset', 'local_reset_owner',
                           'local_recovery_used', 'local_recovery_used_owner', 'local_failures',
                           'local_break_glass', 'local_idp_added'));
DROP INDEX credentials_principal;
ALTER TABLE principals DROP COLUMN disabled_at;