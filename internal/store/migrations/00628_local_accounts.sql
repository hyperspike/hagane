-- +goose Up
-- Local accounts, LA1 (docs/design/local-accounts.md): people whose
-- sign-in Hagane checks itself, with a passkey, for an install without an
-- identity provider (and, LA3, break-glass owners beside one).
--
-- A local account is a person linked through external_identities to the
-- enterprise's provider of kind local, with the principal's id as the
-- subject: sessions, hagane_login, the audit and the seat check are an
-- IdP sign-in's. It is made by a one-time invitation (local_invitations,
-- 7 days, its token kept only as a hash); a reset is a new invitation for
-- the same account that, used, replaces its passkeys and ends its
-- sessions. enterprises.local_accounts says who may have one: on (anyone
-- the owners invite), owners (enterprise owners only) or off (nobody:
-- the provider is disabled, so its sessions stop working).

ALTER TABLE identity_providers DROP CONSTRAINT identity_providers_kind_check;
ALTER TABLE identity_providers ADD CONSTRAINT identity_providers_kind_check CHECK (kind IN ('oidc', 'entra', 'saml', 'local'));
-- At most one local provider an enterprise.
CREATE UNIQUE INDEX identity_providers_local ON identity_providers (enterprise_id) WHERE kind = 'local';

-- on by default, for a new enterprise has no identity provider; an
-- enterprise that has one already keeps local accounts to its owners.
-- Adding a provider later doesn't change it.
ALTER TABLE enterprises ADD COLUMN local_accounts text NOT NULL DEFAULT 'on'
  CHECK (local_accounts IN ('on', 'owners', 'off'));
UPDATE enterprises e SET local_accounts = 'owners'
WHERE EXISTS (SELECT 1 FROM identity_providers ip WHERE ip.enterprise_id = e.id);

CREATE TABLE local_invitations (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  provider_id   uuid NOT NULL REFERENCES identity_providers,
  -- The account: for a new one, the id it will have (chosen now, so the
  -- passkey made at enrolment names it as its user handle); for a reset,
  -- the account's own.
  principal_id  uuid NOT NULL,
  login         text NOT NULL,
  display_name  text NOT NULL DEFAULT '' CHECK (char_length(display_name) <= 200),
  email         text NOT NULL DEFAULT '' CHECK (char_length(email) <= 254),
  -- Enrolling makes the account an enterprise owner.
  owner         boolean NOT NULL DEFAULT false,
  reset         boolean NOT NULL DEFAULT false,
  token_hash    bytea NOT NULL UNIQUE,
  -- Who made it; NULL for the operator (hagane local-account).
  created_by    uuid REFERENCES principals ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  expires_at    timestamptz NOT NULL CHECK (expires_at > created_at),
  used_at       timestamptz,
  -- A newer invitation for the same login replaced it.
  revoked_at    timestamptz
);
CREATE UNIQUE INDEX local_invitations_open ON local_invitations (enterprise_id, lower(login))
  WHERE used_at IS NULL AND revoked_at IS NULL;
CREATE INDEX local_invitations_principal ON local_invitations (principal_id);
ALTER TABLE local_invitations ENABLE ROW LEVEL SECURITY;
-- The enterprise's owners see its invitations (never a token); they are
-- written only by the functions below.
CREATE POLICY local_invitations_read ON local_invitations FOR SELECT TO hagane_app
  USING (hagane_idp_admin(enterprise_id, 'enterprise.idps.read'));
GRANT SELECT ON local_invitations TO hagane_app;

-- A reset is told to the person and to the other owners, naming the
-- account (subject_login).
ALTER TABLE security_notices DROP CONSTRAINT security_notices_passkey_event_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_passkey_event_check
  CHECK (passkey_event IN ('', 'registered', 'removed', 'reset', 'approval', 'local_reset', 'local_reset_owner'));
ALTER TABLE security_notices ADD COLUMN subject_login text NOT NULL DEFAULT '';

-- +goose StatementBegin
-- Whether p is an owner of its enterprise.
CREATE FUNCTION hagane_local_owner(p uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM enterprise_members em JOIN roles r ON r.id = em.role_id
                 WHERE em.principal_id = p AND r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner')
$$;

-- The enterprise's local provider, made the first time it's needed: slug
-- local, or local-<enterprise> when another enterprise has local. It is
-- disabled while local accounts are off.
CREATE FUNCTION hagane_local_provider_ensure(eid uuid) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pid uuid;
  s text;
  mode text;
BEGIN
  SELECT id INTO pid FROM identity_providers WHERE enterprise_id = eid AND kind = 'local';
  IF FOUND THEN
    RETURN pid;
  END IF;
  SELECT e.local_accounts,
    CASE WHEN NOT EXISTS (SELECT 1 FROM identity_providers WHERE slug = 'local') THEN 'local'
      ELSE left('local-' || trim(both '-' FROM regexp_replace(lower(e.slug), '[^a-z0-9-]+', '-', 'g')), 63) END
  INTO STRICT mode, s FROM enterprises e WHERE e.id = eid;
  INSERT INTO identity_providers (enterprise_id, slug, kind, issuer, client_id, scopes, display_name, disabled_at)
  VALUES (eid, s, 'local', 'local', '', '{}', 'a passkey', CASE WHEN mode = 'off' THEN now() END)
  ON CONFLICT (enterprise_id) WHERE kind = 'local' DO NOTHING
  RETURNING id INTO pid;
  IF pid IS NULL THEN
    SELECT id INTO STRICT pid FROM identity_providers WHERE enterprise_id = eid AND kind = 'local';
  END IF;
  RETURN pid;
END $$;

-- Makes an invitation: for a new account named p_login, or, with p_reset,
-- for the local account p_login there is. It replaces any open one for
-- the same login. Not for hagane_app: the schema owner's (hagane
-- local-account) and hagane_local_invite's, which checks the caller.
-- outcome: invited; off (local accounts are off); owners_only (they are
-- for owners, and this account isn't, or won't be, one); invalid_login;
-- taken (a user, bot, agent or org has the name); unknown (a reset of no
-- local account).
CREATE FUNCTION hagane_local_invite_make(eid uuid, p_login text, p_name text, p_email text, p_owner boolean,
  p_reset boolean, p_token bytea, p_by uuid, ttl interval, at timestamptz,
  OUT outcome text, OUT invitation_id uuid, OUT principal_id uuid, OUT login text, OUT provider_slug text,
  OUT email text, OUT is_owner boolean, OUT expires_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  mode text;
  pid uuid;
  prov uuid;
  v_login text := p_login;
  v_name text := coalesce(p_name, '');
  v_email text := coalesce(p_email, '');
  v_owner boolean := coalesce(p_owner, false);
  by_login text;
BEGIN
  SELECT e.local_accounts INTO STRICT mode FROM enterprises e WHERE e.id = eid;
  IF mode = 'off' THEN
    outcome := 'off';
    RETURN;
  END IF;
  prov := hagane_local_provider_ensure(eid);
  IF p_reset THEN
    SELECT p.id, p.login, p.display_name INTO pid, v_login, v_name
    FROM principals p JOIN external_identities x ON x.principal_id = p.id AND x.provider_id = prov AND x.subject = p.id::text
    WHERE p.enterprise_id = eid AND lower(p.login) = lower(p_login) AND p.kind = 'user' AND p.deleted_at IS NULL;
    IF pid IS NULL THEN
      outcome := 'unknown';
      RETURN;
    END IF;
    v_owner := hagane_local_owner(pid);
    v_email := coalesce(hagane_email_address(pid, NULL), '');
  ELSE
    IF p_login IS NULL OR NOT (p_login ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$' AND p_login !~ '\.\.'
                              AND lower(p_login) !~ '(\.|\.git)$') THEN
      outcome := 'invalid_login';
      RETURN;
    END IF;
    IF EXISTS (SELECT 1 FROM principals p WHERE lower(p.login) = lower(p_login))
       OR EXISTS (SELECT 1 FROM namespaces n WHERE lower(n.name) = lower(p_login)) THEN
      outcome := 'taken';
      RETURN;
    END IF;
    pid := gen_random_uuid();
  END IF;
  -- LA3 decides what owners means beyond this: only owners hold one.
  IF mode = 'owners' AND NOT v_owner THEN
    outcome := 'owners_only';
    RETURN;
  END IF;
  UPDATE local_invitations i SET revoked_at = at
  WHERE i.enterprise_id = eid AND lower(i.login) = lower(v_login) AND i.used_at IS NULL AND i.revoked_at IS NULL;
  INSERT INTO local_invitations (enterprise_id, provider_id, principal_id, login, display_name, email, owner, reset,
    token_hash, created_by, created_at, expires_at)
  VALUES (eid, prov, pid, v_login, v_name, v_email, v_owner, p_reset, p_token, p_by, at, at + ttl)
  RETURNING id INTO invitation_id;
  IF p_reset THEN
    by_login := coalesce((SELECT p.login FROM principals p WHERE p.id = p_by), 'hagane');
    INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, subject_login, at, email)
    VALUES (pid, 'passkey', 'local_reset', by_login, v_login, at, 'due');
    INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, subject_login, at, email)
    SELECT p.id, 'passkey', 'local_reset_owner', by_login, v_login, at, 'due' FROM principals p
    WHERE p.enterprise_id = eid AND p.kind = 'user' AND p.deleted_at IS NULL AND p.id <> pid
      AND p.id IS DISTINCT FROM p_by AND hagane_local_owner(p.id);
  END IF;
  outcome := 'invited';
  principal_id := pid;
  login := v_login;
  provider_slug := (SELECT slug FROM identity_providers WHERE id = prov);
  email := v_email;
  is_owner := v_owner;
  expires_at := at + ttl;
END $$;

-- The API's: an invitation made by the caller, an owner of eid (who may
-- change its sign-in), never as an owner. Also yourself for a reset of
-- the caller's own account, and forbidden.
CREATE FUNCTION hagane_local_invite(eid uuid, p_login text, p_name text, p_email text, p_reset boolean,
  p_token bytea, ttl interval, at timestamptz,
  OUT outcome text, OUT invitation_id uuid, OUT principal_id uuid, OUT login text, OUT provider_slug text,
  OUT email text, OUT is_owner boolean, OUT expires_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    outcome := 'forbidden';
    RETURN;
  END IF;
  IF p_reset AND EXISTS (SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND lower(p.login) = lower(p_login)) THEN
    outcome := 'yourself';
    RETURN;
  END IF;
  SELECT * INTO outcome, invitation_id, principal_id, login, provider_slug, email, is_owner, expires_at
  FROM hagane_local_invite_make(eid, p_login, p_name, p_email, false, p_reset, p_token, hagane_current_principal(), ttl, at);
END $$;

-- An invitation, for the enrolment page: whose, and whether it may be
-- used now at provider. outcome: ok; invalid (no such invitation, or
-- another enterprise's); used (used or replaced); expired; off.
CREATE FUNCTION hagane_local_invitation(p_token bytea, provider uuid, at timestamptz,
  OUT outcome text, OUT principal_id uuid, OUT login text, OUT display_name text, OUT is_owner boolean,
  OUT is_reset boolean, OUT expires_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  inv local_invitations;
BEGIN
  SELECT * INTO inv FROM local_invitations i WHERE i.token_hash = p_token;
  IF NOT FOUND OR inv.provider_id <> provider THEN
    outcome := 'invalid';
    RETURN;
  END IF;
  principal_id := inv.principal_id;
  login := inv.login;
  display_name := inv.display_name;
  is_owner := inv.owner;
  is_reset := inv.reset;
  expires_at := inv.expires_at;
  IF inv.used_at IS NOT NULL OR inv.revoked_at IS NOT NULL THEN
    outcome := 'used';
  ELSIF inv.expires_at <= at THEN
    outcome := 'expired';
  ELSIF (SELECT local_accounts FROM enterprises WHERE id = inv.enterprise_id) = 'off' THEN
    outcome := 'off';
  ELSE
    outcome := 'ok';
  END IF;
END $$;

-- Uses an invitation, once its passkey verified: makes the account (and
-- an owner of it, if the invitation says so) or, for a reset, removes
-- its passkeys and ends its sessions; then keeps the passkey. Signing in
-- is hagane_login's, after. outcome: enrolled, or as
-- hagane_local_invitation says; taken_login when the name was taken
-- meanwhile; gone when a reset account was deleted; owners_only. A seat the licence hasn't got
-- refuses the new account (00239).
CREATE FUNCTION hagane_local_enrol(p_token bytea, provider uuid, p_name text, p_credential bytea, p_record jsonb,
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

-- Who a local sign-in is: principal, as the passkey's user handle names
-- them, if they're a local account of provider, and the address kept for
-- them (sign-in keeps it as it is). outcome: ok; unknown (not
-- one of provider's); disabled (deleted); owners_only (local accounts are
-- for owners, and they aren't one); off.
CREATE FUNCTION hagane_local_account(provider uuid, principal uuid,
  OUT outcome text, OUT login text, OUT display_name text, OUT email text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  p principals;
  mode text;
  addr text;
BEGIN
  SELECT e.local_accounts INTO mode FROM identity_providers ip JOIN enterprises e ON e.id = ip.enterprise_id
  WHERE ip.id = provider AND ip.kind = 'local';
  SELECT pr.* INTO p FROM external_identities x JOIN principals pr ON pr.id = x.principal_id
  WHERE x.provider_id = provider AND x.subject = principal::text AND x.principal_id = principal AND pr.kind = 'user';
  SELECT x.email INTO addr FROM external_identities x WHERE x.provider_id = provider AND x.principal_id = principal;
  IF mode IS NULL OR p.id IS NULL THEN
    outcome := 'unknown';
    RETURN;
  END IF;
  login := p.login;
  display_name := p.display_name;
  email := addr;
  IF mode = 'off' THEN
    outcome := 'off';
  ELSIF p.deleted_at IS NOT NULL THEN
    outcome := 'disabled';
  ELSIF mode = 'owners' AND NOT hagane_local_owner(p.id) THEN
    outcome := 'owners_only';
  ELSE
    outcome := 'ok';
  END IF;
END $$;
-- +goose StatementEnd

-- A local account's passkeys, to check a sign-in's assertion.
CREATE FUNCTION hagane_local_passkeys(provider uuid, principal uuid)
RETURNS TABLE (id uuid, credential_id bytea, record jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.id, k.credential_id, k.record FROM passkeys k
  JOIN external_identities x ON x.principal_id = k.principal_id AND x.provider_id = provider AND x.subject = principal::text
  WHERE k.principal_id = principal
  ORDER BY k.created_at, k.id
$$;

-- A passkey signed in: its record now (the sign count) and when.
CREATE FUNCTION hagane_local_passkey_used(provider uuid, principal uuid, passkey uuid, p_record jsonb, at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE passkeys k SET record = p_record, last_used_at = at
  WHERE k.id = passkey AND k.principal_id = principal
    AND EXISTS (SELECT 1 FROM external_identities x WHERE x.provider_id = provider AND x.subject = principal::text
                AND x.principal_id = principal)
$$;

-- Whether the caller is a local account: its passkeys must be
-- discoverable, and its last one stays.
CREATE FUNCTION hagane_local_me() RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id AND ip.kind = 'local'
                 WHERE x.principal_id = hagane_current_principal())
$$;

-- +goose StatementBegin
-- The enterprise's local-account policy, for its owners: the setting, and
-- the provider's slug ('' before the first invitation).
CREATE FUNCTION hagane_local_policy(eid uuid, OUT local_accounts text, OUT provider_slug text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.read') THEN
    RAISE EXCEPTION 'enterprise.idps.read' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT e.local_accounts, coalesce(ip.slug, '') INTO STRICT local_accounts, provider_slug
  FROM enterprises e LEFT JOIN identity_providers ip ON ip.enterprise_id = e.id AND ip.kind = 'local'
  WHERE e.id = eid;
END $$;

-- Sets it: the schema owner's or, through hagane_local_set_policy, an
-- owner's. off disables the provider, so local accounts sign in no more
-- and their sessions stop working, and ends those sessions; owners ends
-- the sessions of local accounts that aren't owners. Returns the old
-- value.
CREATE FUNCTION hagane_local_policy_apply(eid uuid, mode text, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  was text;
  prov uuid;
BEGIN
  SELECT e.local_accounts INTO STRICT was FROM enterprises e WHERE e.id = eid FOR UPDATE;
  UPDATE enterprises SET local_accounts = mode WHERE id = eid AND local_accounts <> mode;
  SELECT id INTO prov FROM identity_providers WHERE enterprise_id = eid AND kind = 'local';
  IF prov IS NULL THEN
    RETURN was;
  END IF;
  IF mode = 'off' THEN
    UPDATE identity_providers SET disabled_at = at WHERE id = prov AND disabled_at IS NULL;
    UPDATE credentials SET revoked_at = at WHERE provider_id = prov AND kind = 'session' AND revoked_at IS NULL;
  ELSE
    UPDATE identity_providers SET disabled_at = NULL WHERE id = prov AND disabled_at IS NOT NULL;
    IF mode = 'owners' THEN
      UPDATE credentials SET revoked_at = at WHERE provider_id = prov AND kind = 'session' AND revoked_at IS NULL
        AND NOT hagane_local_owner(principal_id);
    END IF;
  END IF;
  RETURN was;
END $$;

CREATE FUNCTION hagane_local_set_policy(eid uuid, mode text, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    RAISE EXCEPTION 'enterprise.idps.write' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN hagane_local_policy_apply(eid, mode, at);
END $$;
-- +goose StatementEnd

-- The sign-in page's providers, now with their kind: a local one signs in
-- on the page itself.
DROP FUNCTION hagane_sign_in_providers();
CREATE FUNCTION hagane_sign_in_providers()
RETURNS TABLE (slug text, display_name text, kind text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT slug, coalesce(nullif(display_name, ''), slug), kind
  FROM identity_providers WHERE disabled_at IS NULL
  ORDER BY kind = 'local', lower(coalesce(nullif(display_name, ''), slug)), slug
$$;

-- 00540's, with a reset's account as the notice's login.
DROP FUNCTION hagane_security_notices_due(int);
-- +goose StatementBegin
CREATE FUNCTION hagane_security_notices_due(lim int)
RETURNS TABLE (id uuid, address text, login text, reason text, finding_id uuid, rule_id text, severity text,
               appeal_login text, at timestamptz, passkey_event text, actor_login text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.id, CASE WHEN p.deleted_at IS NULL THEN coalesce(hagane_email_address(n.principal_id, f.org_id), '') ELSE '' END,
    p.login, n.reason, n.finding_id, coalesce(f.rule_id, ''), coalesce(f.severity, ''),
    coalesce(ap.login, ia.login, nullif(n.subject_login, ''), ''), n.at,
    n.passkey_event, n.actor_login
  FROM security_notices n JOIN principals p ON p.id = n.principal_id
  LEFT JOIN security_findings f ON f.id = n.finding_id
  LEFT JOIN security_appeals a ON a.id = n.appeal_id LEFT JOIN principals ap ON ap.id = a.principal_id
  LEFT JOIN impersonations i ON i.id = n.impersonation_id LEFT JOIN principals ia ON ia.id = i.admin_id
  WHERE n.email = 'due'
  ORDER BY n.at LIMIT lim
  FOR UPDATE OF n SKIP LOCKED;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_local_owner(uuid), hagane_local_provider_ensure(uuid),
  hagane_local_invite_make(uuid, text, text, text, boolean, boolean, bytea, uuid, interval, timestamptz),
  hagane_local_invite(uuid, text, text, text, boolean, bytea, interval, timestamptz),
  hagane_local_invitation(bytea, uuid, timestamptz),
  hagane_local_enrol(bytea, uuid, text, bytea, jsonb, boolean, timestamptz),
  hagane_local_account(uuid, uuid), hagane_local_passkeys(uuid, uuid),
  hagane_local_passkey_used(uuid, uuid, uuid, jsonb, timestamptz), hagane_local_me(),
  hagane_local_policy(uuid), hagane_local_policy_apply(uuid, text, timestamptz), hagane_local_set_policy(uuid, text, timestamptz),
  hagane_sign_in_providers(), hagane_security_notices_due(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_local_invite(uuid, text, text, text, boolean, bytea, interval, timestamptz),
  hagane_local_invitation(bytea, uuid, timestamptz),
  hagane_local_enrol(bytea, uuid, text, bytea, jsonb, boolean, timestamptz),
  hagane_local_account(uuid, uuid), hagane_local_passkeys(uuid, uuid),
  hagane_local_passkey_used(uuid, uuid, uuid, jsonb, timestamptz), hagane_local_me(),
  hagane_local_policy(uuid), hagane_local_set_policy(uuid, text, timestamptz),
  hagane_sign_in_providers(), hagane_security_notices_due(int) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_security_notices_due(int);
-- +goose StatementBegin
CREATE FUNCTION hagane_security_notices_due(lim int)
RETURNS TABLE (id uuid, address text, login text, reason text, finding_id uuid, rule_id text, severity text,
               appeal_login text, at timestamptz, passkey_event text, actor_login text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.id, CASE WHEN p.deleted_at IS NULL THEN coalesce(hagane_email_address(n.principal_id, f.org_id), '') ELSE '' END,
    p.login, n.reason, n.finding_id, coalesce(f.rule_id, ''), coalesce(f.severity, ''), coalesce(ap.login, ia.login, ''), n.at,
    n.passkey_event, n.actor_login
  FROM security_notices n JOIN principals p ON p.id = n.principal_id
  LEFT JOIN security_findings f ON f.id = n.finding_id
  LEFT JOIN security_appeals a ON a.id = n.appeal_id LEFT JOIN principals ap ON ap.id = a.principal_id
  LEFT JOIN impersonations i ON i.id = n.impersonation_id LEFT JOIN principals ia ON ia.id = i.admin_id
  WHERE n.email = 'due'
  ORDER BY n.at LIMIT lim
  FOR UPDATE OF n SKIP LOCKED;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_security_notices_due(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_security_notices_due(int) TO hagane_app;
DROP FUNCTION hagane_sign_in_providers();
CREATE FUNCTION hagane_sign_in_providers()
RETURNS TABLE (slug text, display_name text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT slug, coalesce(nullif(display_name, ''), slug)
  FROM identity_providers WHERE disabled_at IS NULL
  ORDER BY lower(coalesce(nullif(display_name, ''), slug)), slug
$$;
REVOKE ALL ON FUNCTION hagane_sign_in_providers() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_sign_in_providers() TO hagane_app;
DROP FUNCTION hagane_local_set_policy(uuid, text, timestamptz);
DROP FUNCTION hagane_local_policy_apply(uuid, text, timestamptz);
DROP FUNCTION hagane_local_policy(uuid);
DROP FUNCTION hagane_local_me();
DROP FUNCTION hagane_local_passkey_used(uuid, uuid, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_local_passkeys(uuid, uuid);
DROP FUNCTION hagane_local_account(uuid, uuid);
DROP FUNCTION hagane_local_enrol(bytea, uuid, text, bytea, jsonb, boolean, timestamptz);
DROP FUNCTION hagane_local_invitation(bytea, uuid, timestamptz);
DROP FUNCTION hagane_local_invite(uuid, text, text, text, boolean, bytea, interval, timestamptz);
DROP FUNCTION hagane_local_invite_make(uuid, text, text, text, boolean, boolean, bytea, uuid, interval, timestamptz);
DROP FUNCTION hagane_local_provider_ensure(uuid);
DROP FUNCTION hagane_local_owner(uuid);
DELETE FROM security_notices WHERE passkey_event IN ('local_reset', 'local_reset_owner');
ALTER TABLE security_notices DROP COLUMN subject_login;
ALTER TABLE security_notices DROP CONSTRAINT security_notices_passkey_event_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_passkey_event_check
  CHECK (passkey_event IN ('', 'registered', 'removed', 'reset', 'approval'));
DROP TABLE local_invitations;
ALTER TABLE enterprises DROP COLUMN local_accounts;
-- Local accounts' people stay, without a way to sign in.
DELETE FROM login_states WHERE provider_id IN (SELECT id FROM identity_providers WHERE kind = 'local');
UPDATE credentials SET provider_id = NULL, revoked_at = coalesce(revoked_at, now())
WHERE provider_id IN (SELECT id FROM identity_providers WHERE kind = 'local');
DELETE FROM external_identities WHERE provider_id IN (SELECT id FROM identity_providers WHERE kind = 'local');
DELETE FROM identity_providers WHERE kind = 'local';
DROP INDEX identity_providers_local;
ALTER TABLE identity_providers DROP CONSTRAINT identity_providers_kind_check;
ALTER TABLE identity_providers ADD CONSTRAINT identity_providers_kind_check CHECK (kind IN ('oidc', 'entra', 'saml'));
