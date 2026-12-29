-- +goose Up
-- Org sightings (docs/design/security-signals.md §7.2): each place a
-- credential was used from on an org's resources (its repos, its own
-- endpoints and its projects), one row per (org, credential, network, ASN,
-- user-agent family), for the org's owners. A sighting (0002) is the
-- enterprise's and names no org: authenticate writes it before the request
-- has resolved one. The server writes these once the request is
-- authorized, once an hour per place and org, through
-- signals_insert_org_sightings; they are never signals, so the detector,
-- streams and the hourly use counts see each place once, as before.
CREATE TABLE org_sightings (
  enterprise_id uuid NOT NULL,
  org_id        uuid NOT NULL,
  credential_id uuid NOT NULL,
  principal_id  uuid,
  network       text NOT NULL,
  asn           bigint NOT NULL DEFAULT 0,
  ua_family     text NOT NULL DEFAULT '',
  first_seen    timestamptz NOT NULL,
  last_seen     timestamptz NOT NULL,
  seen          bigint NOT NULL DEFAULT 1,
  -- The last full address, and the place as the enterprise's geo allows,
  -- for the signal retention; then cleared (signals_clear_org_sightings).
  last_ip       text,
  country       text NOT NULL DEFAULT '',
  city          text NOT NULL DEFAULT '',
  lat           real,
  lon           real,
  PRIMARY KEY (enterprise_id, org_id, credential_id, network, asn, ua_family)
);
CREATE INDEX org_sightings_principal ON org_sightings (enterprise_id, org_id, principal_id, last_seen);

ALTER TABLE org_sightings ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_sightings_read ON org_sightings FOR SELECT TO hagane_app
  USING (enterprise_id::text = current_setting('hagane.enterprise_id', true)
    OR current_setting('hagane.signals_worker', true) = 'on');
GRANT SELECT ON org_sightings TO hagane_app;

-- Keeps org_sightings from a batch of rows shaped as signals are
-- (signals_insert's), each naming an org and a credential, with detail
-- network and ua_family, and lat and lon when the place has them.
-- +goose StatementBegin
CREATE FUNCTION signals_insert_org_sightings(batch jsonb) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  WITH ins AS (
    INSERT INTO org_sightings AS s (enterprise_id, org_id, credential_id, principal_id, network, asn, ua_family, first_seen,
      last_seen, seen, last_ip, country, city, lat, lon)
    SELECT r.enterprise_id, r.org_id, r.credential_id, (array_agg(r.principal_id ORDER BY r.at DESC))[1], r.detail->>'network',
      coalesce(r.asn, 0), coalesce(r.detail->>'ua_family', ''), min(r.at), max(r.at), count(*),
      (array_agg(nullif(r.source_ip, '') ORDER BY r.at DESC))[1], coalesce((array_agg(r.country ORDER BY r.at DESC))[1], ''),
      coalesce((array_agg(r.city ORDER BY r.at DESC))[1], ''),
      (array_agg((r.detail->>'lat')::real ORDER BY r.at DESC))[1], (array_agg((r.detail->>'lon')::real ORDER BY r.at DESC))[1]
    FROM jsonb_to_recordset(batch) AS r(at timestamptz, enterprise_id uuid, org_id uuid, principal_id uuid, credential_id uuid,
      source_ip text, asn bigint, country text, city text, detail jsonb)
    WHERE r.org_id IS NOT NULL AND r.credential_id IS NOT NULL AND coalesce(r.detail->>'network', '') <> ''
    GROUP BY r.enterprise_id, r.org_id, r.credential_id, r.detail->>'network', coalesce(r.asn, 0), coalesce(r.detail->>'ua_family', '')
    ON CONFLICT (enterprise_id, org_id, credential_id, network, asn, ua_family) DO UPDATE SET
      principal_id = coalesce(excluded.principal_id, s.principal_id),
      first_seen = least(s.first_seen, excluded.first_seen), last_seen = greatest(s.last_seen, excluded.last_seen),
      seen = s.seen + excluded.seen,
      last_ip = CASE WHEN excluded.last_seen >= s.last_seen THEN coalesce(excluded.last_ip, s.last_ip) ELSE s.last_ip END,
      country = CASE WHEN excluded.last_seen >= s.last_seen THEN excluded.country ELSE s.country END,
      city = CASE WHEN excluded.last_seen >= s.last_seen THEN excluded.city ELSE s.city END,
      lat = CASE WHEN excluded.last_seen >= s.last_seen THEN excluded.lat ELSE s.lat END,
      lon = CASE WHEN excluded.last_seen >= s.last_seen THEN excluded.lon ELSE s.lon END
    RETURNING 1)
  SELECT count(*) INTO n FROM ins;
  RETURN n;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION signals_insert_org_sightings(jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION signals_insert_org_sightings(jsonb) TO hagane_app;

-- An enterprise's org sightings last seen before cutoff keep their network
-- but not the full address or the city (its signal retention has passed).
-- +goose StatementBegin
CREATE FUNCTION signals_clear_org_sightings(eid uuid, cutoff timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH c AS (UPDATE org_sightings SET last_ip = NULL, city = '', lat = NULL, lon = NULL
    WHERE enterprise_id = eid AND last_seen < cutoff AND (last_ip IS NOT NULL OR lat IS NOT NULL)
    RETURNING 1)
  SELECT count(*) FROM c
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION signals_clear_org_sightings(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION signals_clear_org_sightings(uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION signals_clear_org_sightings(uuid, timestamptz);
DROP FUNCTION signals_insert_org_sightings(jsonb);
DROP TABLE org_sightings;
