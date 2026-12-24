-- +goose Up
-- Security signals, slice 2 (docs/design/security-signals.md §2.3, §3):
--   - each enterprise's signal settings: geo (off, country or city; off by
--     default, so country and city are never stored), and whether org
--     owners see the addresses in their org's signals (on by default);
--   - what the workers need: every enterprise's settings, and the
--     enterprise behind an org login, for refusals by anonymous callers;
--   - security.refused.ip in the audit log, once a principal an hour, as
--     rate_limit.exceeded is (00137).

ALTER TABLE enterprises
  ADD COLUMN signals_geo text NOT NULL DEFAULT 'off' CHECK (signals_geo IN ('off', 'country', 'city')),
  ADD COLUMN signals_org_addresses boolean NOT NULL DEFAULT true;

-- +goose StatementBegin
-- Every enterprise's signal settings, for the workers' caches.
CREATE FUNCTION hagane_signal_settings()
RETURNS TABLE (enterprise_id uuid, geo text, org_addresses boolean, retention_days int)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT e.id, e.signals_geo, e.signals_org_addresses, e.signals_retention_days FROM enterprises e;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The enterprise and org behind an org's login (a repo's owner), for a
-- refusal with no principal to say whose it is. None for no such org.
CREATE FUNCTION hagane_signal_org(login_ text)
RETURNS TABLE (enterprise_id uuid, org_id uuid)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT o.enterprise_id, o.id FROM orgs o WHERE lower(o.login) = lower(login_);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- An enterprise's signal settings, for a holder of enterprise.audit.write
-- in it. Null leaves a setting as it is. False when the caller may not.
CREATE FUNCTION hagane_set_signal_settings(eid uuid, days int, geo_ text, addresses boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.audit.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN false;
  END IF;
  UPDATE enterprises SET signals_retention_days = coalesce(days, signals_retention_days),
    signals_geo = coalesce(geo_, signals_geo), signals_org_addresses = coalesce(addresses, signals_org_addresses)
  WHERE id = eid;
  RETURN true;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- security.refused.ip: a principal refused for its address by an IP
-- allowlist, in its enterprise's audit log. The caller writes it once a
-- principal an hour, with how many refusals the hour before had.
CREATE FUNCTION hagane_audit_refused_ip(pid uuid, cid uuid, org_ uuid, op text, refused bigint, ip text, ua text,
  now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, on_behalf_of,
                         on_behalf_login, credential_id, resource, source_ip, user_agent, detail)
  SELECT p.enterprise_id, (SELECT o.id FROM orgs o WHERE o.id = org_ AND o.enterprise_id = p.enterprise_id), now_at,
         'security.refused.ip', op, p.id, p.login, p.kind, h.id, coalesce(h.login, ''),
         (SELECT c.id FROM credentials c WHERE c.id = cid AND c.principal_id = p.id), 'principal:' || p.id, ip, ua,
         jsonb_build_object('refused_before', refused)
  FROM principals p LEFT JOIN principals h ON h.id = p.on_behalf_of
  WHERE p.id = pid;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_signal_settings(), hagane_signal_org(text), hagane_set_signal_settings(uuid, int, text, boolean),
  hagane_audit_refused_ip(uuid, uuid, uuid, text, bigint, text, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_signal_settings(), hagane_signal_org(text), hagane_set_signal_settings(uuid, int, text, boolean),
  hagane_audit_refused_ip(uuid, uuid, uuid, text, bigint, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_audit_refused_ip(uuid, uuid, uuid, text, bigint, text, text, timestamptz);
DROP FUNCTION hagane_set_signal_settings(uuid, int, text, boolean);
DROP FUNCTION hagane_signal_org(text);
DROP FUNCTION hagane_signal_settings();
ALTER TABLE enterprises DROP COLUMN signals_org_addresses, DROP COLUMN signals_geo;
