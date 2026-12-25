-- +goose Up
-- Sightings keep the city, and its location to 0.1 degree, when the
-- enterprise's geo is city (docs/design/security-signals.md §3.2): for
-- the security pages' map and the impossible-travel rule. They come from
-- credential.use rows (city, detail lat and lon), and go with the full
-- address when the signal retention passes.
ALTER TABLE sightings ADD COLUMN city text NOT NULL DEFAULT '', ADD COLUMN lat real, ADD COLUMN lon real;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION signals_insert(batch jsonb) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  WITH ins AS (
    INSERT INTO signals (at, enterprise_id, org_id, repo_id, class, principal_id, principal_kind, on_behalf_of, credential_id,
      run, source_ip, asn, country, city, user_agent, request_id, outcome, detail)
    SELECT r.at, r.enterprise_id, r.org_id, r.repo_id, r.class, r.principal_id, coalesce(r.principal_kind, ''), r.on_behalf_of,
      r.credential_id, coalesce(r.run, ''), coalesce(r.source_ip, ''), coalesce(r.asn, 0), coalesce(r.country, ''),
      coalesce(r.city, ''), left(coalesce(r.user_agent, ''), 512), coalesce(r.request_id, ''), coalesce(nullif(r.outcome, ''), 'allowed'),
      coalesce(r.detail, '{}')
    FROM jsonb_to_recordset(batch) AS r(at timestamptz, enterprise_id uuid, org_id uuid, repo_id uuid, class text,
      principal_id uuid, principal_kind text, on_behalf_of uuid, credential_id uuid, run text, source_ip text, asn bigint,
      country text, city text, user_agent text, request_id text, outcome text, detail jsonb)
    RETURNING 1)
  SELECT count(*) INTO n FROM ins;

  INSERT INTO sightings AS s (enterprise_id, credential_id, principal_id, network, asn, ua_family, first_seen, last_seen, seen,
    last_ip, country, city, lat, lon)
  SELECT r.enterprise_id, r.credential_id, (array_agg(r.principal_id ORDER BY r.at DESC))[1], r.detail->>'network',
    coalesce(r.asn, 0), coalesce(r.detail->>'ua_family', ''), min(r.at), max(r.at), count(*),
    (array_agg(nullif(r.source_ip, '') ORDER BY r.at DESC))[1], coalesce((array_agg(r.country ORDER BY r.at DESC))[1], ''),
    coalesce((array_agg(r.city ORDER BY r.at DESC))[1], ''),
    (array_agg((r.detail->>'lat')::real ORDER BY r.at DESC))[1], (array_agg((r.detail->>'lon')::real ORDER BY r.at DESC))[1]
  FROM jsonb_to_recordset(batch) AS r(at timestamptz, enterprise_id uuid, principal_id uuid, credential_id uuid, class text,
    source_ip text, asn bigint, country text, city text, detail jsonb)
  WHERE r.class = 'credential.use' AND r.credential_id IS NOT NULL AND coalesce(r.detail->>'network', '') <> ''
  GROUP BY r.enterprise_id, r.credential_id, r.detail->>'network', coalesce(r.asn, 0), coalesce(r.detail->>'ua_family', '')
  ON CONFLICT (enterprise_id, credential_id, network, asn, ua_family) DO UPDATE SET
    principal_id = coalesce(excluded.principal_id, s.principal_id),
    first_seen = least(s.first_seen, excluded.first_seen), last_seen = greatest(s.last_seen, excluded.last_seen),
    seen = s.seen + excluded.seen,
    last_ip = CASE WHEN excluded.last_seen >= s.last_seen THEN coalesce(excluded.last_ip, s.last_ip) ELSE s.last_ip END,
    country = CASE WHEN excluded.last_seen >= s.last_seen THEN excluded.country ELSE s.country END,
    city = CASE WHEN excluded.last_seen >= s.last_seen THEN excluded.city ELSE s.city END,
    lat = CASE WHEN excluded.last_seen >= s.last_seen THEN excluded.lat ELSE s.lat END,
    lon = CASE WHEN excluded.last_seen >= s.last_seen THEN excluded.lon ELSE s.lon END;
  RETURN n;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- An enterprise's sightings last seen before cutoff keep their network but
-- not the full address or the city (its signal retention has passed).
CREATE OR REPLACE FUNCTION signals_clear_sightings(eid uuid, cutoff timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH c AS (UPDATE sightings SET last_ip = NULL, city = '', lat = NULL, lon = NULL
    WHERE enterprise_id = eid AND last_seen < cutoff AND (last_ip IS NOT NULL OR lat IS NOT NULL)
    RETURNING 1)
  SELECT count(*) FROM c
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION signals_clear_sightings(eid uuid, cutoff timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH c AS (UPDATE sightings SET last_ip = NULL WHERE enterprise_id = eid AND last_seen < cutoff AND last_ip IS NOT NULL
    RETURNING 1)
  SELECT count(*) FROM c
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION signals_insert(batch jsonb) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  WITH ins AS (
    INSERT INTO signals (at, enterprise_id, org_id, repo_id, class, principal_id, principal_kind, on_behalf_of, credential_id,
      run, source_ip, asn, country, city, user_agent, request_id, outcome, detail)
    SELECT r.at, r.enterprise_id, r.org_id, r.repo_id, r.class, r.principal_id, coalesce(r.principal_kind, ''), r.on_behalf_of,
      r.credential_id, coalesce(r.run, ''), coalesce(r.source_ip, ''), coalesce(r.asn, 0), coalesce(r.country, ''),
      coalesce(r.city, ''), left(coalesce(r.user_agent, ''), 512), coalesce(r.request_id, ''), coalesce(nullif(r.outcome, ''), 'allowed'),
      coalesce(r.detail, '{}')
    FROM jsonb_to_recordset(batch) AS r(at timestamptz, enterprise_id uuid, org_id uuid, repo_id uuid, class text,
      principal_id uuid, principal_kind text, on_behalf_of uuid, credential_id uuid, run text, source_ip text, asn bigint,
      country text, city text, user_agent text, request_id text, outcome text, detail jsonb)
    RETURNING 1)
  SELECT count(*) INTO n FROM ins;

  INSERT INTO sightings AS s (enterprise_id, credential_id, principal_id, network, asn, ua_family, first_seen, last_seen, seen,
    last_ip, country)
  SELECT r.enterprise_id, r.credential_id, (array_agg(r.principal_id ORDER BY r.at DESC))[1], r.detail->>'network',
    coalesce(r.asn, 0), coalesce(r.detail->>'ua_family', ''), min(r.at), max(r.at), count(*),
    (array_agg(nullif(r.source_ip, '') ORDER BY r.at DESC))[1], coalesce((array_agg(r.country ORDER BY r.at DESC))[1], '')
  FROM jsonb_to_recordset(batch) AS r(at timestamptz, enterprise_id uuid, principal_id uuid, credential_id uuid, class text,
    source_ip text, asn bigint, country text, detail jsonb)
  WHERE r.class = 'credential.use' AND r.credential_id IS NOT NULL AND coalesce(r.detail->>'network', '') <> ''
  GROUP BY r.enterprise_id, r.credential_id, r.detail->>'network', coalesce(r.asn, 0), coalesce(r.detail->>'ua_family', '')
  ON CONFLICT (enterprise_id, credential_id, network, asn, ua_family) DO UPDATE SET
    principal_id = coalesce(excluded.principal_id, s.principal_id),
    first_seen = least(s.first_seen, excluded.first_seen), last_seen = greatest(s.last_seen, excluded.last_seen),
    seen = s.seen + excluded.seen,
    last_ip = CASE WHEN excluded.last_seen >= s.last_seen THEN coalesce(excluded.last_ip, s.last_ip) ELSE s.last_ip END,
    country = CASE WHEN excluded.last_seen >= s.last_seen THEN excluded.country ELSE s.country END;
  RETURN n;
END $$;
-- +goose StatementEnd
ALTER TABLE sightings DROP COLUMN city, DROP COLUMN lat, DROP COLUMN lon;
