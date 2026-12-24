-- +goose Up
-- Token approvals (docs/design/token-policy.md): an org whose policy
-- requires it, or whose enterprise's does, lets a person's API token in
-- only once one of its owners has approved that token for it. The request
-- is made when the token names the org at creation, or the first time it's
-- refused there. Bots' and agents' tokens are the org's own, and need none;
-- sessions, job tokens and SVIDs aren't API tokens.

ALTER TABLE orgs ADD COLUMN token_require_approval boolean NOT NULL DEFAULT false;
ALTER TABLE enterprises ADD COLUMN token_require_approval boolean NOT NULL DEFAULT false;

CREATE TABLE token_approvals (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  org_id        uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  credential_id uuid NOT NULL REFERENCES credentials ON DELETE CASCADE,
  state         text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'approved', 'denied', 'revoked')),
  reason        text NOT NULL DEFAULT '' CHECK (length(reason) <= 1024),
  requested_at  timestamptz NOT NULL,
  decided_by    uuid REFERENCES principals ON DELETE SET NULL,
  decided_at    timestamptz,
  UNIQUE (credential_id, org_id)
);
CREATE INDEX token_approvals_org ON token_approvals (org_id, state, requested_at DESC);
ALTER TABLE token_approvals ENABLE ROW LEVEL SECURITY;
-- No policies: the app reads and writes them only through the functions below.

-- +goose StatementBegin
-- Whether credential c needs an approval in org oid that it hasn't got.
CREATE FUNCTION hagane_token_approval_missing(c uuid, oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT (o.token_require_approval OR e.token_require_approval)
       AND cr.kind = 'token' AND cr.task_id IS NULL AND pr.kind = 'user'
       AND NOT EXISTS (SELECT 1 FROM token_approvals a WHERE a.credential_id = c AND a.org_id = oid AND a.state = 'approved')
    FROM credentials cr JOIN principals pr ON pr.id = cr.principal_id, orgs o JOIN enterprises e ON e.id = o.enterprise_id
    WHERE cr.id = c AND o.id = oid), false)
$$;

CREATE OR REPLACE FUNCTION hagane_token_policy_unmet(c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN c IS NULL THEN '' ELSE coalesce((
    SELECT CASE
      WHEN o.token_max_lifetime_days IS NULL AND o.token_allowed_scopes IS NULL AND NOT o.token_require_approval
       AND e.token_max_lifetime_days IS NULL AND e.token_allowed_scopes IS NULL AND NOT e.token_require_approval THEN ''
      ELSE coalesce(nullif(hagane_token_policy_layer(c, e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads), ''),
                    nullif(hagane_token_policy_layer(c, o.token_max_lifetime_days, o.token_allowed_scopes, o.token_policy_workloads), ''),
                    CASE WHEN hagane_token_approval_missing(c, oid) THEN 'approval' ELSE '' END) END
    FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id WHERE o.id = oid), '') END
$$;

DROP FUNCTION hagane_token_policy(text);
CREATE FUNCTION hagane_token_policy(org_login text)
RETURNS TABLE (found boolean, max_lifetime_days integer, allowed_scopes text[], workloads boolean, require_approval boolean,
               ent_max_lifetime_days integer, ent_allowed_scopes text[], ent_workloads boolean, ent_require_approval boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  oid uuid;
BEGIN
  IF org_login <> '' THEN
    SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.tokenpolicy.read' = ANY(a.effective);
    IF oid IS NULL THEN
      RETURN QUERY SELECT false, NULL::integer, NULL::text[], true, false, NULL::integer, NULL::text[], true, false;
      RETURN;
    END IF;
    RETURN QUERY SELECT true, o.token_max_lifetime_days, o.token_allowed_scopes, o.token_policy_workloads, o.token_require_approval,
      e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads, e.token_require_approval
    FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id WHERE o.id = oid;
    RETURN;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                 WHERE e.id = eid AND 'enterprise.tokenpolicy.read' = ANY(a.effective)) THEN
    RETURN QUERY SELECT false, NULL::integer, NULL::text[], true, false, NULL::integer, NULL::text[], true, false;
    RETURN;
  END IF;
  RETURN QUERY SELECT true, e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads, e.token_require_approval,
    e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads, e.token_require_approval
  FROM enterprises e WHERE e.id = eid;
END $$;

DROP FUNCTION hagane_set_token_policy(text, integer, text[], boolean);
CREATE FUNCTION hagane_set_token_policy(org_login text, days integer, scopes text[], workloads boolean, approval boolean) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  oid uuid;
BEGIN
  IF org_login <> '' THEN
    SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.tokenpolicy.write' = ANY(a.effective);
    IF oid IS NULL THEN
      RETURN 'forbidden';
    END IF;
    UPDATE orgs SET token_max_lifetime_days = days, token_allowed_scopes = scopes, token_policy_workloads = workloads,
      token_require_approval = approval WHERE id = oid;
    RETURN '';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                 WHERE e.id = eid AND 'enterprise.tokenpolicy.write' = ANY(a.effective)) THEN
    RETURN 'forbidden';
  END IF;
  UPDATE enterprises SET token_max_lifetime_days = days, token_allowed_scopes = scopes, token_policy_workloads = workloads,
    token_require_approval = approval WHERE id = eid;
  RETURN '';
END $$;

-- A request for credential c in org oid (or repo rid's org), made outside
-- any request transaction, since the request it's for is refused: the
-- request's id and state, made pending when there was none and the org
-- requires one. Nothing when it doesn't, or c isn't a person's token.
CREATE FUNCTION hagane_request_token_approval(c uuid, oid uuid, rid uuid, at timestamptz)
RETURNS TABLE (id uuid, state text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  o uuid := coalesce(oid, (SELECT r.org_id FROM repos r WHERE r.id = rid));
BEGIN
  PERFORM hagane_worker_only();
  IF o IS NULL OR NOT EXISTS (SELECT 1 FROM orgs x JOIN enterprises e ON e.id = x.enterprise_id
                              WHERE x.id = o AND (x.token_require_approval OR e.token_require_approval)) THEN
    RETURN;
  END IF;
  INSERT INTO token_approvals (enterprise_id, org_id, credential_id, requested_at)
  SELECT x.enterprise_id, o, c, at FROM orgs x JOIN credentials cr ON cr.id = c JOIN principals pr ON pr.id = cr.principal_id
  WHERE x.id = o AND cr.kind = 'token' AND cr.task_id IS NULL AND cr.revoked_at IS NULL AND pr.kind = 'user'
    AND pr.enterprise_id = x.enterprise_id
  ON CONFLICT (credential_id, org_id) DO NOTHING;
  RETURN QUERY SELECT a.id, a.state FROM token_approvals a WHERE a.credential_id = c AND a.org_id = o;
END $$;

-- The same, for the caller's own new token naming org_login at creation:
-- 'unknown' for an org that isn't, '' when none is needed.
CREATE FUNCTION hagane_request_token_approval_named(c uuid, org_login text, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  o uuid;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM credentials cr WHERE cr.id = c AND cr.principal_id = hagane_current_principal() AND cr.kind = 'token') THEN
    RETURN 'unknown';
  END IF;
  SELECT x.id INTO o FROM orgs x WHERE lower(x.login) = lower(org_login) AND x.enterprise_id = hagane_current_enterprise()
    AND x.deleted_at IS NULL AND x.personal_principal_id IS NULL;
  IF o IS NULL THEN
    RETURN 'unknown';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM orgs x JOIN enterprises e ON e.id = x.enterprise_id
                 WHERE x.id = o AND (x.token_require_approval OR e.token_require_approval)) THEN
    RETURN '';
  END IF;
  INSERT INTO token_approvals (enterprise_id, org_id, credential_id, requested_at)
  SELECT x.enterprise_id, o, c, at FROM orgs x WHERE x.id = o
  ON CONFLICT (credential_id, org_id) DO NOTHING;
  RETURN 'pending';
END $$;

-- An org's requests, for its owners: state '' for all.
CREATE FUNCTION hagane_token_approvals(org_login text, state_ text)
RETURNS TABLE (found boolean, id uuid, token_id uuid, token_name text, owner_login text, permissions text[], expires_at timestamptz,
               state text, reason text, requested_at timestamptz, decided_by text, decided_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  oid uuid;
BEGIN
  SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.tokenapprovals.read' = ANY(a.effective);
  IF oid IS NULL THEN
    RETURN QUERY SELECT false, NULL::uuid, NULL::uuid, ''::text, ''::text, NULL::text[], NULL::timestamptz, ''::text, ''::text,
      NULL::timestamptz, ''::text, NULL::timestamptz;
    RETURN;
  END IF;
  RETURN QUERY SELECT true, a.id, cr.id, cr.name, p.login, cr.permissions, cr.expires_at, a.state, a.reason, a.requested_at,
    coalesce(d.login, ''), a.decided_at
  FROM token_approvals a JOIN credentials cr ON cr.id = a.credential_id JOIN principals p ON p.id = cr.principal_id
  LEFT JOIN principals d ON d.id = a.decided_by
  WHERE a.org_id = oid AND (state_ = '' OR a.state = state_) AND cr.revoked_at IS NULL
  ORDER BY a.requested_at DESC, a.id
  LIMIT 500;
END $$;

-- An owner's decision on request aid: approve, deny or revoke. '' when
-- done; 'not_found', or 'state' for a decision its state doesn't allow.
-- Returns the token's owner too, for the audit record.
CREATE FUNCTION hagane_decide_token_approval(org_login text, aid uuid, decision text, reason_ text, at timestamptz)
RETURNS TABLE (result text, owner_login text, token_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  oid uuid;
  cur text;
  next_ text := CASE decision WHEN 'approve' THEN 'approved' WHEN 'deny' THEN 'denied' WHEN 'revoke' THEN 'revoked' END;
BEGIN
  SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.tokenapprovals.write' = ANY(a.effective);
  IF oid IS NULL OR next_ IS NULL THEN
    RETURN QUERY SELECT 'not_found'::text, ''::text, NULL::uuid;
    RETURN;
  END IF;
  SELECT a.state INTO cur FROM token_approvals a JOIN credentials cr ON cr.id = a.credential_id
  WHERE a.id = aid AND a.org_id = oid AND cr.revoked_at IS NULL FOR UPDATE OF a;
  IF cur IS NULL THEN
    RETURN QUERY SELECT 'not_found'::text, ''::text, NULL::uuid;
    RETURN;
  END IF;
  IF NOT ((next_ = 'approved' AND cur <> 'approved') OR (next_ = 'denied' AND cur = 'pending') OR (next_ = 'revoked' AND cur = 'approved')) THEN
    RETURN QUERY SELECT 'state'::text, ''::text, NULL::uuid;
    RETURN;
  END IF;
  UPDATE token_approvals a SET state = next_, reason = reason_, decided_by = hagane_current_principal(), decided_at = at WHERE a.id = aid;
  RETURN QUERY SELECT ''::text, p.login, cr.id FROM token_approvals a JOIN credentials cr ON cr.id = a.credential_id
    JOIN principals p ON p.id = cr.principal_id WHERE a.id = aid;
END $$;

-- The caller's own tokens' requests, for their token list.
CREATE FUNCTION hagane_my_token_approvals()
RETURNS TABLE (credential_id uuid, id uuid, org_login text, state text, reason text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.credential_id, a.id, o.login, a.state, a.reason
  FROM token_approvals a JOIN credentials cr ON cr.id = a.credential_id JOIN orgs o ON o.id = a.org_id
  WHERE cr.principal_id = hagane_current_principal()
  ORDER BY lower(o.login)
$$;

-- Leaving an org ends a person's approvals there.
CREATE FUNCTION hagane_token_approvals_left() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE token_approvals a SET state = 'revoked', reason = 'left the organization', decided_at = now()
  FROM credentials cr WHERE cr.id = a.credential_id AND cr.principal_id = OLD.principal_id
    AND a.org_id = OLD.org_id AND a.state = 'approved';
  RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER org_members_token_approvals AFTER DELETE ON org_members
  FOR EACH ROW EXECUTE FUNCTION hagane_token_approvals_left();

REVOKE ALL ON FUNCTION hagane_token_approval_missing(uuid, uuid), hagane_token_policy(text),
  hagane_set_token_policy(text, integer, text[], boolean, boolean), hagane_request_token_approval(uuid, uuid, uuid, timestamptz),
  hagane_request_token_approval_named(uuid, text, timestamptz), hagane_token_approvals(text, text),
  hagane_decide_token_approval(text, uuid, text, text, timestamptz), hagane_my_token_approvals(),
  hagane_token_approvals_left() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_token_policy(text), hagane_set_token_policy(text, integer, text[], boolean, boolean),
  hagane_request_token_approval(uuid, uuid, uuid, timestamptz), hagane_request_token_approval_named(uuid, text, timestamptz),
  hagane_token_approvals(text, text), hagane_decide_token_approval(text, uuid, text, text, timestamptz),
  hagane_my_token_approvals() TO hagane_app;

-- +goose Down
DROP TRIGGER org_members_token_approvals ON org_members;
DROP FUNCTION hagane_token_approvals_left();
DROP FUNCTION hagane_my_token_approvals();
DROP FUNCTION hagane_decide_token_approval(text, uuid, text, text, timestamptz);
DROP FUNCTION hagane_token_approvals(text, text);
DROP FUNCTION hagane_request_token_approval_named(uuid, text, timestamptz);
DROP FUNCTION hagane_request_token_approval(uuid, uuid, uuid, timestamptz);
DROP FUNCTION hagane_set_token_policy(text, integer, text[], boolean, boolean);
DROP FUNCTION hagane_token_policy(text);
-- +goose StatementBegin
CREATE FUNCTION hagane_token_policy(org_login text)
RETURNS TABLE (found boolean, max_lifetime_days integer, allowed_scopes text[], workloads boolean,
               ent_max_lifetime_days integer, ent_allowed_scopes text[], ent_workloads boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  oid uuid;
BEGIN
  IF org_login <> '' THEN
    SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.tokenpolicy.read' = ANY(a.effective);
    IF oid IS NULL THEN
      RETURN QUERY SELECT false, NULL::integer, NULL::text[], true, NULL::integer, NULL::text[], true;
      RETURN;
    END IF;
    RETURN QUERY SELECT true, o.token_max_lifetime_days, o.token_allowed_scopes, o.token_policy_workloads,
      e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads
    FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id WHERE o.id = oid;
    RETURN;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                 WHERE e.id = eid AND 'enterprise.tokenpolicy.read' = ANY(a.effective)) THEN
    RETURN QUERY SELECT false, NULL::integer, NULL::text[], true, NULL::integer, NULL::text[], true;
    RETURN;
  END IF;
  RETURN QUERY SELECT true, e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads,
    e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads
  FROM enterprises e WHERE e.id = eid;
END $$;

CREATE FUNCTION hagane_set_token_policy(org_login text, days integer, scopes text[], workloads boolean) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  oid uuid;
BEGIN
  IF org_login <> '' THEN
    SELECT a.org_id INTO oid FROM hagane_authorize_org(org_login) a WHERE 'org.tokenpolicy.write' = ANY(a.effective);
    IF oid IS NULL THEN
      RETURN 'forbidden';
    END IF;
    UPDATE orgs SET token_max_lifetime_days = days, token_allowed_scopes = scopes, token_policy_workloads = workloads WHERE id = oid;
    RETURN '';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                 WHERE e.id = eid AND 'enterprise.tokenpolicy.write' = ANY(a.effective)) THEN
    RETURN 'forbidden';
  END IF;
  UPDATE enterprises SET token_max_lifetime_days = days, token_allowed_scopes = scopes, token_policy_workloads = workloads WHERE id = eid;
  RETURN '';
END $$;

CREATE OR REPLACE FUNCTION hagane_token_policy_unmet(c uuid, oid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN c IS NULL THEN '' ELSE coalesce((
    SELECT CASE
      WHEN o.token_max_lifetime_days IS NULL AND o.token_allowed_scopes IS NULL
       AND e.token_max_lifetime_days IS NULL AND e.token_allowed_scopes IS NULL THEN ''
      ELSE coalesce(nullif(hagane_token_policy_layer(c, e.token_max_lifetime_days, e.token_allowed_scopes, e.token_policy_workloads), ''),
                    hagane_token_policy_layer(c, o.token_max_lifetime_days, o.token_allowed_scopes, o.token_policy_workloads)) END
    FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id WHERE o.id = oid), '') END
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_token_policy(text), hagane_set_token_policy(text, integer, text[], boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_token_policy(text), hagane_set_token_policy(text, integer, text[], boolean) TO hagane_app;
DROP FUNCTION hagane_token_approval_missing(uuid, uuid);
DROP TABLE token_approvals;
ALTER TABLE enterprises DROP COLUMN token_require_approval;
ALTER TABLE orgs DROP COLUMN token_require_approval;
