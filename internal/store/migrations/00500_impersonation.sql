-- +goose Up
-- Admin impersonation (docs/design/impersonation-and-abuse.md): an admin's
-- browser session views Hagane as one of the enterprise's people, for a
-- reason and a while. It runs under a session credential of its own for
-- the person, whose permissions are what its mode allows; its secret is
-- never handed out. Times are the server's clock, as a session's are.
CREATE TABLE impersonations (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id       uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  admin_id            uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  subject_id          uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  -- The admin's session it's bound to, and the credential it runs under.
  admin_credential_id uuid NOT NULL REFERENCES credentials(id) ON DELETE CASCADE,
  credential_id       uuid NOT NULL UNIQUE REFERENCES credentials(id) ON DELETE CASCADE,
  mode                text NOT NULL CHECK (mode IN ('read', 'act')),
  reason              text NOT NULL CHECK (length(btrim(reason)) BETWEEN 20 AND 2000),
  started_at          timestamptz NOT NULL,
  ends_at             timestamptz NOT NULL,
  ended_at            timestamptz,
  ended_by            uuid REFERENCES principals(id) ON DELETE SET NULL,
  CHECK (admin_id <> subject_id),
  CHECK (ends_at > started_at AND ends_at <= started_at + interval '60 minutes'),
  CHECK (ended_at IS NULL OR ended_at >= started_at)
);
CREATE INDEX impersonations_session ON impersonations (admin_credential_id) WHERE ended_at IS NULL;
CREATE INDEX impersonations_admin ON impersonations (admin_id) WHERE ended_at IS NULL;
CREATE INDEX impersonations_enterprise ON impersonations (enterprise_id, started_at DESC);
CREATE INDEX impersonations_subject ON impersonations (subject_id);

-- Read by the enterprise's readers of impersonations, by the admin and by
-- the person. Written only through the functions below.
ALTER TABLE impersonations ENABLE ROW LEVEL SECURITY;
CREATE POLICY impersonations_read ON impersonations FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise() AND (admin_id = hagane_current_principal()
    OR subject_id = hagane_current_principal()
    OR 'enterprise.impersonation.read' = ANY(hagane_request_enterprise_perms(enterprise_id))));
GRANT SELECT ON impersonations TO hagane_app;

-- The person is told by a security notice, and an email.
ALTER TABLE security_notices ADD COLUMN impersonation_id uuid REFERENCES impersonations(id) ON DELETE CASCADE;
ALTER TABLE security_notices DROP CONSTRAINT security_notices_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_check CHECK (num_nonnulls(finding_id, appeal_id, impersonation_id) = 1);
ALTER TABLE security_notices DROP CONSTRAINT security_notices_reason_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_reason_check
  CHECK (reason IN ('owner', 'subject', 'human', 'appeal', 'impersonation'));
CREATE UNIQUE INDEX security_notices_impersonation ON security_notices (principal_id, impersonation_id) WHERE impersonation_id IS NOT NULL;

-- +goose StatementBegin
-- Start an impersonation as the request's principal, from its session:
-- of person login_, in mode_ ('read' or 'act'), for minutes, at at_. perms
-- is what the server's catalogue lets the mode reach (never credentials,
-- tokens, keys or security settings); this keeps from it, whatever it
-- says, every enterprise permission but the members' reads, and every
-- write while read-only.
CREATE FUNCTION hagane_impersonation_start(login_ text, mode_ text, why text, minutes int, perms text[], at_ timestamptz)
RETURNS impersonations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  eid uuid := hagane_current_enterprise();
  mine credentials;
  who principals;
  allowed text[];
  cid uuid;
  i impersonations;
BEGIN
  IF eid IS NULL OR NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = me AND p.kind = 'user' AND p.deleted_at IS NULL)
     OR NOT 'enterprise.impersonation.write' = ANY(hagane_request_enterprise_perms(eid))
     OR (mode_ = 'act' AND NOT 'enterprise.impersonation.act' = ANY(hagane_request_enterprise_perms(eid))) THEN
    RAISE EXCEPTION 'only a person with enterprise.impersonation.write (and .act to act) impersonates' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT c.* INTO mine FROM credentials c WHERE c.id = hagane_current_credential() AND c.principal_id = me
    AND c.kind = 'session' AND c.revoked_at IS NULL;
  IF NOT FOUND OR EXISTS (SELECT 1 FROM impersonations x WHERE x.credential_id = mine.id) THEN
    RAISE EXCEPTION 'an impersonation starts from your own browser session' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF mode_ IS NULL OR mode_ NOT IN ('read', 'act') THEN
    RAISE EXCEPTION 'mode is read or act' USING ERRCODE = 'check_violation';
  END IF;
  IF minutes IS NULL OR minutes < 1 OR minutes > 60 THEN
    RAISE EXCEPTION 'an impersonation lasts 1 to 60 minutes' USING ERRCODE = 'check_violation';
  END IF;
  SELECT p.* INTO who FROM principals p WHERE p.enterprise_id = eid AND lower(p.login) = lower(login_)
    AND p.kind = 'user' AND p.deleted_at IS NULL;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such person' USING ERRCODE = 'no_data_found';
  END IF;
  IF who.id = me THEN
    RAISE EXCEPTION 'you are yourself already' USING ERRCODE = 'check_violation', CONSTRAINT = 'impersonation_self';
  END IF;
  IF who.frozen_at IS NOT NULL THEN
    RAISE EXCEPTION 'a frozen person is not impersonated' USING ERRCODE = 'check_violation', CONSTRAINT = 'impersonation_frozen';
  END IF;
  IF 'enterprise.impersonation.write' = ANY(hagane_principal_enterprise_perms(who.id, eid)) THEN
    RAISE EXCEPTION 'an admin who impersonates is not impersonated' USING ERRCODE = 'check_violation',
      CONSTRAINT = 'impersonation_admin';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('impersonation:' || me::text, 0));
  IF EXISTS (SELECT 1 FROM impersonations x WHERE x.admin_id = me AND x.ended_at IS NULL AND x.ends_at > at_) THEN
    RAISE EXCEPTION 'an impersonation of yours is active' USING ERRCODE = 'unique_violation',
      CONSTRAINT = 'impersonations_one_active';
  END IF;
  SELECT coalesce(array_agg(DISTINCT p ORDER BY p), '{}') INTO allowed FROM unnest(perms) p
  WHERE (p NOT LIKE 'enterprise.%' OR p IN ('enterprise.roles.read', 'enterprise.properties.read', 'enterprise.bots.read'))
    AND (mode_ = 'act' OR p LIKE '%.read' OR p LIKE '%.list');
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, created_at, expires_at, provider_id, last_used_at)
  VALUES (who.id, 'session', sha256(convert_to(gen_random_uuid()::text || gen_random_uuid()::text || clock_timestamp()::text, 'UTF8')),
    allowed, at_, at_ + make_interval(mins => minutes), mine.provider_id, at_)
  RETURNING id INTO cid;
  INSERT INTO impersonations (enterprise_id, admin_id, subject_id, admin_credential_id, credential_id, mode, reason, started_at, ends_at)
  VALUES (eid, me, who.id, mine.id, cid, mode_, btrim(why), at_, at_ + make_interval(mins => minutes))
  RETURNING * INTO i;
  INSERT INTO security_notices (principal_id, impersonation_id, reason, at, email)
  VALUES (who.id, i.id, 'impersonation', at_, 'due');
  RETURN i;
END $$;

-- End impersonation iid at at_: its admin, the impersonation's own
-- request, or another with enterprise.impersonation.write. Ending one that
-- has ended is no change.
CREATE FUNCTION hagane_impersonation_end(iid uuid, at_ timestamptz) RETURNS impersonations
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); i impersonations; by_ uuid;
BEGIN
  SELECT x.* INTO i FROM impersonations x WHERE x.id = iid AND x.enterprise_id = hagane_current_enterprise() FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such impersonation' USING ERRCODE = 'no_data_found';
  END IF;
  IF i.credential_id IS NOT DISTINCT FROM hagane_current_credential() THEN
    by_ := i.admin_id;
  ELSIF i.admin_id = me OR 'enterprise.impersonation.write' = ANY(hagane_request_enterprise_perms(i.enterprise_id)) THEN
    by_ := me;
  ELSE
    RAISE EXCEPTION 'only its admin, or another with enterprise.impersonation.write, ends an impersonation'
      USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF i.ended_at IS NOT NULL OR i.ends_at <= at_ THEN
    RETURN i;
  END IF;
  UPDATE impersonations SET ended_at = at_, ended_by = by_ WHERE id = iid RETURNING * INTO i;
  UPDATE credentials SET revoked_at = at_ WHERE id = i.credential_id AND revoked_at IS NULL;
  RETURN i;
END $$;

-- The active impersonation of the admin session cred at at_, if any, and
-- the person it runs as, for the server's session authentication (no
-- request transaction yet).
CREATE FUNCTION hagane_impersonation_for(cred uuid, at_ timestamptz)
RETURNS TABLE (impersonation_id uuid, mode text, reason text, ends_at timestamptz, admin_id uuid, admin_login text,
               credential_id uuid, permissions text[], principal_id uuid, login text, enterprise_id uuid, gitdb_user text,
               frozen text, frozen_reason text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT i.id, i.mode, i.reason, i.ends_at, a.id, a.login, c.id, c.permissions, p.id, p.login, p.enterprise_id,
    CASE WHEN p.gitdb_id IS NOT NULL THEN lower(p.login) ELSE '' END,
    CASE WHEN c.frozen_at IS NOT NULL THEN 'credential' WHEN p.frozen_at IS NOT NULL THEN 'principal' ELSE '' END,
    CASE WHEN c.frozen_at IS NOT NULL THEN c.frozen_reason WHEN p.frozen_at IS NOT NULL THEN p.frozen_reason ELSE '' END
  FROM impersonations i
  JOIN credentials c ON c.id = i.credential_id AND c.revoked_at IS NULL AND c.expires_at > at_
  JOIN principals p ON p.id = i.subject_id AND p.deleted_at IS NULL
  JOIN principals a ON a.id = i.admin_id AND a.deleted_at IS NULL AND a.frozen_at IS NULL
  WHERE i.admin_credential_id = cred AND i.ended_at IS NULL AND i.ends_at > at_ AND i.started_at <= at_
  ORDER BY i.started_at DESC LIMIT 1
$$;

-- 00124's, but not an impersonation's credential: its person learns of it
-- from the security notice, and doesn't end it from here.
CREATE OR REPLACE FUNCTION hagane_sessions(at timestamptz)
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
    AND NOT EXISTS (SELECT 1 FROM impersonations i WHERE i.credential_id = c.id)
$$;
-- +goose StatementEnd

DROP FUNCTION hagane_my_security_notices(int);
DROP FUNCTION hagane_security_notices_due(int);

-- +goose StatementBegin
-- 00159's, with an impersonation's notice: who, in what mode, why, and
-- until when.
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

-- 00159's, with an impersonation's admin as appeal_login: who it was.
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

REVOKE ALL ON FUNCTION hagane_impersonation_start(text, text, text, int, text[], timestamptz), hagane_impersonation_end(uuid, timestamptz),
  hagane_impersonation_for(uuid, timestamptz), hagane_my_security_notices(int), hagane_security_notices_due(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_impersonation_start(text, text, text, int, text[], timestamptz), hagane_impersonation_end(uuid, timestamptz),
  hagane_impersonation_for(uuid, timestamptz), hagane_my_security_notices(int), hagane_security_notices_due(int) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_my_security_notices(int);
DROP FUNCTION hagane_security_notices_due(int);
-- +goose StatementBegin
CREATE FUNCTION hagane_my_security_notices(lim int)
RETURNS TABLE (id uuid, finding_id uuid, appeal_id uuid, reason text, at timestamptz, read_at timestamptz,
               rule_id text, severity text, appeal_login text, appeal_message text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT n.id, n.finding_id, n.appeal_id, n.reason, n.at, n.read_at, coalesce(f.rule_id, ''), coalesce(f.severity, ''),
    coalesce(ap.login, ''), coalesce(a.message, '')
  FROM security_notices n LEFT JOIN security_findings f ON f.id = n.finding_id
  LEFT JOIN security_appeals a ON a.id = n.appeal_id LEFT JOIN principals ap ON ap.id = a.principal_id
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
    p.login, n.reason, n.finding_id, coalesce(f.rule_id, ''), coalesce(f.severity, ''), coalesce(ap.login, ''), n.at
  FROM security_notices n JOIN principals p ON p.id = n.principal_id
  LEFT JOIN security_findings f ON f.id = n.finding_id
  LEFT JOIN security_appeals a ON a.id = n.appeal_id LEFT JOIN principals ap ON ap.id = a.principal_id
  WHERE n.email = 'due'
  ORDER BY n.at LIMIT lim
  FOR UPDATE OF n SKIP LOCKED;
END $$;

CREATE OR REPLACE FUNCTION hagane_sessions(at timestamptz)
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_my_security_notices(int), hagane_security_notices_due(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_my_security_notices(int), hagane_security_notices_due(int) TO hagane_app;
DROP FUNCTION hagane_impersonation_for(uuid, timestamptz);
DROP FUNCTION hagane_impersonation_end(uuid, timestamptz);
DROP FUNCTION hagane_impersonation_start(text, text, text, int, text[], timestamptz);
DELETE FROM security_notices WHERE impersonation_id IS NOT NULL;
DROP INDEX security_notices_impersonation;
ALTER TABLE security_notices DROP CONSTRAINT security_notices_reason_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_reason_check CHECK (reason IN ('owner', 'subject', 'human', 'appeal'));
ALTER TABLE security_notices DROP CONSTRAINT security_notices_check;
ALTER TABLE security_notices ADD CONSTRAINT security_notices_check CHECK ((finding_id IS NULL) <> (appeal_id IS NULL));
ALTER TABLE security_notices DROP COLUMN impersonation_id;
DELETE FROM credentials c USING impersonations i WHERE i.credential_id = c.id;
DROP TABLE impersonations;
