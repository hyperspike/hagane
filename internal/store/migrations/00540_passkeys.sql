-- +goose Up
-- Passkeys as a second factor for admins (docs/design/passkey-admin-approval.md).
--
-- passkeys are WebAuthn credentials people register in Hagane itself,
-- beside their IdP sign-in: their own rows only, read by owners through
-- the functions below. passkey_checks are the challenges: a registration's
-- (kind register) or a gated request's (kind check), bound to the session
-- that was asked, the operation and the request's digest; with the
-- two-person rule a check waits for a second admin's decision. The policy
-- is per enterprise. Security notices tell people of their passkeys'
-- changes, and approvers of requests waiting on them.

CREATE TABLE passkeys (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  principal_id  uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  name          text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
  -- The WebAuthn credential id, and go-webauthn's credential record
  -- (public key, flags, sign count, transports, AAGUID).
  credential_id bytea NOT NULL UNIQUE,
  record        jsonb NOT NULL,
  synced        boolean NOT NULL DEFAULT false,
  created_at    timestamptz NOT NULL,
  last_used_at  timestamptz
);
CREATE INDEX passkeys_principal ON passkeys (principal_id, created_at);
ALTER TABLE passkeys ENABLE ROW LEVEL SECURITY;
CREATE POLICY passkeys_own ON passkeys FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal() AND enterprise_id = hagane_current_enterprise())
  WITH CHECK (principal_id = hagane_current_principal() AND enterprise_id = hagane_current_enterprise()
    AND EXISTS (SELECT 1 FROM principals p WHERE p.id = principal_id AND p.kind = 'user' AND p.deleted_at IS NULL));
GRANT SELECT, INSERT, UPDATE, DELETE ON passkeys TO hagane_app;

CREATE TABLE passkey_checks (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id  uuid NOT NULL REFERENCES enterprises,
  principal_id   uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  -- The session that was asked: only it may answer and use the check.
  credential_id  uuid NOT NULL REFERENCES credentials ON DELETE CASCADE,
  kind           text NOT NULL CHECK (kind IN ('register', 'check')),
  operation      text NOT NULL DEFAULT '',
  method         text NOT NULL DEFAULT '',
  path           text NOT NULL DEFAULT '',
  request_digest text NOT NULL DEFAULT '',
  -- What an approver is shown: the request's body, secrets masked.
  body           jsonb,
  -- What an approver must hold, and on what (two-person only).
  permission     text NOT NULL DEFAULT '',
  resource_kind  text NOT NULL DEFAULT '' CHECK (resource_kind IN ('', 'enterprise', 'org')),
  resource_id    uuid,
  session_data   jsonb NOT NULL,
  two_person     boolean NOT NULL DEFAULT false,
  -- open: asked; answered: the passkey answered (usable); pending: answered,
  -- waiting on a second admin; approved, rejected; used.
  state          text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'answered', 'pending', 'approved', 'rejected', 'used')),
  created_at     timestamptz NOT NULL,
  expires_at     timestamptz NOT NULL,
  answered_at    timestamptz,
  passkey_id     uuid REFERENCES passkeys ON DELETE SET NULL,
  decided_by     uuid REFERENCES principals ON DELETE SET NULL,
  decided_at     timestamptz,
  decided_passkey uuid,
  reason         text NOT NULL DEFAULT '',
  used_at        timestamptz,
  CHECK (NOT two_person OR (resource_kind <> '' AND resource_id IS NOT NULL AND permission <> ''))
);
CREATE INDEX passkey_checks_principal ON passkey_checks (principal_id, created_at DESC);
CREATE INDEX passkey_checks_pending ON passkey_checks (enterprise_id, expires_at) WHERE state = 'pending';
ALTER TABLE passkey_checks ENABLE ROW LEVEL SECURITY;
CREATE POLICY passkey_checks_own ON passkey_checks FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal() AND enterprise_id = hagane_current_enterprise())
  WITH CHECK (principal_id = hagane_current_principal() AND enterprise_id = hagane_current_enterprise()
    AND credential_id = hagane_current_credential()
    -- Only a decision (the functions below) approves or rejects.
    AND state IN ('open', 'answered', 'pending', 'used'));
GRANT SELECT, INSERT, UPDATE ON passkey_checks TO hagane_app;

CREATE TABLE passkey_policies (
  enterprise_id  uuid PRIMARY KEY REFERENCES enterprises,
  mode           text NOT NULL DEFAULT 'off' CHECK (mode IN ('off', 'required')),
  grace_days     integer NOT NULL DEFAULT 14 CHECK (grace_days BETWEEN 0 AND 90),
  two_person     boolean NOT NULL DEFAULT false,
  required_since timestamptz,
  updated_at     timestamptz NOT NULL,
  CHECK (NOT two_person OR mode = 'required'),
  CHECK ((mode = 'required') = (required_since IS NOT NULL))
);
ALTER TABLE passkey_policies ENABLE ROW LEVEL SECURITY;
CREATE POLICY passkey_policies_read ON passkey_policies FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());
CREATE POLICY passkey_policies_write ON passkey_policies FOR ALL TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.passkeys.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)))
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.passkeys.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
GRANT SELECT, INSERT, UPDATE ON passkey_policies TO hagane_app;

-- Security notices about passkeys: one's own (added, removed, reset) and a
-- request waiting on one's approval. They have no finding or appeal.
ALTER TABLE security_notices DROP CONSTRAINT security_notices_reason_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_reason_check
  CHECK (reason IN ('owner', 'subject', 'human', 'appeal', 'impersonation', 'passkey'));
ALTER TABLE security_notices DROP CONSTRAINT security_notices_check;
ALTER TABLE security_notices ADD COLUMN passkey_event text NOT NULL DEFAULT ''
    CHECK (passkey_event IN ('', 'registered', 'removed', 'reset', 'approval')),
  ADD COLUMN actor_login text NOT NULL DEFAULT '',
  ADD COLUMN passkey_check_id uuid REFERENCES passkey_checks ON DELETE CASCADE;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_check
  CHECK (num_nonnulls(finding_id, appeal_id, impersonation_id) = CASE WHEN reason = 'passkey' THEN 0 ELSE 1 END
    AND (reason = 'passkey') = (passkey_event <> ''));
CREATE UNIQUE INDEX security_notices_passkey_check ON security_notices (principal_id, passkey_check_id) WHERE passkey_check_id IS NOT NULL;

-- +goose StatementBegin
-- Whether p is an admin the policy asks a passkey of: an enterprise owner,
-- or an owner of an org.
CREATE FUNCTION hagane_passkey_admin(p uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM enterprise_members em JOIN roles r ON r.id = em.role_id
                 WHERE em.principal_id = p AND r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner')
      OR EXISTS (SELECT 1 FROM org_members m JOIN roles r ON r.id = m.role_id JOIN orgs o ON o.id = m.org_id AND o.deleted_at IS NULL
                 WHERE m.principal_id = p AND r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner')
$$;

-- What the gate needs of the caller: the enterprise's policy, and how many
-- passkeys the caller has.
CREATE FUNCTION hagane_passkey_state()
RETURNS TABLE (mode text, grace_days integer, two_person boolean, required_since timestamptz, passkeys integer, admin boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(pp.mode, 'off'), coalesce(pp.grace_days, 14), coalesce(pp.two_person, false), pp.required_since,
    (SELECT count(*)::int FROM passkeys k WHERE k.principal_id = hagane_current_principal()),
    hagane_passkey_admin(hagane_current_principal())
  FROM (SELECT hagane_current_enterprise() AS eid) e
  LEFT JOIN passkey_policies pp ON pp.enterprise_id = e.eid
$$;

-- A notice to the caller about their own passkeys.
CREATE FUNCTION hagane_passkey_notice(event text, at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO security_notices (principal_id, reason, passkey_event, at, email)
  SELECT p.id, 'passkey', event, at, 'due' FROM principals p
  WHERE p.id = hagane_current_principal() AND p.kind = 'user' AND event IN ('registered', 'removed')
$$;

-- Whether p holds perm on a two-person check's resource.
CREATE FUNCTION hagane_passkey_may_approve(p uuid, kind text, rid uuid, perm text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE kind
    WHEN 'enterprise' THEN perm = ANY(hagane_principal_enterprise_perms(p, rid))
    WHEN 'org' THEN perm = ANY(hagane_principal_org_perms(p, rid))
    ELSE false END
$$;

-- A check that starts waiting on a second admin tells everyone who could
-- approve it.
CREATE FUNCTION hagane_passkey_pending_notice() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.state <> 'pending' OR OLD.state = 'pending' THEN
    RETURN NULL;
  END IF;
  INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, passkey_check_id, at, email)
  SELECT p.id, 'passkey', 'approval', r.login, NEW.id, NEW.answered_at, 'due'
  FROM principals p JOIN principals r ON r.id = NEW.principal_id
  WHERE p.enterprise_id = NEW.enterprise_id AND p.kind = 'user' AND p.deleted_at IS NULL AND p.id <> NEW.principal_id
    AND hagane_passkey_may_approve(p.id, NEW.resource_kind, NEW.resource_id, NEW.permission)
  ON CONFLICT DO NOTHING;
  RETURN NULL;
END $$;

-- A check's binding never changes, and its state moves only forward: a
-- two-person check is used only once approved.
CREATE FUNCTION hagane_passkey_checks_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = public, pg_temp AS $$
BEGIN
  IF (NEW.enterprise_id, NEW.principal_id, NEW.credential_id, NEW.kind, NEW.operation, NEW.method, NEW.path, NEW.request_digest,
      NEW.permission, NEW.resource_kind, NEW.resource_id, NEW.two_person, NEW.created_at)
     IS DISTINCT FROM (OLD.enterprise_id, OLD.principal_id, OLD.credential_id, OLD.kind, OLD.operation, OLD.method, OLD.path,
      OLD.request_digest, OLD.permission, OLD.resource_kind, OLD.resource_id, OLD.two_person, OLD.created_at) THEN
    RAISE EXCEPTION 'a passkey check''s binding is fixed' USING ERRCODE = 'check_violation';
  END IF;
  IF NEW.state IS DISTINCT FROM OLD.state AND NOT (OLD.state, NEW.state, NEW.two_person) IN (
       ('open', 'answered', false), ('open', 'used', false), ('answered', 'used', false),
       ('open', 'pending', true), ('pending', 'approved', true), ('pending', 'rejected', true), ('approved', 'used', true)) THEN
    RAISE EXCEPTION 'a passkey check can''t go from % to %', OLD.state, NEW.state USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER passkey_checks_pending AFTER UPDATE OF state ON passkey_checks
  FOR EACH ROW EXECUTE FUNCTION hagane_passkey_pending_notice();
CREATE TRIGGER passkey_checks_guard BEFORE UPDATE ON passkey_checks
  FOR EACH ROW EXECUTE FUNCTION hagane_passkey_checks_guard();

-- +goose StatementBegin
-- The requests waiting on the caller's approval: others' pending checks in
-- the enterprise, on what the caller holds the permission for.
CREATE FUNCTION hagane_passkey_approvals(at timestamptz)
RETURNS TABLE (id uuid, login text, operation text, method text, path text, body jsonb, answered_at timestamptz, expires_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, p.login, c.operation, c.method, c.path, c.body, c.answered_at, c.expires_at
  FROM passkey_checks c JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  WHERE c.enterprise_id = hagane_current_enterprise() AND c.state = 'pending' AND c.expires_at > at
    AND c.principal_id <> hagane_current_principal()
    AND hagane_passkey_may_approve(hagane_current_principal(), c.resource_kind, c.resource_id, c.permission)
  ORDER BY c.answered_at, c.id
$$;

-- Decides a pending check: approve (approved for 15 minutes) or reject.
-- Returns the requester's login, or NULL when there's no such pending
-- check the caller may decide.
CREATE FUNCTION hagane_passkey_decide(cid uuid, approve boolean, passkey uuid, why text, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  who uuid;
BEGIN
  UPDATE passkey_checks c SET state = CASE WHEN approve THEN 'approved' ELSE 'rejected' END,
    decided_by = hagane_current_principal(), decided_at = at, decided_passkey = passkey, reason = coalesce(why, ''),
    expires_at = CASE WHEN approve THEN at + interval '15 minutes' ELSE c.expires_at END
  WHERE c.id = cid AND c.enterprise_id = hagane_current_enterprise() AND c.state = 'pending' AND c.expires_at > at
    AND c.principal_id <> hagane_current_principal()
    AND hagane_passkey_may_approve(hagane_current_principal(), c.resource_kind, c.resource_id, c.permission)
  RETURNING c.principal_id INTO who;
  IF who IS NULL THEN
    RETURN NULL;
  END IF;
  RETURN (SELECT login FROM principals WHERE id = who);
END $$;

-- The approver of a check the caller holds: login and id ('' and NULL for none).
CREATE FUNCTION hagane_passkey_decider(cid uuid, OUT login text, OUT id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(p.login, ''), p.id FROM passkey_checks c LEFT JOIN principals p ON p.id = c.decided_by
  WHERE c.id = cid AND c.principal_id = hagane_current_principal()
$$;

-- The enterprise's admins, and their passkeys: who the policy asks.
CREATE FUNCTION hagane_passkey_enrolment()
RETURNS TABLE (principal_id uuid, login text, enterprise_owner boolean, org_owner integer, passkeys integer, last_used_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
BEGIN
  IF NOT 'enterprise.passkeys.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RAISE EXCEPTION 'enterprise.passkeys.read' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY
  SELECT p.id, p.login,
    EXISTS (SELECT 1 FROM enterprise_members em JOIN roles r ON r.id = em.role_id
            WHERE em.principal_id = p.id AND r.enterprise_id IS NULL AND r.level = 'enterprise' AND r.name = 'owner'),
    (SELECT count(*)::int FROM org_members m JOIN roles r ON r.id = m.role_id JOIN orgs o ON o.id = m.org_id AND o.deleted_at IS NULL
     WHERE m.principal_id = p.id AND r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'owner'),
    (SELECT count(*)::int FROM passkeys k WHERE k.principal_id = p.id),
    (SELECT max(k.last_used_at) FROM passkeys k WHERE k.principal_id = p.id)
  FROM principals p
  WHERE p.enterprise_id = eid AND p.kind = 'user' AND p.deleted_at IS NULL AND hagane_passkey_admin(p.id)
  ORDER BY lower(p.login);
END $$;

-- A member's passkeys, for an owner: never their keys.
CREATE FUNCTION hagane_member_passkeys(who text)
RETURNS TABLE (id uuid, name text, synced boolean, created_at timestamptz, last_used_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
BEGIN
  IF NOT 'enterprise.passkeys.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RAISE EXCEPTION 'enterprise.passkeys.read' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY
  SELECT k.id, k.name, k.synced, k.created_at, k.last_used_at
  FROM passkeys k JOIN principals p ON p.id = k.principal_id
  WHERE p.enterprise_id = eid AND lower(p.login) = lower(who) AND p.kind = 'user' AND p.deleted_at IS NULL
  ORDER BY k.created_at, k.id;
END $$;

-- Removes all of a member's passkeys, for an owner who isn't them, and
-- tells them. Returns the person and how many; no row when there's no such
-- person (or it's the caller).
CREATE FUNCTION hagane_reset_passkeys(who text, at timestamptz, OUT principal_id uuid, OUT removed integer)
RETURNS SETOF record
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  pid uuid;
  n integer;
BEGIN
  IF NOT 'enterprise.passkeys.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RAISE EXCEPTION 'enterprise.passkeys.write' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT p.id INTO pid FROM principals p
  WHERE p.enterprise_id = eid AND lower(p.login) = lower(who) AND p.kind = 'user' AND p.deleted_at IS NULL;
  IF pid IS NULL OR pid = hagane_current_principal() THEN
    RETURN;
  END IF;
  DELETE FROM passkeys k WHERE k.principal_id = pid;
  GET DIAGNOSTICS n = ROW_COUNT;
  INSERT INTO security_notices (principal_id, reason, passkey_event, actor_login, at, email)
  VALUES (pid, 'passkey', 'reset', coalesce((SELECT login FROM principals WHERE id = hagane_current_principal()), ''), at, 'due');
  principal_id := pid;
  removed := n;
  RETURN NEXT;
END $$;
-- +goose StatementEnd

-- Notices now say what of a passkey happened, and who did it, beside
-- 00500's impersonations.
DROP FUNCTION hagane_my_security_notices(int);
DROP FUNCTION hagane_security_notices_due(int);
-- +goose StatementBegin
CREATE FUNCTION hagane_my_security_notices(lim int)
RETURNS TABLE (id uuid, finding_id uuid, appeal_id uuid, reason text, at timestamptz, read_at timestamptz,
               rule_id text, severity text, appeal_login text, appeal_message text,
               impersonation_id uuid, impersonator_login text, impersonation_mode text, impersonation_reason text,
               impersonation_ends_at timestamptz,
               passkey_event text, actor_login text, passkey_check_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT n.id, n.finding_id, n.appeal_id, n.reason, n.at, n.read_at, coalesce(f.rule_id, ''), coalesce(f.severity, ''),
    coalesce(ap.login, ''), coalesce(a.message, ''),
    n.impersonation_id, coalesce(ia.login, ''), coalesce(i.mode, ''), coalesce(i.reason, ''), coalesce(i.ended_at, i.ends_at),
    n.passkey_event, n.actor_login, n.passkey_check_id
  FROM security_notices n LEFT JOIN security_findings f ON f.id = n.finding_id
  LEFT JOIN security_appeals a ON a.id = n.appeal_id LEFT JOIN principals ap ON ap.id = a.principal_id
  LEFT JOIN impersonations i ON i.id = n.impersonation_id LEFT JOIN principals ia ON ia.id = i.admin_id
  WHERE n.principal_id = hagane_current_principal()
  ORDER BY n.at DESC, n.id DESC LIMIT least(lim, 500)
$$;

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

REVOKE ALL ON FUNCTION hagane_passkey_admin(uuid), hagane_passkey_state(), hagane_passkey_checks_guard(), hagane_passkey_notice(text, timestamptz),
  hagane_passkey_may_approve(uuid, text, uuid, text), hagane_passkey_pending_notice(), hagane_passkey_approvals(timestamptz),
  hagane_passkey_decide(uuid, boolean, uuid, text, timestamptz), hagane_passkey_decider(uuid), hagane_passkey_enrolment(),
  hagane_member_passkeys(text), hagane_reset_passkeys(text, timestamptz),
  hagane_my_security_notices(int), hagane_security_notices_due(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_passkey_state(), hagane_passkey_notice(text, timestamptz), hagane_passkey_approvals(timestamptz),
  hagane_passkey_decide(uuid, boolean, uuid, text, timestamptz), hagane_passkey_decider(uuid), hagane_passkey_enrolment(),
  hagane_member_passkeys(text), hagane_reset_passkeys(text, timestamptz),
  hagane_my_security_notices(int), hagane_security_notices_due(int) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_security_notices_due(int);
DROP FUNCTION hagane_my_security_notices(int);
-- +goose StatementBegin
-- 00500's, with impersonations' notices.
CREATE FUNCTION hagane_my_security_notices(lim int)
RETURNS TABLE (id uuid, finding_id uuid, appeal_id uuid, reason text, at timestamptz, read_at timestamptz,
               rule_id text, severity text, appeal_login text, appeal_message text,
               impersonation_id uuid, impersonator_login text, impersonation_mode text, impersonation_reason text,
               impersonation_ends_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT n.id, n.finding_id, n.appeal_id, n.reason, n.at, n.read_at, coalesce(f.rule_id, ''), coalesce(f.severity, ''),
    coalesce(ap.login, ''), coalesce(a.message, ''),
    n.impersonation_id, coalesce(ia.login, ''), coalesce(i.mode, ''), coalesce(i.reason, ''), coalesce(i.ended_at, i.ends_at)
  FROM security_notices n LEFT JOIN security_findings f ON f.id = n.finding_id
  LEFT JOIN security_appeals a ON a.id = n.appeal_id LEFT JOIN principals ap ON ap.id = a.principal_id
  LEFT JOIN impersonations i ON i.id = n.impersonation_id LEFT JOIN principals ia ON ia.id = i.admin_id
  WHERE n.principal_id = hagane_current_principal()
  ORDER BY n.at DESC, n.id DESC LIMIT least(lim, 500)
$$;

CREATE FUNCTION hagane_security_notices_due(lim int)
RETURNS TABLE (id uuid, address text, login text, reason text, finding_id uuid, rule_id text, severity text,
               appeal_login text, at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.id, CASE WHEN p.deleted_at IS NULL THEN coalesce(hagane_email_address(n.principal_id, f.org_id), '') ELSE '' END,
    p.login, n.reason, n.finding_id, coalesce(f.rule_id, ''), coalesce(f.severity, ''), coalesce(ap.login, ia.login, ''), n.at
  FROM security_notices n JOIN principals p ON p.id = n.principal_id
  LEFT JOIN security_findings f ON f.id = n.finding_id
  LEFT JOIN security_appeals a ON a.id = n.appeal_id LEFT JOIN principals ap ON ap.id = a.principal_id
  LEFT JOIN impersonations i ON i.id = n.impersonation_id LEFT JOIN principals ia ON ia.id = i.admin_id
  WHERE n.email = 'due'
  ORDER BY n.at LIMIT lim
  FOR UPDATE OF n SKIP LOCKED;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_my_security_notices(int), hagane_security_notices_due(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_my_security_notices(int), hagane_security_notices_due(int) TO hagane_app;
DROP FUNCTION hagane_reset_passkeys(text, timestamptz);
DROP FUNCTION hagane_member_passkeys(text);
DROP FUNCTION hagane_passkey_enrolment();
DROP FUNCTION hagane_passkey_decider(uuid);
DROP FUNCTION hagane_passkey_decide(uuid, boolean, uuid, text, timestamptz);
DROP FUNCTION hagane_passkey_approvals(timestamptz);
DROP TRIGGER passkey_checks_guard ON passkey_checks;
DROP FUNCTION hagane_passkey_checks_guard();
DROP TRIGGER passkey_checks_pending ON passkey_checks;
DROP FUNCTION hagane_passkey_pending_notice();
DROP FUNCTION hagane_passkey_may_approve(uuid, text, uuid, text);
DROP FUNCTION hagane_passkey_notice(text, timestamptz);
DROP FUNCTION hagane_passkey_state();
DROP FUNCTION hagane_passkey_admin(uuid);
DELETE FROM security_notices WHERE reason = 'passkey';
DROP INDEX security_notices_passkey_check;
ALTER TABLE security_notices DROP CONSTRAINT security_notices_check;
ALTER TABLE security_notices DROP COLUMN passkey_check_id, DROP COLUMN actor_login, DROP COLUMN passkey_event;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_check CHECK (num_nonnulls(finding_id, appeal_id, impersonation_id) = 1);
ALTER TABLE security_notices DROP CONSTRAINT security_notices_reason_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_reason_check CHECK (reason IN ('owner', 'subject', 'human', 'appeal', 'impersonation'));
DROP TABLE passkey_policies;
DROP TABLE passkey_checks;
DROP TABLE passkeys;
