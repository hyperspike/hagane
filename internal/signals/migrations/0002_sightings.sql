-- +goose Up
-- Sightings (docs/design/security-signals.md §3.1): each place a credential
-- is used from, one row per (credential, network, ASN, user-agent family).
-- They are kept from credential.use signals, which authenticate writes when
-- a sighting is new or an hour has passed since it was last written:
-- signals_insert keeps this table in step with them. seen counts those
-- hours, not every use. A principal's profile is the union of its
-- credentials' sightings.

CREATE TABLE sightings (
  enterprise_id uuid NOT NULL,
  credential_id uuid NOT NULL,
  principal_id  uuid,
  network       text NOT NULL,
  asn           bigint NOT NULL DEFAULT 0,
  ua_family     text NOT NULL DEFAULT '',
  first_seen    timestamptz NOT NULL,
  last_seen     timestamptz NOT NULL,
  seen          bigint NOT NULL DEFAULT 1,
  -- The last full address and its country, for the signal retention; then
  -- cleared (signals_clear_sightings).
  last_ip       text,
  country       text NOT NULL DEFAULT '',
  PRIMARY KEY (enterprise_id, credential_id, network, asn, ua_family)
);
CREATE INDEX sightings_principal ON sightings (enterprise_id, principal_id, last_seen);

ALTER TABLE sightings ENABLE ROW LEVEL SECURITY;
CREATE POLICY sightings_read ON sightings FOR SELECT TO hagane_app
  USING (enterprise_id::text = current_setting('hagane.enterprise_id', true)
    OR current_setting('hagane.signals_worker', true) = 'on');
GRANT SELECT ON sightings TO hagane_app;

-- +goose StatementBegin
-- signals_insert (0001), now also keeping sightings: each credential.use
-- row (detail network and ua_family) is a sighting seen once more.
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

-- +goose StatementBegin
-- An enterprise's sightings last seen before cutoff keep their network but
-- not the full address (its signal retention has passed for them).
CREATE FUNCTION signals_clear_sightings(eid uuid, cutoff timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH c AS (UPDATE sightings SET last_ip = NULL WHERE enterprise_id = eid AND last_seen < cutoff AND last_ip IS NOT NULL
    RETURNING 1)
  SELECT count(*) FROM c
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION signals_clear_sightings(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION signals_clear_sightings(uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION signals_clear_sightings(uuid, timestamptz);
DROP TABLE sightings;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION signals_insert(batch jsonb) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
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
  SELECT count(*) FROM ins
$$;
-- +goose StatementEnd
