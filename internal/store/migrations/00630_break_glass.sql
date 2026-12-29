-- +goose Up
-- Local accounts, LA3 (docs/design/local-accounts.md §4): break-glass
-- owners. In an enterprise that has an identity provider (one not of kind
-- local), an owner's local account is how it is reached while that IdP is
-- down or misconfigured, so:
--
-- - at most 3 of the enterprise's local accounts are owners (counting
--   open invitations to be one): inviting a 4th, enrolling one, or making
--   a local account an owner is refused;
-- - each sign-in with one is told to every owner (security notice
--   local_break_glass, mailed) and raised as the signal auth.break_glass
--   (the server's, internal/login);
-- - its sessions end 8 hours after they began, and can't be moved later;
-- - its session meets an org's single sign-on requirement, which would
--   otherwise hold an owner out of the very orgs they came to fix.
--
-- Owners' local accounts sign in with a passkey only (§2), so a
-- break-glass sign-in is always one. Adding the enterprise's first IdP
-- makes local accounts owners only when nobody has one yet (the default
-- with an IdP); when some do and they are on, every owner is told
-- (local_idp_added) that they let people past the IdP, and asked to
-- choose.

ALTER TABLE security_notices DROP CONSTRAINT security_notices_passkey_event_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_passkey_event_check
  CHECK (passkey_event IN ('', 'registered', 'removed', 'reset', 'approval', 'local_reset', 'local_reset_owner',
                           'local_recovery_used', 'local_recovery_used_owner', 'local_failures',
                           'local_break_glass', 'local_idp_added'));

-- +goose StatementBegin
-- Whether enterprise eid has an identity provider besides local accounts:
-- its owners' local accounts are break-glass then.
CREATE FUNCTION hagane_local_has_idp(eid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM identity_providers WHERE enterprise_id = eid AND kind <> 'local')
$$;

-- Whether principal p signing in (or signed in) at provider is a
-- break-glass owner: provider is its enterprise's local one, the
-- enterprise has an IdP, and p is one of its owners.
CREATE FUNCTION hagane_local_break_glass(provider uuid, p uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM identity_providers ip WHERE ip.id = provider AND ip.kind = 'local'
                 AND hagane_local_has_idp(ip.enterprise_id))
    AND hagane_local_owner(p)
$$;

-- The enterprise's local accounts that are owners, but except_p.
CREATE FUNCTION hagane_local_owner_accounts(eid uuid, except_p uuid) RETURNS int
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*)::int FROM principals p
  JOIN external_identities x ON x.principal_id = p.id AND x.subject = p.id::text
  JOIN identity_providers ip ON ip.id = x.provider_id AND ip.kind = 'local' AND ip.enterprise_id = eid
  WHERE p.kind = 'user' AND p.deleted_at IS NULL AND p.id IS DISTINCT FROM except_p AND hagane_local_owner(p.id)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- 00628's, with the cap: in an enterprise with an IdP, an invitation to
-- be an owner is refused (owner_cap) while 3 local accounts are owners or
-- invited to be, the login's own open invitation aside (it is replaced).
CREATE OR REPLACE FUNCTION hagane_local_invite_make(eid uuid, p_login text, p_name text, p_email text, p_owner boolean,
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
  SELECT e.local_accounts INTO STRICT mode FROM enterprises e WHERE e.id = eid FOR UPDATE;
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
  IF mode = 'owners' AND NOT v_owner THEN
    outcome := 'owners_only';
    RETURN;
  END IF;
  -- Break-glass owners: at most 3 (§4). The enterprise row's lock above
  -- keeps two invitations from both taking the last place.
  IF v_owner AND NOT p_reset AND hagane_local_has_idp(eid)
     AND hagane_local_owner_accounts(eid, NULL) + (SELECT count(*) FROM local_invitations i
       WHERE i.enterprise_id = eid AND i.owner AND NOT i.reset AND i.used_at IS NULL AND i.revoked_at IS NULL
         AND i.expires_at > at AND lower(i.login) <> lower(v_login)) >= 3 THEN
    outcome := 'owner_cap';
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
-- +goose StatementEnd

-- The API's, now also of owners (p_owner): only an owner invites one, so
-- a custom role with enterprise.idps.write doesn't make owners.
DROP FUNCTION hagane_local_invite(uuid, text, text, text, boolean, bytea, interval, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_local_invite(eid uuid, p_login text, p_name text, p_email text, p_owner boolean, p_reset boolean,
  p_token bytea, ttl interval, at timestamptz,
  OUT outcome text, OUT invitation_id uuid, OUT principal_id uuid, OUT login text, OUT provider_slug text,
  OUT email text, OUT is_owner boolean, OUT expires_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write')
     OR (p_owner AND NOT p_reset AND NOT hagane_local_owner(hagane_current_principal())) THEN
    outcome := 'forbidden';
    RETURN;
  END IF;
  IF p_reset AND EXISTS (SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND lower(p.login) = lower(p_login)) THEN
    outcome := 'yourself';
    RETURN;
  END IF;
  SELECT * INTO outcome, invitation_id, principal_id, login, provider_slug, email, is_owner, expires_at
  FROM hagane_local_invite_make(eid, p_login, p_name, p_email, p_owner AND NOT p_reset, p_reset, p_token,
    hagane_current_principal(), ttl, at);
END $$;

-- 00629's, with the cap: enrolling as an owner, with a passkey (an
-- owner's account never has a password), is refused (owner_cap) while 3
-- local accounts are owners, in an enterprise with an IdP. The enterprise
-- row is locked, so two enrolments can't take the last place.
-- hagane_local_enrol and hagane_local_enrol_password stay 00629's, on it.
CREATE OR REPLACE FUNCTION hagane_local_enrol_as(p_token bytea, provider uuid, p_password boolean, at timestamptz,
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
  SELECT e.local_accounts, e.local_credentials INTO STRICT mode, creds FROM enterprises e WHERE e.id = inv.enterprise_id FOR UPDATE;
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
    IF inv.owner AND hagane_local_has_idp(inv.enterprise_id)
       AND hagane_local_owner_accounts(inv.enterprise_id, inv.principal_id) >= 3 THEN
      outcome := 'owner_cap';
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
-- +goose StatementEnd

-- 00628's, saying too whether the sign-in is a break-glass owner's.
DROP FUNCTION hagane_local_account(uuid, uuid);
-- +goose StatementBegin
CREATE FUNCTION hagane_local_account(provider uuid, principal uuid,
  OUT outcome text, OUT login text, OUT display_name text, OUT email text, OUT break_glass boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  p principals;
  mode text;
  addr text;
BEGIN
  break_glass := false;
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
    break_glass := hagane_local_break_glass(provider, p.id);
  END IF;
END $$;

-- A break-glass owner's session ends 8 hours after it began, however
-- it is made or changed; one being made is told to every owner of the
-- enterprise, the account among them (a session flushed after a
-- maintenance window is told then).
CREATE FUNCTION hagane_local_break_glass_session() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid;
  who text;
BEGIN
  IF NOT hagane_local_break_glass(NEW.provider_id, NEW.principal_id) THEN
    RETURN NEW;
  END IF;
  NEW.expires_at := least(coalesce(NEW.expires_at, 'infinity'), NEW.created_at + interval '8 hours');
  -- (A window session flushed twice is told once.)
  IF TG_OP = 'INSERT' AND NOT EXISTS (SELECT 1 FROM credentials c WHERE c.id = NEW.id) THEN
    SELECT p.enterprise_id, p.login INTO eid, who FROM principals p WHERE p.id = NEW.principal_id;
    INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, subject_login, at, email)
    SELECT p.id, 'passkey', 'local_break_glass', who, who, NEW.created_at, 'due' FROM principals p
    WHERE p.enterprise_id = eid AND p.kind = 'user' AND p.deleted_at IS NULL AND hagane_local_owner(p.id);
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER credentials_break_glass BEFORE INSERT OR UPDATE OF expires_at, created_at ON credentials
  FOR EACH ROW WHEN (NEW.kind = 'session' AND NEW.provider_id IS NOT NULL)
  EXECUTE FUNCTION hagane_local_break_glass_session();

-- +goose StatementBegin
-- The cap, however someone is made an owner (hagane enterprise owner, or
-- enrolling): a local account isn't made the 4th local owner of an
-- enterprise with an IdP.
CREATE FUNCTION hagane_local_owner_cap() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'UPDATE' AND OLD.role_id = NEW.role_id THEN
    RETURN NEW;
  END IF;
  IF EXISTS (SELECT 1 FROM roles r WHERE r.id = NEW.role_id AND r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner')
     AND EXISTS (SELECT 1 FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id AND ip.kind = 'local'
                 WHERE x.principal_id = NEW.principal_id)
     AND hagane_local_has_idp(NEW.enterprise_id)
     AND hagane_local_owner_accounts(NEW.enterprise_id, NEW.principal_id) >= 3 THEN
    RAISE EXCEPTION 'an enterprise with an identity provider has at most 3 local accounts that are owners (break-glass)'
      USING ERRCODE = 'check_violation', CONSTRAINT = 'local_owner_cap';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER enterprise_members_local_owner_cap BEFORE INSERT OR UPDATE OF role_id ON enterprise_members
  FOR EACH ROW EXECUTE FUNCTION hagane_local_owner_cap();

-- +goose StatementBegin
-- The enterprise's first identity provider: with nobody holding a local
-- account or invited to one, local accounts become owners only, as they
-- are by default with an IdP; with some, and local accounts on, every
-- owner is told they let people past the IdP, and asked to choose (the
-- setting stays). Either way its owners' local sessions are break-glass
-- now, and end within 8 hours of their start.
CREATE FUNCTION hagane_local_idp_added() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  mode text;
  prov uuid;
  by_login text;
BEGIN
  IF EXISTS (SELECT 1 FROM identity_providers ip WHERE ip.enterprise_id = NEW.enterprise_id AND ip.kind <> 'local'
             AND ip.id <> NEW.id) THEN
    RETURN NULL;
  END IF;
  SELECT e.local_accounts INTO mode FROM enterprises e WHERE e.id = NEW.enterprise_id;
  SELECT ip.id INTO prov FROM identity_providers ip WHERE ip.enterprise_id = NEW.enterprise_id AND ip.kind = 'local';
  IF prov IS NOT NULL THEN
    UPDATE credentials SET expires_at = expires_at
    WHERE provider_id = prov AND kind = 'session' AND revoked_at IS NULL;
  END IF;
  IF mode <> 'on' THEN
    RETURN NULL;
  END IF;
  IF prov IS NULL OR NOT (
       EXISTS (SELECT 1 FROM external_identities x JOIN principals p ON p.id = x.principal_id AND p.deleted_at IS NULL
               WHERE x.provider_id = prov)
       OR EXISTS (SELECT 1 FROM local_invitations i WHERE i.provider_id = prov AND i.used_at IS NULL AND i.revoked_at IS NULL
                  AND i.expires_at > now())) THEN
    UPDATE enterprises SET local_accounts = 'owners' WHERE id = NEW.enterprise_id;
    RETURN NULL;
  END IF;
  by_login := coalesce((SELECT p.login FROM principals p WHERE p.id = hagane_current_principal()), 'hagane');
  INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, subject_login, at, email)
  SELECT p.id, 'passkey', 'local_idp_added', by_login, NEW.slug, now(), 'due' FROM principals p
  WHERE p.enterprise_id = NEW.enterprise_id AND p.kind = 'user' AND p.deleted_at IS NULL AND hagane_local_owner(p.id);
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER identity_providers_local_idp_added AFTER INSERT ON identity_providers
  FOR EACH ROW WHEN (NEW.kind <> 'local') EXECUTE FUNCTION hagane_local_idp_added();

-- 00628's, with what break-glass needs to show: whether owners' local
-- accounts are break-glass (the enterprise has an IdP), and how many of
-- the 3 places are taken (owners' local accounts, and open invitations
-- to be one).
DROP FUNCTION hagane_local_policy(uuid);
-- +goose StatementBegin
CREATE FUNCTION hagane_local_policy(eid uuid, at timestamptz, OUT local_accounts text, OUT provider_slug text,
  OUT break_glass boolean, OUT owner_accounts int)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.read') THEN
    RAISE EXCEPTION 'enterprise.idps.read' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT e.local_accounts, coalesce(ip.slug, '') INTO STRICT local_accounts, provider_slug
  FROM enterprises e LEFT JOIN identity_providers ip ON ip.enterprise_id = e.id AND ip.kind = 'local'
  WHERE e.id = eid;
  break_glass := hagane_local_has_idp(eid);
  owner_accounts := hagane_local_owner_accounts(eid, NULL) + (SELECT count(*) FROM local_invitations i
    WHERE i.enterprise_id = eid AND i.owner AND NOT i.reset AND i.used_at IS NULL AND i.revoked_at IS NULL AND i.expires_at > at);
END $$;

-- 00628's: owners now also revokes the open invitations of people who
-- wouldn't be owners, which could no longer be used.
CREATE OR REPLACE FUNCTION hagane_local_policy_apply(eid uuid, mode text, at timestamptz) RETURNS text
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
      UPDATE local_invitations i SET revoked_at = at
      WHERE i.provider_id = prov AND i.used_at IS NULL AND i.revoked_at IS NULL
        AND NOT (i.owner OR (i.reset AND hagane_local_owner(i.principal_id)));
    END IF;
  END IF;
  RETURN was;
END $$;
-- +goose StatementEnd

-- 00245's, with a break-glass owner's session (or window session)
-- meeting an org's single sign-on requirement.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_sso_satisfied(p uuid, c uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT o.sso_provider_id IS NULL OR pr.id IS NULL OR pr.kind = 'bot' OR CASE
      WHEN pr.kind = 'user' AND cr.kind = 'session' THEN cr.provider_id IS NOT DISTINCT FROM o.sso_provider_id
        OR (cr.provider_id IS NOT NULL AND hagane_local_break_glass(cr.provider_id, pr.id))
      WHEN pr.kind = 'user' AND cr.id IS NULL AND hagane_window_provider() IS NOT NULL
        THEN hagane_window_provider() = o.sso_provider_id OR hagane_local_break_glass(hagane_window_provider(), pr.id)
      ELSE EXISTS (SELECT 1 FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id
                   WHERE x.provider_id = o.sso_provider_id AND ip.disabled_at IS NULL
                     AND x.principal_id = coalesce(pr.on_behalf_of, pr.id)) END
    FROM orgs o LEFT JOIN principals pr ON pr.id = p LEFT JOIN credentials cr ON cr.id = c
    WHERE o.id = oid), true)
  AND (hagane_ip_allows(oid, hagane_client_ip())
       OR EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL))
  AND hagane_token_policy_unmet(c, oid) = ''
  AND NOT hagane_org_frozen(p, c, oid)
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_local_has_idp(uuid), hagane_local_break_glass(uuid, uuid), hagane_local_owner_accounts(uuid, uuid),
  hagane_local_invite(uuid, text, text, text, boolean, boolean, bytea, interval, timestamptz),
  hagane_local_account(uuid, uuid), hagane_local_break_glass_session(), hagane_local_owner_cap(), hagane_local_idp_added(),
  hagane_local_policy(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_local_invite(uuid, text, text, text, boolean, boolean, bytea, interval, timestamptz),
  hagane_local_account(uuid, uuid), hagane_local_policy(uuid, timestamptz) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_sso_satisfied(p uuid, c uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT o.sso_provider_id IS NULL OR pr.id IS NULL OR pr.kind = 'bot' OR CASE
      WHEN pr.kind = 'user' AND cr.kind = 'session' THEN cr.provider_id IS NOT DISTINCT FROM o.sso_provider_id
      WHEN pr.kind = 'user' AND cr.id IS NULL AND hagane_window_provider() IS NOT NULL
        THEN hagane_window_provider() = o.sso_provider_id
      ELSE EXISTS (SELECT 1 FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id
                   WHERE x.provider_id = o.sso_provider_id AND ip.disabled_at IS NULL
                     AND x.principal_id = coalesce(pr.on_behalf_of, pr.id)) END
    FROM orgs o LEFT JOIN principals pr ON pr.id = p LEFT JOIN credentials cr ON cr.id = c
    WHERE o.id = oid), true)
  AND (hagane_ip_allows(oid, hagane_client_ip())
       OR EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL))
  AND hagane_token_policy_unmet(c, oid) = ''
  AND NOT hagane_org_frozen(p, c, oid)
$$;

CREATE OR REPLACE FUNCTION hagane_local_policy_apply(eid uuid, mode text, at timestamptz) RETURNS text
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
-- +goose StatementEnd

DROP FUNCTION hagane_local_policy(uuid, timestamptz);
-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_local_policy(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_local_policy(uuid) TO hagane_app;

DROP TRIGGER identity_providers_local_idp_added ON identity_providers;
DROP FUNCTION hagane_local_idp_added();
DROP TRIGGER enterprise_members_local_owner_cap ON enterprise_members;
DROP FUNCTION hagane_local_owner_cap();
DROP TRIGGER credentials_break_glass ON credentials;
DROP FUNCTION hagane_local_break_glass_session();

DROP FUNCTION hagane_local_account(uuid, uuid);
-- +goose StatementBegin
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
REVOKE ALL ON FUNCTION hagane_local_account(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_local_account(uuid, uuid) TO hagane_app;

-- +goose StatementBegin
-- 00629's.
CREATE OR REPLACE FUNCTION hagane_local_enrol_as(p_token bytea, provider uuid, p_password boolean, at timestamptz,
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
-- +goose StatementEnd

DROP FUNCTION hagane_local_invite(uuid, text, text, text, boolean, boolean, bytea, interval, timestamptz);
-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_local_invite(uuid, text, text, text, boolean, bytea, interval, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_local_invite(uuid, text, text, text, boolean, bytea, interval, timestamptz) TO hagane_app;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_local_invite_make(eid uuid, p_login text, p_name text, p_email text, p_owner boolean,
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
-- +goose StatementEnd

DROP FUNCTION hagane_local_owner_accounts(uuid, uuid);
DROP FUNCTION hagane_local_break_glass(uuid, uuid);
DROP FUNCTION hagane_local_has_idp(uuid);
DELETE FROM security_notices WHERE passkey_event IN ('local_break_glass', 'local_idp_added');
ALTER TABLE security_notices DROP CONSTRAINT security_notices_passkey_event_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_passkey_event_check
  CHECK (passkey_event IN ('', 'registered', 'removed', 'reset', 'approval', 'local_reset', 'local_reset_owner',
                           'local_recovery_used', 'local_recovery_used_owner', 'local_failures'));
