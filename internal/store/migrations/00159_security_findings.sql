-- +goose Up
-- Security signals, slice 3 (docs/design/security-signals.md §4, §5):
--   - freezing: a principal, a credential or an SSH key frozen for the
--     whole enterprise (columns on each), or a principal or credential
--     frozen in one org (org_freezes). hagane_authenticate says so, and
--     the server answers 403 frozen; gitdb is told at once;
--   - findings, raised by the detector (a worker, actor hagane), and the
--     owners' decisions on them;
--   - each enterprise's settings for the built-in rules (mode, thresholds,
--     exclusions), and the values dismissing a first_seen finding makes
--     known;
--   - notices: whom a finding or an appeal tells, for their security page
--     and email;
--   - appeals: one message from a frozen person to the owners.
-- Every table has row-level security and no policies: the app reaches them
-- only through the functions below.

-- --- freezing ---

ALTER TABLE principals
  ADD COLUMN frozen_at      timestamptz,
  ADD COLUMN frozen_by      uuid REFERENCES principals ON DELETE SET NULL,
  ADD COLUMN frozen_finding uuid,
  ADD COLUMN frozen_reason  text NOT NULL DEFAULT '' CHECK (length(frozen_reason) <= 1024);
ALTER TABLE credentials
  ADD COLUMN frozen_at      timestamptz,
  ADD COLUMN frozen_by      uuid REFERENCES principals ON DELETE SET NULL,
  ADD COLUMN frozen_finding uuid,
  ADD COLUMN frozen_reason  text NOT NULL DEFAULT '' CHECK (length(frozen_reason) <= 1024);
ALTER TABLE user_ssh_keys
  ADD COLUMN frozen_at      timestamptz,
  ADD COLUMN frozen_by      uuid REFERENCES principals ON DELETE SET NULL,
  ADD COLUMN frozen_finding uuid,
  ADD COLUMN frozen_reason  text NOT NULL DEFAULT '' CHECK (length(frozen_reason) <= 1024);
CREATE INDEX principals_frozen ON principals (enterprise_id) WHERE frozen_at IS NOT NULL;

-- A freeze in one org: of the principal (credential_id NULL), or of one of
-- its credentials. Its owners make and lift them; enterprise owners lift
-- them too.
CREATE TABLE org_freezes (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  org_id        uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  principal_id  uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  credential_id uuid REFERENCES credentials ON DELETE CASCADE,
  frozen_at     timestamptz NOT NULL,
  frozen_by     uuid REFERENCES principals ON DELETE SET NULL,
  finding_id    uuid,
  reason        text NOT NULL DEFAULT '' CHECK (length(reason) <= 1024)
);
CREATE UNIQUE INDEX org_freezes_one ON org_freezes (org_id, principal_id, coalesce(credential_id, '00000000-0000-0000-0000-000000000000'));
CREATE INDEX org_freezes_principal ON org_freezes (principal_id);
ALTER TABLE org_freezes ENABLE ROW LEVEL SECURITY;

-- --- findings ---

CREATE TABLE security_findings (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  -- When every signal is in one org, so its owners see the finding too.
  org_id        uuid REFERENCES orgs ON DELETE SET NULL,
  rule_id       text NOT NULL CHECK (length(rule_id) <= 128),
  severity      text NOT NULL CHECK (severity IN ('low', 'medium', 'high', 'critical')),
  -- What the rule counted by: credential:<id>, principal:<id>, address:<ip>...
  group_key     text NOT NULL CHECK (length(group_key) <= 256),
  -- The rule's mode when it was raised: notify, or enforce.
  mode          text NOT NULL CHECK (mode IN ('notify', 'enforce')),
  principal_id  uuid REFERENCES principals ON DELETE SET NULL,
  credential_id uuid REFERENCES credentials ON DELETE SET NULL,
  run           text NOT NULL DEFAULT '',
  source_ip     text NOT NULL DEFAULT '',
  first_at      timestamptz NOT NULL,
  last_at       timestamptz NOT NULL,
  count         bigint NOT NULL DEFAULT 1,
  -- {"signals": [ids, at most 100], "summary": {...}}
  evidence      jsonb NOT NULL DEFAULT '{}',
  -- What was done: notified, froze_credential, froze_principal, throttled.
  response      text NOT NULL DEFAULT 'notified',
  state         text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'dismissed', 'confirmed', 'resolved')),
  decided_by    uuid REFERENCES principals ON DELETE SET NULL,
  decided_at    timestamptz,
  note          text NOT NULL DEFAULT '' CHECK (length(note) <= 4096)
);
CREATE INDEX security_findings_list ON security_findings (enterprise_id, last_at DESC, id DESC);
CREATE INDEX security_findings_group ON security_findings (enterprise_id, rule_id, group_key, last_at DESC);
CREATE INDEX security_findings_org ON security_findings (org_id, last_at DESC) WHERE org_id IS NOT NULL;
CREATE INDEX security_findings_principal ON security_findings (principal_id, last_at DESC) WHERE principal_id IS NOT NULL;
ALTER TABLE security_findings ENABLE ROW LEVEL SECURITY;

-- An enterprise's settings for a built-in rule. NULL: the rule's default.
CREATE TABLE security_rule_settings (
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  rule_id       text NOT NULL CHECK (length(rule_id) <= 128),
  mode          text CHECK (mode IN ('off', 'notify', 'enforce')),
  -- One per limit of the rule, in its order; NULL keeps them all.
  thresholds    integer[],
  -- Principals it never fires for (a mirror bot, a backup job).
  exclusions    uuid[] NOT NULL DEFAULT '{}',
  updated_at    timestamptz NOT NULL,
  updated_by    uuid REFERENCES principals ON DELETE SET NULL,
  PRIMARY KEY (enterprise_id, rule_id)
);
ALTER TABLE security_rule_settings ENABLE ROW LEVEL SECURITY;

-- Values a first_seen rule takes as known for a group: those a dismissed
-- finding was about.
CREATE TABLE security_baselines (
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  rule_id       text NOT NULL,
  group_key     text NOT NULL,
  value         text NOT NULL,
  finding_id    uuid REFERENCES security_findings ON DELETE SET NULL,
  added_at      timestamptz NOT NULL,
  PRIMARY KEY (enterprise_id, rule_id, group_key, value)
);
ALTER TABLE security_baselines ENABLE ROW LEVEL SECURITY;

-- An appeal: a frozen person's one message to the owners, per freeze.
CREATE TABLE security_appeals (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  principal_id  uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  -- The freeze it's about, by when it began.
  frozen_at     timestamptz NOT NULL,
  message       text NOT NULL CHECK (length(message) BETWEEN 1 AND 4096),
  at            timestamptz NOT NULL,
  UNIQUE (principal_id, frozen_at)
);
ALTER TABLE security_appeals ENABLE ROW LEVEL SECURITY;

-- Whom a finding or an appeal tells: owners, the person it's about, an
-- agent's human. A high or critical finding's notices, and an appeal's, go
-- by email too (email due, then sent), whatever the person's settings for
-- threads: what they say is only that there is one, and where to look.
CREATE TABLE security_notices (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  principal_id uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  finding_id   uuid REFERENCES security_findings ON DELETE CASCADE,
  appeal_id    uuid REFERENCES security_appeals ON DELETE CASCADE,
  reason       text NOT NULL CHECK (reason IN ('owner', 'subject', 'human', 'appeal')),
  at           timestamptz NOT NULL,
  read_at      timestamptz,
  email        text NOT NULL DEFAULT 'none' CHECK (email IN ('none', 'due', 'sent')),
  CHECK ((finding_id IS NULL) <> (appeal_id IS NULL))
);
CREATE UNIQUE INDEX security_notices_finding ON security_notices (principal_id, finding_id) WHERE finding_id IS NOT NULL;
CREATE UNIQUE INDEX security_notices_appeal ON security_notices (principal_id, appeal_id) WHERE appeal_id IS NOT NULL;
CREATE INDEX security_notices_inbox ON security_notices (principal_id, at DESC);
CREATE INDEX security_notices_email ON security_notices (at) WHERE email = 'due';
ALTER TABLE security_notices ENABLE ROW LEVEL SECURITY;

-- --- authentication ---

-- +goose StatementBegin
-- A frozen credential or principal still authenticates, so the server can
-- say why it's refused (403 frozen) rather than 401: frozen is what is
-- frozen (credential, principal, or human for an agent whose person is),
-- and frozen_reason why.
DROP FUNCTION hagane_authenticate(bytea, timestamptz);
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

-- +goose StatementBegin
-- Whether principal p, or its credential c, is frozen in org oid (an
-- agent: or its person).
CREATE FUNCTION hagane_org_frozen(p uuid, c uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p IS NOT NULL AND oid IS NOT NULL AND EXISTS (
    SELECT 1 FROM org_freezes f
    WHERE f.org_id = oid
      AND (f.principal_id = p OR f.principal_id = (SELECT pr.on_behalf_of FROM principals pr WHERE pr.id = p))
      AND (f.credential_id IS NULL OR f.credential_id = c))
$$;
-- +goose StatementEnd

-- An org freeze is one more condition of an org's, as its sign-on and IP
-- allowlist are (00145), and '!frozen' the reason.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_sso_satisfied(p uuid, c uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT o.sso_provider_id IS NULL OR pr.id IS NULL OR pr.kind = 'bot' OR CASE
      WHEN pr.kind = 'user' AND cr.kind = 'session' THEN cr.provider_id IS NOT DISTINCT FROM o.sso_provider_id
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_sso_unmet(p uuid, c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN hagane_sso_satisfied(p, c, oid) THEN ''
    WHEN hagane_org_frozen(p, c, oid) THEN '!frozen'
    WHEN NOT hagane_ip_allows(oid, hagane_client_ip())
         AND NOT EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL) THEN '!ip'
    WHEN hagane_token_policy_unmet(c, oid) <> '' THEN '!token:' || hagane_token_policy_unmet(c, oid)
    ELSE coalesce((SELECT ip.slug FROM orgs o JOIN identity_providers ip ON ip.id = o.sso_provider_id WHERE o.id = oid), '') END
$$;
-- +goose StatementEnd

-- --- git ---

-- +goose StatementBegin
-- hagane_gitdb_check_from (00117), and whether gitdb principal gp is
-- frozen: in the enterprise (it, or an agent's person), or in the repo's
-- org. A frozen principal may do nothing, not even read a public repo, as
-- over the API.
DROP FUNCTION hagane_gitdb_check_from(bigint, bigint, inet);
CREATE FUNCTION hagane_gitdb_check_from(gp bigint, grid bigint, ip inet,
  OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[], OUT ip_refused boolean, OUT frozen boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  rid uuid;
  oid uuid;
  pid uuid;
BEGIN
  SELECT c.known, c.kind, c.default_branch, c.perms INTO known, kind, default_branch, perms FROM hagane_gitdb_check(gp, grid) c;
  ip_refused := false;
  frozen := false;
  SELECT r.id, r.org_id INTO rid, oid FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF gp <> 0 THEN
    SELECT pr.id, (pr.frozen_at IS NOT NULL OR h.frozen_at IS NOT NULL) INTO pid, frozen
    FROM principals pr LEFT JOIN principals h ON h.id = pr.on_behalf_of WHERE pr.gitdb_id = gp;
    frozen := coalesce(frozen, false) OR hagane_org_frozen(pid, NULL, oid);
    IF frozen THEN
      perms := '{}';
      RETURN;
    END IF;
  END IF;
  IF ip IS NULL OR gp = 0 OR EXISTS (SELECT 1 FROM enterprises e JOIN principals pr ON pr.id = e.actions_bot WHERE pr.gitdb_id = gp) THEN
    RETURN;
  END IF;
  IF oid IS NOT NULL AND NOT hagane_ip_allows(oid, ip) THEN
    perms := coalesce(hagane_visibility_repo_perms(NULL, rid), '{}');
    ip_refused := true;
  END IF;
END $$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION hagane_gitdb_check_from(bigint, bigint, inet) TO hagane_app;

-- +goose StatementBegin
-- hagane_gitdb_ssh_key (00108), with 'frozen' for a person's key that is.
CREATE OR REPLACE FUNCTION hagane_gitdb_ssh_key(cred bigint, gp bigint, grid bigint,
  OUT kind text, OUT write boolean, OUT repo_ok boolean, OUT default_branch text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  fz timestamptz;
BEGIN
  kind := ''; write := false; repo_ok := false; default_branch := '';
  SELECT k.frozen_at INTO fz FROM user_ssh_keys k JOIN principals p ON p.id = k.principal_id
  WHERE k.gitdb_id = cred AND k.deleted_at IS NULL AND p.gitdb_id = gp AND p.deleted_at IS NULL;
  IF FOUND THEN
    kind := CASE WHEN fz IS NULL THEN 'user' ELSE 'frozen' END;
    RETURN;
  END IF;
  SELECT 'deploy', d.write, r.gitdb_id IS NOT DISTINCT FROM grid, r.default_branch
    INTO kind, write, repo_ok, default_branch
  FROM deploy_keys d JOIN repos r ON r.id = d.repo_id AND r.deleted_at IS NULL
  WHERE d.gitdb_id = cred AND d.deleted_at IS NULL;
  IF NOT FOUND THEN
    kind := ''; write := false; repo_ok := false; default_branch := '';
  END IF;
END $$;
-- +goose StatementEnd

-- gitdb drops its cached answers for a principal at once when it, or one
-- of its keys, is frozen or thawed (the principals case of
-- hagane_authz_notify covers its agents).
CREATE TRIGGER principals_frozen_authz AFTER UPDATE OF frozen_at ON principals
  FOR EACH ROW WHEN (OLD.frozen_at IS DISTINCT FROM NEW.frozen_at) EXECUTE FUNCTION hagane_authz_notify();
CREATE TRIGGER user_ssh_keys_frozen_authz AFTER UPDATE OF frozen_at ON user_ssh_keys
  FOR EACH ROW WHEN (OLD.frozen_at IS DISTINCT FROM NEW.frozen_at) EXECUTE FUNCTION hagane_ssh_key_authz();

-- +goose StatementBegin
CREATE FUNCTION hagane_org_freezes_authz() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ps bigint[];
BEGIN
  SELECT array_agg(DISTINCT pr.gitdb_id) INTO ps FROM principals pr
  WHERE pr.gitdb_id IS NOT NULL AND (pr.id IN (OLD.principal_id, NEW.principal_id)
    OR pr.on_behalf_of IN (OLD.principal_id, NEW.principal_id));
  IF ps IS NOT NULL THEN
    PERFORM pg_notify('hagane_authz', json_build_object('principals', ps, 'repos', '{}'::bigint[])::text);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER org_freezes_authz AFTER INSERT OR DELETE ON org_freezes
  FOR EACH ROW EXECUTE FUNCTION hagane_org_freezes_authz();

-- --- the detector (a worker) ---

-- +goose StatementBegin
-- Every enterprise's rule settings, for the detector.
CREATE FUNCTION hagane_security_rule_settings_all()
RETURNS TABLE (enterprise_id uuid, rule_id text, mode text, thresholds integer[], exclusions uuid[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT s.enterprise_id, s.rule_id, s.mode, s.thresholds, s.exclusions FROM security_rule_settings s;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The principals no rule fires for: each enterprise's actions bot, which
-- acts for workflow runs (bounded by them).
CREATE FUNCTION hagane_security_exempt() RETURNS TABLE (enterprise_id uuid, principal_id uuid)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT e.id, e.actions_bot FROM enterprises e WHERE e.actions_bot IS NOT NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Whether value is known for a first_seen rule's group: a dismissed
-- finding made it so.
CREATE FUNCTION hagane_security_baseline(eid uuid, rule text, gkey text, value_ text) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN EXISTS (SELECT 1 FROM security_baselines b WHERE b.enterprise_id = eid AND b.rule_id = rule
                 AND b.group_key = gkey AND b.value = value_);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- What the detector needs of a credential: its kind, whether it's a job's
-- token, and when it was made (for a first_seen rule's learning period).
CREATE FUNCTION hagane_security_credential(cid uuid,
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

-- +goose StatementBegin
-- The detector raises a finding: or, while one for the same rule and group
-- is open (or confirmed) and its last signal is within window, adds to it.
-- A new finding is audited (security.finding.raised, actor hagane) and
-- tells the enterprise's security readers, the org's for an org finding,
-- and the person it's about (an agent's: its person). Returns the
-- finding, and whether it's new.
CREATE FUNCTION hagane_raise_finding(eid uuid, oid uuid, rule text, sev text, gkey text, mode_ text, pid uuid, cid uuid,
  run_ text, ip text, win interval, at_ timestamptz, n bigint, sigs bigint[], summary_ jsonb)
RETURNS TABLE (id uuid, raised boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  fid uuid;
  subject uuid;
  kind_ text;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT EXISTS (SELECT 1 FROM enterprises e WHERE e.id = eid) THEN
    RETURN; -- signals of an enterprise since removed
  END IF;
  -- Whatever was erased since stays out of the finding.
  IF pid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = pid AND p.enterprise_id = eid) THEN
    pid := NULL;
  END IF;
  IF cid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM credentials c WHERE c.id = cid) THEN
    cid := NULL;
  END IF;
  IF oid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM orgs o WHERE o.id = oid AND o.enterprise_id = eid) THEN
    oid := NULL;
  END IF;
  SELECT f.id INTO fid FROM security_findings f
  WHERE f.enterprise_id = eid AND f.rule_id = rule AND f.group_key = gkey AND f.state IN ('open', 'confirmed')
    AND f.last_at > at_ - win
  ORDER BY f.last_at DESC LIMIT 1 FOR UPDATE;
  IF fid IS NOT NULL THEN
    UPDATE security_findings f SET last_at = greatest(f.last_at, at_), count = greatest(f.count, n),
      evidence = jsonb_build_object('signals', coalesce((
          SELECT jsonb_agg(x ORDER BY x) FROM (
            SELECT DISTINCT x FROM unnest(ARRAY(SELECT jsonb_array_elements_text(coalesce(f.evidence->'signals', '[]'))::bigint) || sigs) x
            ORDER BY x LIMIT 100) s), '[]'),
        'summary', coalesce(summary_, f.evidence->'summary', '{}'))
    WHERE f.id = fid;
    RETURN QUERY SELECT fid, false;
    RETURN;
  END IF;
  INSERT INTO security_findings (enterprise_id, org_id, rule_id, severity, group_key, mode, principal_id, credential_id, run,
    source_ip, first_at, last_at, count, evidence)
  VALUES (eid, oid, rule, sev, gkey, mode_, pid, cid, coalesce(run_, ''), coalesce(ip, ''), at_, at_, n,
    jsonb_build_object('signals', coalesce((SELECT jsonb_agg(x ORDER BY x) FROM (SELECT DISTINCT x FROM unnest(sigs) x ORDER BY x LIMIT 100) s), '[]'),
                       'summary', coalesce(summary_, '{}')))
  RETURNING security_findings.id INTO fid;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (eid, at_, 'security.finding.raised', 'detect', 'hagane', 'bot', 'finding:' || fid,
    jsonb_build_object('rule', rule, 'severity', sev, 'mode', mode_, 'group', gkey, 'count', n,
      'principal', (SELECT p.login FROM principals p WHERE p.id = pid), 'credential_id', cid));
  -- The enterprise's security readers.
  INSERT INTO security_notices (principal_id, finding_id, reason, at, email)
  SELECT m.principal_id, fid, 'owner', at_, CASE WHEN sev IN ('high', 'critical') THEN 'due' ELSE 'none' END FROM enterprise_members m JOIN principals p ON p.id = m.principal_id AND p.deleted_at IS NULL
  WHERE m.enterprise_id = eid AND p.kind = 'user'
    AND 'enterprise.security.read' = ANY(hagane_principal_enterprise_perms(m.principal_id, eid))
  ON CONFLICT DO NOTHING;
  -- The org's, for an org finding.
  IF oid IS NOT NULL THEN
    INSERT INTO security_notices (principal_id, finding_id, reason, at, email)
    SELECT m.principal_id, fid, 'owner', at_, CASE WHEN sev IN ('high', 'critical') THEN 'due' ELSE 'none' END FROM org_members m JOIN principals p ON p.id = m.principal_id AND p.deleted_at IS NULL
    WHERE m.org_id = oid AND p.kind = 'user' AND 'org.security.read' = ANY(hagane_principal_org_perms(m.principal_id, oid))
    ON CONFLICT DO NOTHING;
  END IF;
  -- Whom it's about: a person, or an agent's person.
  IF pid IS NOT NULL THEN
    SELECT p.kind, CASE WHEN p.kind = 'agent' THEN p.on_behalf_of WHEN p.kind = 'user' THEN p.id END
      INTO kind_, subject FROM principals p WHERE p.id = pid;
    IF subject IS NOT NULL THEN
      INSERT INTO security_notices (principal_id, finding_id, reason, at, email)
      VALUES (subject, fid, CASE WHEN kind_ = 'agent' THEN 'human' ELSE 'subject' END, at_,
        CASE WHEN sev IN ('high', 'critical') THEN 'due' ELSE 'none' END)
      ON CONFLICT DO NOTHING;
    END IF;
  END IF;
  RETURN QUERY SELECT fid, true;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- An enforcing rule's freeze, for finding fid: of a credential
-- ('credential': key, a session's, token's or SSH key's id) or of the
-- finding's principal ('principal'), unless that is already frozen or
-- exempt (a job's token; the enterprise's actions bot). The finding's
-- response says what was done. Returns it: '' for nothing.
CREATE FUNCTION hagane_finding_freeze(fid uuid, target text, key uuid, at_ timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f security_findings;
  done text := '';
  why text;
  what text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO f FROM security_findings x WHERE x.id = fid FOR UPDATE;
  IF NOT FOUND OR f.state NOT IN ('open', 'confirmed') THEN
    RETURN '';
  END IF;
  why := 'Frozen by the ' || f.rule_id || ' rule.';
  IF target = 'credential' AND key IS NOT NULL THEN
    UPDATE credentials c SET frozen_at = at_, frozen_finding = fid, frozen_reason = why, frozen_by = NULL
    FROM principals p
    WHERE c.id = key AND p.id = c.principal_id AND p.enterprise_id = f.enterprise_id
      AND c.frozen_at IS NULL AND c.revoked_at IS NULL AND c.task_id IS NULL;
    IF FOUND THEN
      done := 'froze_credential';
      what := 'credential:' || key;
    ELSE
      UPDATE user_ssh_keys k SET frozen_at = at_, frozen_finding = fid, frozen_reason = why, frozen_by = NULL
      FROM principals p
      WHERE k.id = key AND p.id = k.principal_id AND p.enterprise_id = f.enterprise_id
        AND k.frozen_at IS NULL AND k.deleted_at IS NULL;
      IF FOUND THEN
        done := 'froze_credential';
        what := 'ssh_key:' || key;
      END IF;
    END IF;
  ELSIF target = 'principal' AND f.principal_id IS NOT NULL THEN
    UPDATE principals p SET frozen_at = at_, frozen_finding = fid, frozen_reason = why, frozen_by = NULL
    WHERE p.id = f.principal_id AND p.frozen_at IS NULL AND p.deleted_at IS NULL
      AND NOT EXISTS (SELECT 1 FROM enterprises e WHERE e.actions_bot = p.id);
    IF FOUND THEN
      done := 'froze_principal';
      what := 'principal:' || f.principal_id;
    END IF;
  END IF;
  IF done <> '' THEN
    UPDATE security_findings x SET response = done WHERE x.id = fid;
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
    VALUES (f.enterprise_id, at_, 'security.frozen', 'detect', 'hagane', 'bot', what,
      jsonb_build_object('finding', fid, 'rule', f.rule_id, 'principal', (SELECT p.login FROM principals p WHERE p.id = f.principal_id)));
  END IF;
  RETURN done;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The detector's other responses, recorded on the finding: throttled.
CREATE FUNCTION hagane_finding_response(fid uuid, response_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE security_findings f SET response = response_ WHERE f.id = fid AND f.response = 'notified';
END $$;
-- +goose StatementEnd

-- --- owners ---

-- +goose StatementBegin
-- Whether the caller holds perm in scope: an enterprise (oid NULL, the
-- caller's own) or org oid.
CREATE FUNCTION hagane_security_may(oid uuid, perm text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN oid IS NULL
    THEN perm = ANY(coalesce(hagane_principal_enterprise_perms(hagane_current_principal(), hagane_current_enterprise()), '{}'))
    ELSE EXISTS (SELECT 1 FROM orgs o CROSS JOIN LATERAL hagane_authorize_org(o.login) a
                 WHERE o.id = oid AND o.enterprise_id = hagane_current_enterprise() AND perm = ANY(a.effective)) END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Findings, newest first, for the enterprise's security readers (oid
-- NULL) or org oid's (only the org's findings). Filters: state, rule, and
-- the principal it's about; '' or NULL for any. Before: a cursor.
CREATE FUNCTION hagane_security_findings(oid uuid, state_ text, rule text, pid uuid, before_at timestamptz, before_id uuid, lim int)
RETURNS SETOF security_findings
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.read' ELSE 'org.security.read' END) THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT f.* FROM security_findings f
  WHERE f.enterprise_id = hagane_current_enterprise() AND (oid IS NULL OR f.org_id = oid)
    AND (state_ = '' OR f.state = state_) AND (rule = '' OR f.rule_id = rule) AND (pid IS NULL OR f.principal_id = pid)
    AND (before_at IS NULL OR (f.last_at, f.id) < (before_at, before_id))
  ORDER BY f.last_at DESC, f.id DESC LIMIT least(lim, 500);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- One finding, for scope oid's security readers.
CREATE FUNCTION hagane_security_finding(oid uuid, fid uuid) RETURNS SETOF security_findings
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.read' ELSE 'org.security.read' END) THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT f.* FROM security_findings f
  WHERE f.id = fid AND f.enterprise_id = hagane_current_enterprise() AND (oid IS NULL OR f.org_id = oid);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The caller's own findings: about them, or about their agents.
CREATE FUNCTION hagane_my_security_findings(before_at timestamptz, before_id uuid, lim int)
RETURNS SETOF security_findings
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT f.* FROM security_findings f JOIN principals p ON p.id = f.principal_id
  WHERE (p.id = hagane_current_principal() OR p.on_behalf_of = hagane_current_principal())
    AND (before_at IS NULL OR (f.last_at, f.id) < (before_at, before_id))
  ORDER BY f.last_at DESC, f.id DESC LIMIT least(lim, 500)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- An owner's decision on finding fid: dismissed, confirmed or resolved.
-- '' when done; 'not_found'; 'state' when its state doesn't allow it (a
-- dismissed or resolved finding is decided). Dismissing a first_seen
-- finding makes its value known for its group (baseline, from the
-- evidence's summary).
CREATE FUNCTION hagane_decide_finding(oid uuid, fid uuid, next_ text, note_ text, at_ timestamptz)
RETURNS TABLE (result text, rule_id text, was text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f security_findings;
BEGIN
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.write' ELSE 'org.security.write' END) THEN
    RETURN QUERY SELECT 'not_found'::text, ''::text, ''::text;
    RETURN;
  END IF;
  SELECT * INTO f FROM security_findings x WHERE x.id = fid AND x.enterprise_id = hagane_current_enterprise()
    AND (oid IS NULL OR x.org_id = oid) FOR UPDATE;
  IF NOT FOUND THEN
    RETURN QUERY SELECT 'not_found'::text, ''::text, ''::text;
    RETURN;
  END IF;
  IF f.state IN ('dismissed', 'resolved') OR (f.state = 'confirmed' AND next_ <> 'resolved') OR next_ NOT IN ('dismissed', 'confirmed', 'resolved') THEN
    RETURN QUERY SELECT 'state'::text, f.rule_id, f.state;
    RETURN;
  END IF;
  UPDATE security_findings x SET state = next_, decided_by = hagane_current_principal(), decided_at = at_, note = coalesce(note_, '')
  WHERE x.id = fid;
  IF next_ = 'dismissed' AND f.evidence->'summary' ? 'baseline' THEN
    INSERT INTO security_baselines (enterprise_id, rule_id, group_key, value, finding_id, added_at)
    VALUES (f.enterprise_id, f.rule_id, f.group_key, f.evidence->'summary'->>'baseline', fid, at_)
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN QUERY SELECT ''::text, f.rule_id, f.state;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The enterprise's rule settings, for its security readers.
CREATE FUNCTION hagane_security_rule_settings()
RETURNS TABLE (rule_id text, mode text, thresholds integer[], exclusions text[], updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_security_may(NULL, 'enterprise.security.read') THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT s.rule_id, s.mode, s.thresholds,
    ARRAY(SELECT p.login FROM principals p WHERE p.id = ANY(s.exclusions) ORDER BY lower(p.login)), s.updated_at
  FROM security_rule_settings s WHERE s.enterprise_id = hagane_current_enterprise();
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Sets the enterprise's settings for a rule: NULL leaves one as it is;
-- clear_ resets thresholds to the rule's own. Exclusions are logins of the
-- enterprise's principals. '' when done, 'forbidden', or 'unknown:<login>'.
CREATE FUNCTION hagane_set_security_rule(rule text, mode_ text, thresholds_ integer[], clear_ boolean, exclusions_ text[], at_ timestamptz)
RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  ids uuid[];
  missing text;
BEGIN
  IF NOT hagane_security_may(NULL, 'enterprise.security.write') THEN
    RETURN 'forbidden';
  END IF;
  IF exclusions_ IS NOT NULL THEN
    SELECT l INTO missing FROM unnest(exclusions_) l
    WHERE NOT EXISTS (SELECT 1 FROM principals p WHERE lower(p.login) = lower(l) AND p.enterprise_id = eid AND p.deleted_at IS NULL)
    LIMIT 1;
    IF missing IS NOT NULL THEN
      RETURN 'unknown:' || missing;
    END IF;
    ids := ARRAY(SELECT p.id FROM principals p WHERE lower(p.login) IN (SELECT lower(l) FROM unnest(exclusions_) l)
                 AND p.enterprise_id = eid AND p.deleted_at IS NULL);
  END IF;
  INSERT INTO security_rule_settings (enterprise_id, rule_id, mode, thresholds, exclusions, updated_at, updated_by)
  VALUES (eid, rule, mode_, CASE WHEN clear_ THEN NULL ELSE thresholds_ END, coalesce(ids, '{}'), at_, hagane_current_principal())
  ON CONFLICT (enterprise_id, rule_id) DO UPDATE SET
    mode = coalesce(mode_, security_rule_settings.mode),
    thresholds = CASE WHEN clear_ THEN NULL ELSE coalesce(thresholds_, security_rule_settings.thresholds) END,
    exclusions = coalesce(ids, security_rule_settings.exclusions),
    updated_at = at_, updated_by = hagane_current_principal();
  RETURN '';
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A member's credentials, for scope oid's security readers (NULL: the
-- enterprise's, who see all of them). An org's see only a member of the
-- org, and only what reaches it: sessions and SSH keys, and tokens not
-- confined to other orgs' repos. Kind: session, token or ssh_key, after
-- a first row of kind member for the member.
CREATE FUNCTION hagane_member_credentials(oid uuid, login_ text)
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
  SELECT true, k.id, 'ssh_key'::text, k.title, k.created_at, NULL::timestamptz, NULL::timestamptz, k.frozen_at, k.frozen_reason, false
  FROM user_ssh_keys k WHERE k.principal_id = pid AND k.deleted_at IS NULL
  ) AS x (f, i, k, n, ca, lu, ea, fa, fr, ofz)
  ORDER BY x.k = 'member' DESC, x.ca DESC;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Freezes (freeze_ true) or thaws a member of the caller's scope, or one
-- of their credentials (cid; an SSH key's id too): in the enterprise for
-- its security writers (oid NULL), or in org oid for its own. Thawing in
-- the enterprise also lifts the member's org freezes. A finding the
-- freeze came from moves to state_ (resolved or dismissed) on thawing.
-- Returns '' when done, 'not_found', or 'unchanged' when it already was;
-- and the principal's id, and the finding moved, for the audit record.
CREATE FUNCTION hagane_set_frozen(oid uuid, login_ text, cid uuid, freeze_ boolean, reason_ text, state_ text, at_ timestamptz)
RETURNS TABLE (result text, principal_id uuid, finding_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pid uuid;
  me uuid := hagane_current_principal();
  fid uuid;
  n int := 0;
BEGIN
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.write' ELSE 'org.security.write' END) THEN
    RETURN QUERY SELECT 'not_found'::text, NULL::uuid, NULL::uuid;
    RETURN;
  END IF;
  SELECT p.id INTO pid FROM principals p WHERE lower(p.login) = lower(login_) AND p.enterprise_id = hagane_current_enterprise()
    AND p.deleted_at IS NULL AND (oid IS NULL OR EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = oid AND m.principal_id = p.id));
  IF pid IS NULL THEN
    RETURN QUERY SELECT 'not_found'::text, NULL::uuid, NULL::uuid;
    RETURN;
  END IF;
  IF cid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM credentials c WHERE c.id = cid AND c.principal_id = pid AND c.revoked_at IS NULL)
     AND NOT (oid IS NULL AND EXISTS (SELECT 1 FROM user_ssh_keys k WHERE k.id = cid AND k.principal_id = pid AND k.deleted_at IS NULL)) THEN
    RETURN QUERY SELECT 'not_found'::text, NULL::uuid, NULL::uuid;
    RETURN;
  END IF;
  IF oid IS NOT NULL THEN
    IF freeze_ THEN
      INSERT INTO org_freezes (enterprise_id, org_id, principal_id, credential_id, frozen_at, frozen_by, reason)
      VALUES (hagane_current_enterprise(), oid, pid, cid, at_, me, coalesce(reason_, ''))
      ON CONFLICT DO NOTHING;
      GET DIAGNOSTICS n = ROW_COUNT;
    ELSE
      DELETE FROM org_freezes f WHERE f.org_id = oid AND f.principal_id = pid AND f.credential_id IS NOT DISTINCT FROM cid
      RETURNING f.finding_id INTO fid;
      GET DIAGNOSTICS n = ROW_COUNT;
    END IF;
  ELSIF cid IS NOT NULL THEN
    IF freeze_ THEN
      UPDATE credentials c SET frozen_at = at_, frozen_by = me, frozen_reason = coalesce(reason_, ''), frozen_finding = NULL
      WHERE c.id = cid AND c.frozen_at IS NULL;
      GET DIAGNOSTICS n = ROW_COUNT;
      IF n = 0 THEN
        UPDATE user_ssh_keys k SET frozen_at = at_, frozen_by = me, frozen_reason = coalesce(reason_, ''), frozen_finding = NULL
        WHERE k.id = cid AND k.frozen_at IS NULL;
        GET DIAGNOSTICS n = ROW_COUNT;
      END IF;
    ELSE
      UPDATE credentials c SET frozen_at = NULL, frozen_by = NULL, frozen_reason = '', frozen_finding = NULL
      WHERE c.id = cid AND c.frozen_at IS NOT NULL
      RETURNING (SELECT x.frozen_finding FROM credentials x WHERE x.id = cid) INTO fid;
      GET DIAGNOSTICS n = ROW_COUNT;
      IF n = 0 THEN
        UPDATE user_ssh_keys k SET frozen_at = NULL, frozen_by = NULL, frozen_reason = '', frozen_finding = NULL
        WHERE k.id = cid AND k.frozen_at IS NOT NULL
        RETURNING (SELECT x.frozen_finding FROM user_ssh_keys x WHERE x.id = cid) INTO fid;
        GET DIAGNOSTICS n = ROW_COUNT;
      END IF;
    END IF;
  ELSE
    IF freeze_ THEN
      UPDATE principals p SET frozen_at = at_, frozen_by = me, frozen_reason = coalesce(reason_, ''), frozen_finding = NULL
      WHERE p.id = pid AND p.frozen_at IS NULL AND p.id <> me;
      GET DIAGNOSTICS n = ROW_COUNT;
    ELSE
      UPDATE principals p SET frozen_at = NULL, frozen_by = NULL, frozen_reason = '', frozen_finding = NULL
      WHERE p.id = pid AND p.frozen_at IS NOT NULL
      RETURNING (SELECT x.frozen_finding FROM principals x WHERE x.id = pid) INTO fid;
      GET DIAGNOSTICS n = ROW_COUNT;
      DELETE FROM org_freezes f WHERE f.principal_id = pid AND f.credential_id IS NULL;
      IF n = 0 AND FOUND THEN
        n := 1;
      END IF;
    END IF;
  END IF;
  IF n = 0 THEN
    RETURN QUERY SELECT 'unchanged'::text, pid, NULL::uuid;
    RETURN;
  END IF;
  IF fid IS NOT NULL AND NOT freeze_ THEN
    UPDATE security_findings f SET state = coalesce(nullif(state_, ''), 'resolved'), decided_by = me, decided_at = at_
    WHERE f.id = fid AND f.state IN ('open', 'confirmed');
  END IF;
  RETURN QUERY SELECT ''::text, pid, fid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Revokes a member's session or token, or deletes their SSH key, for
-- scope oid's security writers (NULL: the enterprise's). An org's may
-- only what reaches the org (as hagane_member_credentials lists). '' when
-- done, or 'not_found'; and the kind, for the audit record.
CREATE FUNCTION hagane_revoke_member_credential(oid uuid, login_ text, cid uuid, at_ timestamptz)
RETURNS TABLE (result text, kind text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  k text;
BEGIN
  SELECT c.kind INTO k FROM hagane_member_credentials(oid, login_) c WHERE c.found AND c.id = cid AND c.kind <> 'member';
  IF k IS NULL THEN
    RETURN QUERY SELECT 'not_found'::text, ''::text;
    RETURN;
  END IF;
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.write' ELSE 'org.security.write' END) THEN
    RETURN QUERY SELECT 'not_found'::text, ''::text;
    RETURN;
  END IF;
  IF k = 'ssh_key' THEN
    UPDATE user_ssh_keys x SET deleted_at = at_ WHERE x.id = cid AND x.deleted_at IS NULL;
  ELSE
    UPDATE credentials x SET revoked_at = at_ WHERE x.id = cid AND x.revoked_at IS NULL;
  END IF;
  RETURN QUERY SELECT ''::text, k;
END $$;
-- +goose StatementEnd

-- --- the person ---

-- +goose StatementBegin
-- The caller's freezes: in the enterprise (scope ''), and in orgs (scope
-- the org's login); credential_id for a credential's.
CREATE FUNCTION hagane_my_freezes()
RETURNS TABLE (scope text, credential_id uuid, frozen_at timestamptz, reason text, appealed boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT ''::text, NULL::uuid, p.frozen_at, p.frozen_reason,
    EXISTS (SELECT 1 FROM security_appeals a WHERE a.principal_id = p.id AND a.frozen_at = p.frozen_at)
  FROM principals p WHERE p.id = hagane_current_principal() AND p.frozen_at IS NOT NULL
  UNION ALL
  SELECT ''::text, c.id, c.frozen_at, c.frozen_reason,
    EXISTS (SELECT 1 FROM security_appeals a WHERE a.principal_id = c.principal_id AND a.frozen_at = c.frozen_at)
  FROM credentials c WHERE c.principal_id = hagane_current_principal() AND c.frozen_at IS NOT NULL AND c.revoked_at IS NULL
  UNION ALL
  SELECT ''::text, k.id, k.frozen_at, k.frozen_reason,
    EXISTS (SELECT 1 FROM security_appeals a WHERE a.principal_id = k.principal_id AND a.frozen_at = k.frozen_at)
  FROM user_ssh_keys k WHERE k.principal_id = hagane_current_principal() AND k.frozen_at IS NOT NULL AND k.deleted_at IS NULL
  UNION ALL
  SELECT o.login, f.credential_id, f.frozen_at, f.reason,
    EXISTS (SELECT 1 FROM security_appeals a WHERE a.principal_id = f.principal_id AND a.frozen_at = f.frozen_at)
  FROM org_freezes f JOIN orgs o ON o.id = f.org_id WHERE f.principal_id = hagane_current_principal()
  ORDER BY 3 DESC
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The caller's appeal of their newest freeze, to whoever may lift it: the
-- enterprise's security writers, and for an org freeze the org's too.
-- '' when sent; 'not_frozen'; 'appealed' when this freeze has one.
CREATE FUNCTION hagane_security_appeal(message_ text, at_ timestamptz) RETURNS TABLE (result text, appeal_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  eid uuid := hagane_current_enterprise();
  fz timestamptz;
  org_ text;
  aid uuid;
BEGIN
  SELECT f.frozen_at, f.scope INTO fz, org_ FROM hagane_my_freezes() f ORDER BY f.frozen_at DESC LIMIT 1;
  IF fz IS NULL THEN
    RETURN QUERY SELECT 'not_frozen'::text, NULL::uuid;
    RETURN;
  END IF;
  INSERT INTO security_appeals (enterprise_id, principal_id, frozen_at, message, at)
  VALUES (eid, me, fz, message_, at_) ON CONFLICT DO NOTHING RETURNING id INTO aid;
  IF aid IS NULL THEN
    RETURN QUERY SELECT 'appealed'::text, NULL::uuid;
    RETURN;
  END IF;
  INSERT INTO security_notices (principal_id, appeal_id, reason, at, email)
  SELECT m.principal_id, aid, 'appeal', at_, 'due' FROM enterprise_members m JOIN principals p ON p.id = m.principal_id AND p.deleted_at IS NULL
  WHERE m.enterprise_id = eid AND p.kind = 'user' AND m.principal_id <> me
    AND 'enterprise.security.write' = ANY(hagane_principal_enterprise_perms(m.principal_id, eid))
  ON CONFLICT DO NOTHING;
  IF org_ <> '' THEN
    INSERT INTO security_notices (principal_id, appeal_id, reason, at, email)
    SELECT m.principal_id, aid, 'appeal', at_, 'due' FROM orgs o JOIN org_members m ON m.org_id = o.id
      JOIN principals p ON p.id = m.principal_id AND p.deleted_at IS NULL
    WHERE o.login = org_ AND o.enterprise_id = eid AND p.kind = 'user' AND m.principal_id <> me
      AND 'org.security.write' = ANY(hagane_principal_org_perms(m.principal_id, o.id))
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN QUERY SELECT ''::text, aid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The caller's notices, newest first.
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
-- +goose StatementEnd

-- +goose StatementBegin
-- Notices due by email, oldest first, for the email worker: whom, at what
-- address (none: it's dropped), and what about.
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
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_security_notices_sent(ids uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE security_notices SET email = 'sent' WHERE id = ANY(ids);
END $$;
-- +goose StatementEnd

GRANT EXECUTE ON FUNCTION hagane_org_frozen(uuid, uuid, uuid), hagane_security_rule_settings_all(), hagane_security_exempt(),
  hagane_security_baseline(uuid, text, text, text), hagane_security_credential(uuid),
  hagane_raise_finding(uuid, uuid, text, text, text, text, uuid, uuid, text, text, interval, timestamptz, bigint, bigint[], jsonb),
  hagane_finding_freeze(uuid, text, uuid, timestamptz), hagane_finding_response(uuid, text), hagane_security_may(uuid, text),
  hagane_security_findings(uuid, text, text, uuid, timestamptz, uuid, int), hagane_security_finding(uuid, uuid), hagane_my_security_findings(timestamptz, uuid, int),
  hagane_decide_finding(uuid, uuid, text, text, timestamptz), hagane_security_rule_settings(),
  hagane_set_security_rule(text, text, integer[], boolean, text[], timestamptz), hagane_member_credentials(uuid, text),
  hagane_set_frozen(uuid, text, uuid, boolean, text, text, timestamptz), hagane_revoke_member_credential(uuid, text, uuid, timestamptz),
  hagane_my_freezes(), hagane_security_appeal(text, timestamptz), hagane_my_security_notices(int),
  hagane_security_notices_due(int), hagane_security_notices_sent(uuid[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_security_notices_sent(uuid[]);
DROP FUNCTION hagane_security_notices_due(int);
DROP FUNCTION hagane_my_security_notices(int);
DROP FUNCTION hagane_security_appeal(text, timestamptz);
DROP FUNCTION hagane_my_freezes();
DROP FUNCTION hagane_revoke_member_credential(uuid, text, uuid, timestamptz);
DROP FUNCTION hagane_set_frozen(uuid, text, uuid, boolean, text, text, timestamptz);
DROP FUNCTION hagane_member_credentials(uuid, text);
DROP FUNCTION hagane_set_security_rule(text, text, integer[], boolean, text[], timestamptz);
DROP FUNCTION hagane_security_rule_settings();
DROP FUNCTION hagane_decide_finding(uuid, uuid, text, text, timestamptz);
DROP FUNCTION hagane_my_security_findings(timestamptz, uuid, int);
DROP FUNCTION hagane_security_finding(uuid, uuid);
DROP FUNCTION hagane_security_findings(uuid, text, text, uuid, timestamptz, uuid, int);
DROP FUNCTION hagane_security_may(uuid, text);
DROP FUNCTION hagane_finding_response(uuid, text);
DROP FUNCTION hagane_finding_freeze(uuid, text, uuid, timestamptz);
DROP FUNCTION hagane_raise_finding(uuid, uuid, text, text, text, text, uuid, uuid, text, text, interval, timestamptz, bigint, bigint[], jsonb);
DROP FUNCTION hagane_security_credential(uuid);
DROP FUNCTION hagane_security_baseline(uuid, text, text, text);
DROP FUNCTION hagane_security_exempt();
DROP FUNCTION hagane_security_rule_settings_all();
DROP TRIGGER org_freezes_authz ON org_freezes;
DROP FUNCTION hagane_org_freezes_authz();
DROP TRIGGER user_ssh_keys_frozen_authz ON user_ssh_keys;
DROP TRIGGER principals_frozen_authz ON principals;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_gitdb_ssh_key(cred bigint, gp bigint, grid bigint,
  OUT kind text, OUT write boolean, OUT repo_ok boolean, OUT default_branch text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  kind := ''; write := false; repo_ok := false; default_branch := '';
  IF EXISTS (SELECT 1 FROM user_ssh_keys k JOIN principals p ON p.id = k.principal_id
             WHERE k.gitdb_id = cred AND k.deleted_at IS NULL AND p.gitdb_id = gp AND p.deleted_at IS NULL) THEN
    kind := 'user';
    RETURN;
  END IF;
  SELECT 'deploy', d.write, r.gitdb_id IS NOT DISTINCT FROM grid, r.default_branch
    INTO kind, write, repo_ok, default_branch
  FROM deploy_keys d JOIN repos r ON r.id = d.repo_id AND r.deleted_at IS NULL
  WHERE d.gitdb_id = cred AND d.deleted_at IS NULL;
  IF NOT FOUND THEN
    kind := ''; write := false; repo_ok := false; default_branch := '';
  END IF;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_gitdb_check_from(bigint, bigint, inet);
-- +goose StatementBegin
CREATE FUNCTION hagane_gitdb_check_from(gp bigint, grid bigint, ip inet,
  OUT known boolean, OUT kind text, OUT default_branch text, OUT perms text[], OUT ip_refused boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  rid uuid;
  oid uuid;
BEGIN
  SELECT c.known, c.kind, c.default_branch, c.perms INTO known, kind, default_branch, perms FROM hagane_gitdb_check(gp, grid) c;
  ip_refused := false;
  IF ip IS NULL OR gp = 0 OR EXISTS (SELECT 1 FROM enterprises e JOIN principals pr ON pr.id = e.actions_bot WHERE pr.gitdb_id = gp) THEN
    RETURN;
  END IF;
  SELECT r.id, r.org_id INTO rid, oid FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
  IF oid IS NOT NULL AND NOT hagane_ip_allows(oid, ip) THEN
    perms := coalesce(hagane_visibility_repo_perms(NULL, rid), '{}');
    ip_refused := true;
  END IF;
END $$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION hagane_gitdb_check_from(bigint, bigint, inet) TO hagane_app;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_sso_unmet(p uuid, c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN hagane_sso_satisfied(p, c, oid) THEN ''
    WHEN NOT hagane_ip_allows(oid, hagane_client_ip())
         AND NOT EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL) THEN '!ip'
    WHEN hagane_token_policy_unmet(c, oid) <> '' THEN '!token:' || hagane_token_policy_unmet(c, oid)
    ELSE coalesce((SELECT ip.slug FROM orgs o JOIN identity_providers ip ON ip.id = o.sso_provider_id WHERE o.id = oid), '') END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_sso_satisfied(p uuid, c uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT o.sso_provider_id IS NULL OR pr.id IS NULL OR pr.kind = 'bot' OR CASE
      WHEN pr.kind = 'user' AND cr.kind = 'session' THEN cr.provider_id IS NOT DISTINCT FROM o.sso_provider_id
      ELSE EXISTS (SELECT 1 FROM external_identities x JOIN identity_providers ip ON ip.id = x.provider_id
                   WHERE x.provider_id = o.sso_provider_id AND ip.disabled_at IS NULL
                     AND x.principal_id = coalesce(pr.on_behalf_of, pr.id)) END
    FROM orgs o LEFT JOIN principals pr ON pr.id = p LEFT JOIN credentials cr ON cr.id = c
    WHERE o.id = oid), true)
  AND (hagane_ip_allows(oid, hagane_client_ip())
       OR EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.task_id IS NOT NULL))
  AND hagane_token_policy_unmet(c, oid) = ''
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_org_frozen(uuid, uuid, uuid);

DROP FUNCTION hagane_authenticate(bytea, timestamptz);
-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;

DROP TABLE security_notices;
DROP TABLE security_appeals;
DROP TABLE security_baselines;
DROP TABLE security_rule_settings;
DROP TABLE security_findings;
DROP TABLE org_freezes;
DROP INDEX principals_frozen;
ALTER TABLE user_ssh_keys DROP COLUMN frozen_reason, DROP COLUMN frozen_finding, DROP COLUMN frozen_by, DROP COLUMN frozen_at;
ALTER TABLE credentials DROP COLUMN frozen_reason, DROP COLUMN frozen_finding, DROP COLUMN frozen_by, DROP COLUMN frozen_at;
ALTER TABLE principals DROP COLUMN frozen_reason, DROP COLUMN frozen_finding, DROP COLUMN frozen_by, DROP COLUMN frozen_at;
