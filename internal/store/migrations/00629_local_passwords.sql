-- +goose Up
-- Local accounts, LA2 (docs/design/local-accounts.md §2, §6): a password
-- with TOTP, recovery codes, the enterprise's local_credentials, and the
-- count of failed sign-ins that limits guessing.
--
-- A local account signs in with a passkey (LA1), or with a password and a
-- TOTP code together; neither alone signs in, and neither works for Git
-- or the API, which take tokens. The password is kept as its argon2id
-- hash, in the PHC string format (its parameters with it), with the last
-- 5 so that none comes back. The TOTP secret is sealed (secrets.Seal,
-- under hagane:local_totp.secret:<principal>), with the last step used, so
-- that a code works once. Recovery codes, 10, stand in for a TOTP code
-- once each; they are random, so kept as SHA-256. Owners never have a
-- password (§2): enrolling, adding one and signing in with one are
-- refused them, and an account made an owner loses its password, or
-- isn't made one while it has no passkey.
--
-- Hashes and secrets are read and written only through the functions
-- below: hagane_app has no grant on the tables.

-- passkey_or_password lets local accounts that aren't owners choose;
-- passkey is passkeys only: the password form isn't offered, and
-- passwords stop working at the next sign-in.
ALTER TABLE enterprises ADD COLUMN local_credentials text NOT NULL DEFAULT 'passkey_or_password'
  CHECK (local_credentials IN ('passkey_or_password', 'passkey'));

CREATE TABLE local_passwords (
  principal_id uuid PRIMARY KEY REFERENCES principals ON DELETE CASCADE,
  hash         text NOT NULL CHECK (hash LIKE '$argon2id$%'),
  -- The last 5 passwords' hashes, newest (the current one's) first.
  history      text[] NOT NULL DEFAULT '{}' CHECK (cardinality(history) <= 5),
  changed_at   timestamptz NOT NULL
);
ALTER TABLE local_passwords ENABLE ROW LEVEL SECURITY;

CREATE TABLE local_totp (
  principal_id  uuid PRIMARY KEY REFERENCES principals ON DELETE CASCADE,
  -- Sealed; NULL until a first secret is confirmed.
  secret        text,
  -- The last step a code was taken for: a code for it, or before, isn't.
  last_step     bigint NOT NULL DEFAULT 0,
  -- A new secret being set up, sealed, until it's confirmed with a code.
  pending       text,
  pending_until timestamptz,
  created_at    timestamptz NOT NULL
);
ALTER TABLE local_totp ENABLE ROW LEVEL SECURITY;

CREATE TABLE local_recovery_codes (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  principal_id uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  code_hash    bytea NOT NULL,
  created_at   timestamptz NOT NULL,
  used_at      timestamptz,
  UNIQUE (principal_id, code_hash)
);
ALTER TABLE local_recovery_codes ENABLE ROW LEVEL SECURITY;

-- Failed password sign-ins since the last that worked: after 5, the next
-- waits until `until`, 1 minute doubling to 1 hour. Never a lockout for
-- good: that would let anyone lock an account out.
CREATE TABLE local_sign_in_failures (
  principal_id uuid PRIMARY KEY REFERENCES principals ON DELETE CASCADE,
  failures     int NOT NULL CHECK (failures > 0),
  until        timestamptz,
  last_at      timestamptz NOT NULL
);
ALTER TABLE local_sign_in_failures ENABLE ROW LEVEL SECURITY;

-- A recovery code used is told to the person and their owners; ten failed
-- sign-ins in a row, to the person.
ALTER TABLE security_notices DROP CONSTRAINT security_notices_passkey_event_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_passkey_event_check
  CHECK (passkey_event IN ('', 'registered', 'removed', 'reset', 'approval', 'local_reset', 'local_reset_owner',
                           'local_recovery_used', 'local_recovery_used_owner', 'local_failures'));

-- +goose StatementBegin
-- Uses an invitation: as 00628's hagane_local_enrol, without keeping the
-- credential, which is the caller's. With p_password the account will sign
-- in with a password, which an owner, or an enterprise that takes passkeys
-- only, refuses (passkey_only). A reset now also removes the account's
-- password, TOTP and recovery codes.
CREATE FUNCTION hagane_local_enrol_as(p_token bytea, provider uuid, p_password boolean, at timestamptz,
  OUT outcome text, OUT principal_id uuid, OUT login text, OUT is_owner boolean, OUT is_reset boolean,
  OUT enterprise_id uuid, OUT invitation_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  inv local_invitations;
  mode text;
  creds text;
BEGIN
  SELECT * INTO inv FROM local_invitations i WHERE i.token_hash = p_token FOR UPDATE;
  IF NOT FOUND OR inv.provider_id <> provider THEN
    outcome := 'invalid';
    RETURN;
  END IF;
  principal_id := inv.principal_id;
  login := inv.login;
  is_owner := inv.owner;
  is_reset := inv.reset;
  enterprise_id := inv.enterprise_id;
  invitation_id := inv.id;
  SELECT e.local_accounts, e.local_credentials INTO STRICT mode, creds FROM enterprises e WHERE e.id = inv.enterprise_id;
  IF inv.used_at IS NOT NULL OR inv.revoked_at IS NOT NULL THEN
    outcome := 'used';
    RETURN;
  ELSIF inv.expires_at <= at THEN
    outcome := 'expired';
    RETURN;
  ELSIF mode = 'off' THEN
    outcome := 'off';
    RETURN;
  END IF;
  IF p_password AND (creds = 'passkey' OR inv.owner OR (inv.reset AND hagane_local_owner(inv.principal_id))) THEN
    outcome := 'passkey_only';
    RETURN;
  END IF;
  IF inv.reset THEN
    IF NOT EXISTS (SELECT 1 FROM principals p JOIN external_identities x ON x.principal_id = p.id
                   AND x.provider_id = provider AND x.subject = p.id::text
                   WHERE p.id = inv.principal_id AND p.deleted_at IS NULL) THEN
      outcome := 'gone';
      RETURN;
    END IF;
    IF mode = 'owners' AND NOT hagane_local_owner(inv.principal_id) THEN
      outcome := 'owners_only';
      RETURN;
    END IF;
    -- Every credential it signs in with goes, and every session ends.
    DELETE FROM passkeys k WHERE k.principal_id = inv.principal_id;
    DELETE FROM local_passwords x WHERE x.principal_id = inv.principal_id;
    DELETE FROM local_totp x WHERE x.principal_id = inv.principal_id;
    DELETE FROM local_recovery_codes x WHERE x.principal_id = inv.principal_id;
    DELETE FROM local_sign_in_failures x WHERE x.principal_id = inv.principal_id;
    UPDATE credentials c SET revoked_at = at
    WHERE c.principal_id = inv.principal_id AND c.kind = 'session' AND c.revoked_at IS NULL;
  ELSE
    IF mode = 'owners' AND NOT inv.owner THEN
      outcome := 'owners_only';
      RETURN;
    END IF;
    BEGIN
      INSERT INTO principals (id, enterprise_id, login, kind, display_name)
      VALUES (inv.principal_id, inv.enterprise_id, inv.login, 'user', inv.display_name);
    EXCEPTION WHEN unique_violation THEN
      outcome := 'taken_login';
      RETURN;
    END;
    INSERT INTO external_identities (provider_id, subject, principal_id, email)
    VALUES (provider, inv.principal_id::text, inv.principal_id, inv.email);
    IF inv.owner THEN
      INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
      SELECT inv.enterprise_id, inv.principal_id, r.id FROM roles r
      WHERE r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'
      ON CONFLICT (enterprise_id, principal_id) DO UPDATE SET role_id = EXCLUDED.role_id;
    END IF;
  END IF;
  UPDATE local_invitations i SET used_at = at WHERE i.id = inv.id;
  outcome := 'enrolled';
END $$;

-- 00628's, on hagane_local_enrol_as: enrolling with a passkey.
CREATE OR REPLACE FUNCTION hagane_local_enrol(p_token bytea, provider uuid, p_name text, p_credential bytea, p_record jsonb,
  p_synced boolean, at timestamptz, OUT outcome text, OUT principal_id uuid, OUT login text, OUT is_owner boolean,
  OUT is_reset boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r record;
BEGIN
  SELECT * INTO r FROM hagane_local_enrol_as(p_token, provider, false, at);
  outcome := r.outcome;
  principal_id := r.principal_id;
  login := r.login;
  is_owner := r.is_owner;
  is_reset := r.is_reset;
  IF r.outcome <> 'enrolled' THEN
    RETURN;
  END IF;
  -- A passkey registered already fails the whole enrolment (23505).
  INSERT INTO passkeys (enterprise_id, principal_id, name, credential_id, record, synced, created_at)
  VALUES (r.enterprise_id, r.principal_id, p_name, p_credential, p_record, p_synced, at);
END $$;

-- Enrolling with a password and TOTP: the password's hash, the TOTP
-- secret (sealed) its first code was checked with, that code's step, and
-- the recovery codes' hashes. outcome as hagane_local_enrol's, or
-- passkey_only.
CREATE FUNCTION hagane_local_enrol_password(p_token bytea, provider uuid, p_hash text, p_totp text, p_step bigint,
  p_codes bytea[], at timestamptz, OUT outcome text, OUT principal_id uuid, OUT login text, OUT is_owner boolean,
  OUT is_reset boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r record;
BEGIN
  SELECT * INTO r FROM hagane_local_enrol_as(p_token, provider, true, at);
  outcome := r.outcome;
  principal_id := r.principal_id;
  login := r.login;
  is_owner := r.is_owner;
  is_reset := r.is_reset;
  IF r.outcome <> 'enrolled' THEN
    RETURN;
  END IF;
  INSERT INTO local_passwords (principal_id, hash, history, changed_at) VALUES (r.principal_id, p_hash, ARRAY[p_hash], at);
  INSERT INTO local_totp (principal_id, secret, last_step, created_at) VALUES (r.principal_id, p_totp, p_step, at);
  INSERT INTO local_recovery_codes (principal_id, code_hash, created_at)
  SELECT r.principal_id, c, at FROM unnest(p_codes) c ON CONFLICT DO NOTHING;
END $$;

-- An invitation's account, for the enrolment page: whether it may choose
-- a password (not an owner, and the enterprise takes them).
CREATE FUNCTION hagane_local_invitation_password(p_token bytea, provider uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM local_invitations i JOIN enterprises e ON e.id = i.enterprise_id
                 WHERE i.token_hash = p_token AND i.provider_id = provider AND e.local_credentials = 'passkey_or_password'
                   AND NOT i.owner AND NOT (i.reset AND hagane_local_owner(i.principal_id)))
$$;

-- The sign-in page's local providers and what they take.
CREATE FUNCTION hagane_local_sign_in_methods() RETURNS TABLE (slug text, credentials text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT ip.slug, e.local_credentials FROM identity_providers ip JOIN enterprises e ON e.id = ip.enterprise_id
  WHERE ip.kind = 'local' AND ip.disabled_at IS NULL
$$;

-- A password sign-in's account at provider, by its login: who, what it
-- may (outcome, as hagane_local_account's: ok, unknown, disabled,
-- owners_only, off), what checks it (its hash and sealed TOTP secret,
-- '' for none; the last step used), until when it must wait, and whether
-- it may use a password at all (credentials, owner).
CREATE FUNCTION hagane_local_password_account(provider uuid, p_login text, at timestamptz,
  OUT outcome text, OUT principal_id uuid, OUT login text, OUT display_name text, OUT email text,
  OUT hash text, OUT totp text, OUT last_step bigint, OUT wait_until timestamptz, OUT credentials text, OUT owner boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  pid uuid;
  a record;
BEGIN
  SELECT p.id INTO pid FROM principals p
  JOIN external_identities x ON x.principal_id = p.id AND x.provider_id = provider AND x.subject = p.id::text
  WHERE lower(p.login) = lower(p_login) AND p.kind = 'user';
  IF pid IS NULL THEN
    outcome := 'unknown';
    RETURN;
  END IF;
  SELECT * INTO a FROM hagane_local_account(provider, pid);
  outcome := a.outcome;
  principal_id := pid;
  login := a.login;
  display_name := a.display_name;
  email := a.email;
  hash := coalesce((SELECT lp.hash FROM local_passwords lp WHERE lp.principal_id = pid), '');
  SELECT coalesce(t.secret, ''), t.last_step INTO totp, last_step FROM local_totp t WHERE t.principal_id = pid;
  totp := coalesce(totp, '');
  last_step := coalesce(last_step, 0);
  wait_until := (SELECT f.until FROM local_sign_in_failures f WHERE f.principal_id = pid AND f.until > at);
  credentials := (SELECT e.local_credentials FROM identity_providers ip JOIN enterprises e ON e.id = ip.enterprise_id
                  WHERE ip.id = provider);
  owner := hagane_local_owner(pid);
END $$;

-- A password sign-in of principal failed: counted, and after 5 the next
-- waits (1 minute, doubling, at most 1 hour). The tenth in a row tells
-- the person.
CREATE FUNCTION hagane_local_sign_in_failed(provider uuid, principal uuid, at timestamptz,
  OUT failures int, OUT until timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  n int;
  w timestamptz;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM external_identities x WHERE x.provider_id = provider AND x.principal_id = principal
                 AND x.subject = principal::text) THEN
    failures := 0;
    RETURN;
  END IF;
  INSERT INTO local_sign_in_failures AS f (principal_id, failures, last_at) VALUES (principal, 1, at)
  ON CONFLICT (principal_id) DO UPDATE SET failures = f.failures + 1, last_at = at
  RETURNING f.failures INTO n;
  IF n >= 5 THEN
    w := at + least(interval '1 minute' * power(2, least(n - 5, 10)), interval '1 hour');
    UPDATE local_sign_in_failures f SET until = w WHERE f.principal_id = principal;
    until := w;
  END IF;
  IF n = 10 THEN
    INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, subject_login, at, email)
    SELECT principal, 'passkey', 'local_failures', '', p.login, at, 'due' FROM principals p WHERE p.id = principal;
  END IF;
  failures := n;
END $$;

-- A password sign-in of principal checked out: its TOTP code's step is
-- taken (or, with p_recovery, that recovery code), so neither works again,
-- the failures are forgotten, and with p_rehash its hash is made again with
-- today's parameters. outcome: ok; replayed (the step or the code was used
-- meanwhile, counted as a failure). A recovery code used is told to the
-- person and the enterprise's owners.
CREATE FUNCTION hagane_local_password_used(provider uuid, principal uuid, p_step bigint, p_recovery bytea, p_rehash text,
  at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  who principals;
BEGIN
  SELECT p.* INTO who FROM principals p JOIN external_identities x ON x.principal_id = p.id AND x.provider_id = provider
    AND x.subject = p.id::text WHERE p.id = principal;
  IF who.id IS NULL THEN
    RETURN 'unknown';
  END IF;
  IF p_recovery IS NOT NULL THEN
    UPDATE local_recovery_codes c SET used_at = at WHERE c.principal_id = principal AND c.code_hash = p_recovery AND c.used_at IS NULL;
  ELSE
    UPDATE local_totp t SET last_step = p_step WHERE t.principal_id = principal AND t.last_step < p_step;
  END IF;
  IF NOT FOUND THEN
    PERFORM hagane_local_sign_in_failed(provider, principal, at);
    RETURN 'replayed';
  END IF;
  IF p_recovery IS NOT NULL THEN
    INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, subject_login, at, email)
    VALUES (principal, 'passkey', 'local_recovery_used', who.login, who.login, at, 'due');
    INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, subject_login, at, email)
    SELECT p.id, 'passkey', 'local_recovery_used_owner', who.login, who.login, at, 'due' FROM principals p
    WHERE p.enterprise_id = who.enterprise_id AND p.kind = 'user' AND p.deleted_at IS NULL AND p.id <> principal
      AND hagane_local_owner(p.id);
  END IF;
  IF p_rehash IS NOT NULL AND p_rehash <> '' THEN
    UPDATE local_passwords lp SET hash = p_rehash,
      history = CASE WHEN cardinality(lp.history) > 0 THEN p_rehash || lp.history[2:] ELSE ARRAY[p_rehash] END
    WHERE lp.principal_id = principal;
  END IF;
  DELETE FROM local_sign_in_failures f WHERE f.principal_id = principal;
  RETURN 'ok';
END $$;

-- Whether p_recovery is an unused recovery code of principal at
-- provider: checked before a sign-in says anything else, as a TOTP code
-- is; hagane_local_password_used then takes it.
CREATE FUNCTION hagane_local_recovery_unused(provider uuid, principal uuid, p_recovery bytea) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM local_recovery_codes c
                 JOIN external_identities x ON x.principal_id = c.principal_id AND x.provider_id = provider AND x.subject = principal::text
                 WHERE c.principal_id = principal AND c.code_hash = p_recovery AND c.used_at IS NULL)
$$;

-- The caller's local credentials, for Settings: whether it is a local
-- account, an owner, what its enterprise takes, and what it has.
CREATE FUNCTION hagane_local_my_credentials(at timestamptz, OUT local boolean, OUT owner boolean, OUT credentials text,
  OUT password boolean, OUT changed_at timestamptz, OUT totp boolean, OUT pending boolean, OUT recovery_codes int,
  OUT passkeys int, OUT login text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  me uuid := hagane_current_principal();
BEGIN
  SELECT e.local_credentials, p.login INTO credentials, login
  FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id AND ip.kind = 'local'
  JOIN enterprises e ON e.id = ip.enterprise_id JOIN principals p ON p.id = x.principal_id
  WHERE x.principal_id = me AND x.subject = me::text;
  local := credentials IS NOT NULL;
  owner := me IS NOT NULL AND hagane_local_owner(me);
  credentials := coalesce(credentials, '');
  login := coalesce(login, '');
  SELECT lp.changed_at INTO changed_at FROM local_passwords lp WHERE lp.principal_id = me;
  password := changed_at IS NOT NULL;
  totp := EXISTS (SELECT 1 FROM local_totp t WHERE t.principal_id = me AND t.secret IS NOT NULL);
  pending := EXISTS (SELECT 1 FROM local_totp t WHERE t.principal_id = me AND t.pending IS NOT NULL AND t.pending_until > at);
  recovery_codes := (SELECT count(*) FROM local_recovery_codes c WHERE c.principal_id = me AND c.used_at IS NULL);
  passkeys := (SELECT count(*) FROM passkeys k WHERE k.principal_id = me);
END $$;

-- The caller's password hashes and TOTP secrets, to check what Settings
-- is given against them.
CREATE FUNCTION hagane_local_my_secrets(at timestamptz, OUT hash text, OUT history text[], OUT totp text, OUT last_step bigint,
  OUT pending text, OUT pending_until timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  me uuid := hagane_current_principal();
BEGIN
  SELECT lp.hash, lp.history INTO hash, history FROM local_passwords lp WHERE lp.principal_id = me;
  SELECT t.secret, t.last_step, t.pending, t.pending_until INTO totp, last_step, pending, pending_until
  FROM local_totp t WHERE t.principal_id = me;
  hash := coalesce(hash, '');
  history := coalesce(history, '{}');
  totp := coalesce(totp, '');
  last_step := coalesce(last_step, 0);
  pending := CASE WHEN pending_until > at THEN coalesce(pending, '') ELSE '' END;
END $$;

-- Whether the caller may hold a password: a local account (else
-- not_local), not an owner, of an enterprise that takes them (else
-- passkey_only); ok.
CREATE FUNCTION hagane_local_my_password_allowed() RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  creds text;
BEGIN
  SELECT e.local_credentials INTO creds
  FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id AND ip.kind = 'local'
  JOIN enterprises e ON e.id = ip.enterprise_id
  WHERE x.principal_id = me AND x.subject = me::text;
  IF creds IS NULL THEN
    RETURN 'not_local';
  ELSIF creds = 'passkey' OR hagane_local_owner(me) THEN
    RETURN 'passkey_only';
  END IF;
  RETURN 'ok';
END $$;

-- Begins a new TOTP secret for the caller (sealed), until it's confirmed
-- with a code (hagane_local_set_password for a first one,
-- hagane_local_confirm_totp after).
CREATE FUNCTION hagane_local_totp_begin(p_pending text, p_until timestamptz, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  ok text := hagane_local_my_password_allowed();
BEGIN
  IF ok <> 'ok' THEN
    RETURN ok;
  END IF;
  INSERT INTO local_totp AS t (principal_id, pending, pending_until, created_at) VALUES (me, p_pending, p_until, at)
  ON CONFLICT (principal_id) DO UPDATE SET pending = EXCLUDED.pending, pending_until = EXCLUDED.pending_until;
  RETURN 'ok';
END $$;

-- Sets the caller's password: p_hash, with p_history (the hashes to keep,
-- p_hash first). A first password needs the TOTP secret begun, confirmed
-- with a code for p_step, and is given recovery codes (p_codes): first.
-- Else changed. Or not_local, passkey_only, no_totp (none begun).
CREATE FUNCTION hagane_local_set_password(p_hash text, p_history text[], p_step bigint, p_codes bytea[], at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  ok text := hagane_local_my_password_allowed();
BEGIN
  IF ok <> 'ok' THEN
    RETURN ok;
  END IF;
  IF EXISTS (SELECT 1 FROM local_passwords lp WHERE lp.principal_id = me) THEN
    UPDATE local_passwords lp SET hash = p_hash, history = p_history, changed_at = at WHERE lp.principal_id = me;
    RETURN 'changed';
  END IF;
  UPDATE local_totp t SET secret = t.pending, last_step = p_step, pending = NULL, pending_until = NULL
  WHERE t.principal_id = me AND t.pending IS NOT NULL AND t.pending_until > at AND p_step IS NOT NULL;
  IF NOT FOUND THEN
    RETURN 'no_totp';
  END IF;
  INSERT INTO local_passwords (principal_id, hash, history, changed_at) VALUES (me, p_hash, p_history, at);
  DELETE FROM local_recovery_codes c WHERE c.principal_id = me;
  INSERT INTO local_recovery_codes (principal_id, code_hash, created_at)
  SELECT me, c, at FROM unnest(p_codes) c ON CONFLICT DO NOTHING;
  DELETE FROM local_sign_in_failures f WHERE f.principal_id = me;
  RETURN 'first';
END $$;

-- Replaces the caller's TOTP secret with the one begun, confirmed with a
-- code for p_step: confirmed; or no_password, no_totp (none begun),
-- not_local, passkey_only.
CREATE FUNCTION hagane_local_confirm_totp(p_step bigint, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  ok text := hagane_local_my_password_allowed();
BEGIN
  IF ok <> 'ok' THEN
    RETURN ok;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM local_passwords lp WHERE lp.principal_id = me) THEN
    RETURN 'no_password';
  END IF;
  UPDATE local_totp t SET secret = t.pending, last_step = p_step, pending = NULL, pending_until = NULL, created_at = at
  WHERE t.principal_id = me AND t.pending IS NOT NULL AND t.pending_until > at;
  IF NOT FOUND THEN
    RETURN 'no_totp';
  END IF;
  RETURN 'confirmed';
END $$;

-- Replaces the caller's recovery codes: replaced, or no_password.
CREATE FUNCTION hagane_local_set_recovery_codes(p_codes bytea[], at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
BEGIN
  IF NOT EXISTS (SELECT 1 FROM local_passwords lp WHERE lp.principal_id = me) THEN
    RETURN 'no_password';
  END IF;
  DELETE FROM local_recovery_codes c WHERE c.principal_id = me;
  INSERT INTO local_recovery_codes (principal_id, code_hash, created_at)
  SELECT me, c, at FROM unnest(p_codes) c ON CONFLICT DO NOTHING;
  RETURN 'replaced';
END $$;

-- Removes the caller's password, TOTP and recovery codes, which a passkey
-- must then stand for: deleted; no_password; last_credential (no passkey).
CREATE FUNCTION hagane_local_delete_password() RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
BEGIN
  IF NOT EXISTS (SELECT 1 FROM local_passwords lp WHERE lp.principal_id = me) THEN
    RETURN 'no_password';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM passkeys k WHERE k.principal_id = me) THEN
    RETURN 'last_credential';
  END IF;
  DELETE FROM local_passwords lp WHERE lp.principal_id = me;
  DELETE FROM local_totp t WHERE t.principal_id = me;
  DELETE FROM local_recovery_codes c WHERE c.principal_id = me;
  DELETE FROM local_sign_in_failures f WHERE f.principal_id = me;
  RETURN 'deleted';
END $$;

-- The enterprise's local_credentials, for its owners.
CREATE FUNCTION hagane_local_credentials_policy(eid uuid) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.read') THEN
    RAISE EXCEPTION 'enterprise.idps.read' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN (SELECT e.local_credentials FROM enterprises e WHERE e.id = eid);
END $$;

-- Sets it: the schema owner's, or an owner's through
-- hagane_local_set_credentials. passkey leaves passwords where they are,
-- unusable until it's passkey_or_password again. Returns the old value.
CREATE FUNCTION hagane_local_credentials_apply(eid uuid, mode text) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  was text;
BEGIN
  SELECT e.local_credentials INTO STRICT was FROM enterprises e WHERE e.id = eid FOR UPDATE;
  UPDATE enterprises SET local_credentials = mode WHERE id = eid AND local_credentials <> mode;
  RETURN was;
END $$;

CREATE FUNCTION hagane_local_set_credentials(eid uuid, mode text) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    RAISE EXCEPTION 'enterprise.idps.write' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN hagane_local_credentials_apply(eid, mode);
END $$;

-- Owners sign in with passkeys only (§2): making one of an account that
-- has a password and no passkey is refused; one with a passkey loses its
-- password, TOTP and recovery codes.
CREATE FUNCTION hagane_local_owner_passkey() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM roles r WHERE r.id = NEW.role_id AND r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner')
     OR NOT EXISTS (SELECT 1 FROM local_passwords lp WHERE lp.principal_id = NEW.principal_id) THEN
    RETURN NEW;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM passkeys k WHERE k.principal_id = NEW.principal_id) THEN
    RAISE EXCEPTION 'an enterprise owner signs in with a passkey: this local account has only a password; it adds a passkey first'
      USING ERRCODE = 'check_violation';
  END IF;
  DELETE FROM local_passwords lp WHERE lp.principal_id = NEW.principal_id;
  DELETE FROM local_totp t WHERE t.principal_id = NEW.principal_id;
  DELETE FROM local_recovery_codes c WHERE c.principal_id = NEW.principal_id;
  RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER enterprise_members_local_owner BEFORE INSERT OR UPDATE OF role_id ON enterprise_members
  FOR EACH ROW EXECUTE FUNCTION hagane_local_owner_passkey();

REVOKE ALL ON FUNCTION hagane_local_enrol_as(bytea, uuid, boolean, timestamptz),
  hagane_local_enrol_password(bytea, uuid, text, text, bigint, bytea[], timestamptz),
  hagane_local_invitation_password(bytea, uuid), hagane_local_sign_in_methods(),
  hagane_local_password_account(uuid, text, timestamptz), hagane_local_sign_in_failed(uuid, uuid, timestamptz),
  hagane_local_password_used(uuid, uuid, bigint, bytea, text, timestamptz), hagane_local_recovery_unused(uuid, uuid, bytea),
  hagane_local_my_credentials(timestamptz), hagane_local_my_secrets(timestamptz), hagane_local_my_password_allowed(),
  hagane_local_totp_begin(text, timestamptz, timestamptz),
  hagane_local_set_password(text, text[], bigint, bytea[], timestamptz), hagane_local_confirm_totp(bigint, timestamptz),
  hagane_local_set_recovery_codes(bytea[], timestamptz), hagane_local_delete_password(),
  hagane_local_credentials_policy(uuid), hagane_local_credentials_apply(uuid, text), hagane_local_set_credentials(uuid, text),
  hagane_local_owner_passkey() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_local_enrol_password(bytea, uuid, text, text, bigint, bytea[], timestamptz),
  hagane_local_invitation_password(bytea, uuid), hagane_local_sign_in_methods(),
  hagane_local_password_account(uuid, text, timestamptz), hagane_local_sign_in_failed(uuid, uuid, timestamptz),
  hagane_local_password_used(uuid, uuid, bigint, bytea, text, timestamptz), hagane_local_recovery_unused(uuid, uuid, bytea),
  hagane_local_my_credentials(timestamptz), hagane_local_my_secrets(timestamptz), hagane_local_my_password_allowed(),
  hagane_local_totp_begin(text, timestamptz, timestamptz),
  hagane_local_set_password(text, text[], bigint, bytea[], timestamptz), hagane_local_confirm_totp(bigint, timestamptz),
  hagane_local_set_recovery_codes(bytea[], timestamptz), hagane_local_delete_password(),
  hagane_local_credentials_policy(uuid), hagane_local_set_credentials(uuid, text) TO hagane_app;

-- +goose Down
DROP TRIGGER enterprise_members_local_owner ON enterprise_members;
DROP FUNCTION hagane_local_owner_passkey();
DROP FUNCTION hagane_local_set_credentials(uuid, text);
DROP FUNCTION hagane_local_credentials_apply(uuid, text);
DROP FUNCTION hagane_local_credentials_policy(uuid);
DROP FUNCTION hagane_local_delete_password();
DROP FUNCTION hagane_local_set_recovery_codes(bytea[], timestamptz);
DROP FUNCTION hagane_local_confirm_totp(bigint, timestamptz);
DROP FUNCTION hagane_local_set_password(text, text[], bigint, bytea[], timestamptz);
DROP FUNCTION hagane_local_totp_begin(text, timestamptz, timestamptz);
DROP FUNCTION hagane_local_my_password_allowed();
DROP FUNCTION hagane_local_my_secrets(timestamptz);
DROP FUNCTION hagane_local_my_credentials(timestamptz);
DROP FUNCTION hagane_local_recovery_unused(uuid, uuid, bytea);
DROP FUNCTION hagane_local_password_used(uuid, uuid, bigint, bytea, text, timestamptz);
DROP FUNCTION hagane_local_sign_in_failed(uuid, uuid, timestamptz);
DROP FUNCTION hagane_local_password_account(uuid, text, timestamptz);
DROP FUNCTION hagane_local_sign_in_methods();
DROP FUNCTION hagane_local_invitation_password(bytea, uuid);
DROP FUNCTION hagane_local_enrol_password(bytea, uuid, text, text, bigint, bytea[], timestamptz);
-- +goose StatementBegin
-- 00628's.
CREATE OR REPLACE FUNCTION hagane_local_enrol(p_token bytea, provider uuid, p_name text, p_credential bytea, p_record jsonb,
  p_synced boolean, at timestamptz, OUT outcome text, OUT principal_id uuid, OUT login text, OUT is_owner boolean,
  OUT is_reset boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  inv local_invitations;
  mode text;
BEGIN
  SELECT * INTO inv FROM local_invitations i WHERE i.token_hash = p_token FOR UPDATE;
  IF NOT FOUND OR inv.provider_id <> provider THEN
    outcome := 'invalid';
    RETURN;
  END IF;
  principal_id := inv.principal_id;
  login := inv.login;
  is_owner := inv.owner;
  is_reset := inv.reset;
  SELECT e.local_accounts INTO STRICT mode FROM enterprises e WHERE e.id = inv.enterprise_id;
  IF inv.used_at IS NOT NULL OR inv.revoked_at IS NOT NULL THEN
    outcome := 'used';
    RETURN;
  ELSIF inv.expires_at <= at THEN
    outcome := 'expired';
    RETURN;
  ELSIF mode = 'off' THEN
    outcome := 'off';
    RETURN;
  END IF;
  IF inv.reset THEN
    IF NOT EXISTS (SELECT 1 FROM principals p JOIN external_identities x ON x.principal_id = p.id
                   AND x.provider_id = provider AND x.subject = p.id::text
                   WHERE p.id = inv.principal_id AND p.deleted_at IS NULL) THEN
      outcome := 'gone';
      RETURN;
    END IF;
    IF mode = 'owners' AND NOT hagane_local_owner(inv.principal_id) THEN
      outcome := 'owners_only';
      RETURN;
    END IF;
    -- Every credential it signs in with goes (LA2: its password, TOTP
    -- and recovery codes too), and every session ends.
    DELETE FROM passkeys k WHERE k.principal_id = inv.principal_id;
    UPDATE credentials c SET revoked_at = at
    WHERE c.principal_id = inv.principal_id AND c.kind = 'session' AND c.revoked_at IS NULL;
  ELSE
    IF mode = 'owners' AND NOT inv.owner THEN
      outcome := 'owners_only';
      RETURN;
    END IF;
    BEGIN
      INSERT INTO principals (id, enterprise_id, login, kind, display_name)
      VALUES (inv.principal_id, inv.enterprise_id, inv.login, 'user', inv.display_name);
    EXCEPTION WHEN unique_violation THEN
      outcome := 'taken_login';
      RETURN;
    END;
    INSERT INTO external_identities (provider_id, subject, principal_id, email)
    VALUES (provider, inv.principal_id::text, inv.principal_id, inv.email);
    IF inv.owner THEN
      INSERT INTO enterprise_members (enterprise_id, principal_id, role_id)
      SELECT inv.enterprise_id, inv.principal_id, r.id FROM roles r
      WHERE r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'
      ON CONFLICT (enterprise_id, principal_id) DO UPDATE SET role_id = EXCLUDED.role_id;
    END IF;
  END IF;
  -- A passkey registered already fails the whole enrolment (23505).
  INSERT INTO passkeys (enterprise_id, principal_id, name, credential_id, record, synced, created_at)
  VALUES (inv.enterprise_id, inv.principal_id, p_name, p_credential, p_record, p_synced, at);
  UPDATE local_invitations i SET used_at = at WHERE i.id = inv.id;
  outcome := 'enrolled';
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_local_enrol_as(bytea, uuid, boolean, timestamptz);
DELETE FROM security_notices WHERE passkey_event IN ('local_recovery_used', 'local_recovery_used_owner', 'local_failures');
ALTER TABLE security_notices DROP CONSTRAINT security_notices_passkey_event_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_passkey_event_check
  CHECK (passkey_event IN ('', 'registered', 'removed', 'reset', 'approval', 'local_reset', 'local_reset_owner'));
DROP TABLE local_sign_in_failures;
DROP TABLE local_recovery_codes;
DROP TABLE local_totp;
DROP TABLE local_passwords;
ALTER TABLE enterprises DROP COLUMN local_credentials;
