-- +goose Up
-- Works-council mode (docs/design/security-signals.md §7.2): with
-- per-person views off, owners see findings only, not people's signals or
-- sightings, and a finding's evidence is shown when it's opened, audited
-- (security.evidence.viewed). People still see their own page.
ALTER TABLE enterprises ADD COLUMN signals_per_person_views boolean NOT NULL DEFAULT true;

DROP FUNCTION hagane_set_signal_settings(uuid, int, text, boolean);

-- +goose StatementBegin
-- An enterprise's signal settings, for a holder of enterprise.audit.write
-- in it. Null leaves a setting as it is. False when the caller may not.
CREATE FUNCTION hagane_set_signal_settings(eid uuid, days int, geo_ text, addresses boolean, per_person boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.audit.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN false;
  END IF;
  UPDATE enterprises SET signals_retention_days = coalesce(days, signals_retention_days),
    signals_geo = coalesce(geo_, signals_geo), signals_org_addresses = coalesce(addresses, signals_org_addresses),
    signals_per_person_views = coalesce(per_person, signals_per_person_views)
  WHERE id = eid;
  RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_set_signal_settings(uuid, int, text, boolean, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_set_signal_settings(uuid, int, text, boolean, boolean) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_set_signal_settings(uuid, int, text, boolean, boolean);

-- +goose StatementBegin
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

REVOKE ALL ON FUNCTION hagane_set_signal_settings(uuid, int, text, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_set_signal_settings(uuid, int, text, boolean) TO hagane_app;

ALTER TABLE enterprises DROP COLUMN signals_per_person_views;
