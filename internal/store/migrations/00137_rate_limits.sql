-- +goose Up
-- Rate limits' settings (docs/design/token-policy.md). An enterprise's
-- owners change its classes' budgets, and exempt principals of theirs (a
-- mirror bot, an importer). Hagane reads every enterprise's settings at
-- once, outside any request, and keeps them for a minute; a request's
-- budget is then its principal's enterprise's. A principal refused for its
-- budget is in its enterprise's audit log, once an hour.

-- {class: {per_hour, burst}} for user, session, bot and agent; a class
-- left out keeps Hagane's own budget.
ALTER TABLE enterprises ADD COLUMN rate_limits jsonb NOT NULL DEFAULT '{}'
  CHECK (jsonb_typeof(rate_limits) = 'object');

CREATE TABLE rate_limit_exemptions (
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  principal_id  uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (enterprise_id, principal_id)
);
ALTER TABLE rate_limit_exemptions ENABLE ROW LEVEL SECURITY;
-- No policies: the app reads and writes them only through the functions below.

-- +goose StatementBegin
-- The caller's enterprise's settings, when they may read them.
CREATE FUNCTION hagane_rate_limits()
RETURNS TABLE (found boolean, budgets jsonb, logins text[], kinds text[], since timestamptz[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
BEGIN
  IF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                 WHERE e.id = eid AND 'enterprise.ratelimits.read' = ANY(a.effective)) THEN
    RETURN QUERY SELECT false, '{}'::jsonb, '{}'::text[], '{}'::text[], '{}'::timestamptz[];
    RETURN;
  END IF;
  RETURN QUERY SELECT true, (SELECT e.rate_limits FROM enterprises e WHERE e.id = eid),
    coalesce(array_agg(p.login ORDER BY lower(p.login)), '{}'),
    coalesce(array_agg(p.kind ORDER BY lower(p.login)), '{}'),
    coalesce(array_agg(x.created_at ORDER BY lower(p.login)), '{}')
  FROM rate_limit_exemptions x JOIN principals p ON p.id = x.principal_id AND p.deleted_at IS NULL
  WHERE x.enterprise_id = eid;
END $$;

-- Replaces them, for a caller who may: '' when done, 'forbidden', or
-- 'unknown:<login>' for an exemption that isn't a principal of theirs.
-- The budgets are checked by the server before.
CREATE FUNCTION hagane_set_rate_limits(budgets_ jsonb, exempt_ text[]) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  missing text;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                 WHERE e.id = eid AND 'enterprise.ratelimits.write' = ANY(a.effective)) THEN
    RETURN 'forbidden';
  END IF;
  SELECT l INTO missing FROM unnest(exempt_) l
  WHERE NOT EXISTS (SELECT 1 FROM principals p WHERE p.enterprise_id = eid AND p.deleted_at IS NULL AND lower(p.login) = lower(l))
  LIMIT 1;
  IF missing IS NOT NULL THEN
    RETURN 'unknown:' || missing;
  END IF;
  UPDATE enterprises SET rate_limits = budgets_ WHERE id = eid;
  DELETE FROM rate_limit_exemptions x WHERE x.enterprise_id = eid
    AND x.principal_id NOT IN (SELECT p.id FROM principals p WHERE p.enterprise_id = eid AND lower(p.login) = ANY(SELECT lower(l) FROM unnest(exempt_) l));
  INSERT INTO rate_limit_exemptions (enterprise_id, principal_id)
    SELECT eid, p.id FROM principals p
    WHERE p.enterprise_id = eid AND p.deleted_at IS NULL AND lower(p.login) = ANY(SELECT lower(l) FROM unnest(exempt_) l)
  ON CONFLICT DO NOTHING;
  RETURN '';
END $$;

-- Every enterprise's settings, for the limiter: a worker's read, outside
-- any request.
CREATE FUNCTION hagane_rate_limit_settings()
RETURNS TABLE (enterprise_id uuid, budgets jsonb, exempt uuid[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT e.id, e.rate_limits,
    coalesce((SELECT array_agg(x.principal_id) FROM rate_limit_exemptions x WHERE x.enterprise_id = e.id), '{}')
  FROM enterprises e
  WHERE e.rate_limits <> '{}' OR EXISTS (SELECT 1 FROM rate_limit_exemptions x WHERE x.enterprise_id = e.id);
END $$;

-- A principal refused for its budget, in its enterprise's audit log: the
-- limiter writes it, outside any request, the first time in an hour, with
-- how many were refused in the hour before.
CREATE FUNCTION hagane_audit_rate_limited(pid uuid, cid uuid, class_ text, refused bigint, ip text, ua text, now_at timestamptz)
RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login,
                         credential_id, resource, source_ip, user_agent, detail)
  SELECT p.enterprise_id, now_at, 'rate_limit.exceeded', 'rateLimit', p.id, p.login, p.kind, h.id, coalesce(h.login, ''),
         (SELECT c.id FROM credentials c WHERE c.id = cid AND c.principal_id = p.id), 'principal:' || p.id, ip, ua,
         jsonb_build_object('class', class_, 'refused_before', refused)
  FROM principals p LEFT JOIN principals h ON h.id = p.on_behalf_of
  WHERE p.id = pid;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_rate_limits(), hagane_set_rate_limits(jsonb, text[]), hagane_rate_limit_settings(),
  hagane_audit_rate_limited(uuid, uuid, text, bigint, text, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_rate_limits(), hagane_set_rate_limits(jsonb, text[]), hagane_rate_limit_settings(),
  hagane_audit_rate_limited(uuid, uuid, text, bigint, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_audit_rate_limited(uuid, uuid, text, bigint, text, text, timestamptz);
DROP FUNCTION hagane_rate_limit_settings();
DROP FUNCTION hagane_set_rate_limits(jsonb, text[]);
DROP FUNCTION hagane_rate_limits();
DROP TABLE rate_limit_exemptions;
ALTER TABLE enterprises DROP COLUMN rate_limits;
