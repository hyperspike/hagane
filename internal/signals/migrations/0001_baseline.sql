-- The security signals database's schema, as of 2026-12-30
-- (docs/design/security-signals.md §2): what was attempted or read, in a
-- database of its own, partitioned by time. Rows hold ids, never names.
-- Partitions are made and dropped, and rows deleted, only through the
-- SECURITY DEFINER functions, which the migrator owns.
--
-- This one migration replaces the 7 that built it (0001-0008), which were
-- squashed before Hagane was published. It was generated with pg_dump from
-- a database those migrations built, and checked against it. The old
-- migrations are in the git history at the tag migrations-before-squash.

-- +goose Up
-- +goose StatementBegin
-- The server connects as hagane_app, which may read its enterprise's rows,
-- once a transaction names it, and write through signals_insert.
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'hagane_app') THEN
    CREATE ROLE hagane_app NOLOGIN;
  END IF;
END $$;

SET LOCAL standard_conforming_strings = on;
SET LOCAL check_function_bodies = false;
SET LOCAL xmloption = content;
SET LOCAL client_min_messages = warning;
SET LOCAL row_security = off;

CREATE FUNCTION public.signals_clear_org_sightings(eid uuid, cutoff timestamptz) RETURNS bigint
    LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  WITH c AS (UPDATE org_sightings SET last_ip = NULL, city = '', lat = NULL, lon = NULL
    WHERE enterprise_id = eid AND last_seen < cutoff AND (last_ip IS NOT NULL OR lat IS NOT NULL)
    RETURNING 1)
  SELECT count(*) FROM c
$$;

CREATE FUNCTION public.signals_clear_sightings(eid uuid, cutoff timestamptz) RETURNS bigint
    LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  WITH c AS (UPDATE sightings SET last_ip = NULL, city = '', lat = NULL, lon = NULL
    WHERE enterprise_id = eid AND last_seen < cutoff AND (last_ip IS NOT NULL OR lat IS NOT NULL)
    RETURNING 1)
  SELECT count(*) FROM c
$$;

CREATE FUNCTION public.signals_delete_before(eid uuid, cut timestamptz) RETURNS bigint
    LANGUAGE sql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  WITH d AS (DELETE FROM signals WHERE enterprise_id = eid AND at < cut RETURNING 1)
  SELECT count(*) FROM d
$$;

CREATE FUNCTION public.signals_drop_before(cut timestamptz) RETURNS integer
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $_$
DECLARE r record; dropped int := 0;
BEGIN
  FOR r IN SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
    WHERE i.inhparent = 'signals'::regclass AND c.relname ~ '^signals_[0-9]{8}$' LOOP
    IF to_date(substr(r.relname, 9), 'YYYYMMDD') + 1 <= cut::date THEN
      EXECUTE format('DROP TABLE %I', r.relname);
      dropped := dropped + 1;
    END IF;
  END LOOP;
  DELETE FROM signals_default WHERE at < cut;
  RETURN dropped;
END $_$;

CREATE FUNCTION public.signals_ensure_partitions(from_day date, days integer) RETURNS integer
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE d date; made int := 0; name text;
BEGIN
  FOR i IN 0 .. days - 1 LOOP
    d := from_day + i;
    name := 'signals_' || to_char(d, 'YYYYMMDD');
    CONTINUE WHEN to_regclass(name) IS NOT NULL;
    CONTINUE WHEN EXISTS (SELECT 1 FROM signals_default WHERE at >= d AND at < d + 1);
    EXECUTE format('CREATE TABLE %I PARTITION OF signals FOR VALUES FROM (%L) TO (%L)', name, d::timestamptz, (d + 1)::timestamptz);
    made := made + 1;
  END LOOP;
  RETURN made;
END $$;

CREATE FUNCTION public.signals_insert(batch jsonb) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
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

CREATE FUNCTION public.signals_insert_org_sightings(batch jsonb) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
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

CREATE FUNCTION public.signals_restore_insert(rows_ jsonb) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE n bigint; top bigint; seq text := pg_get_serial_sequence('signals', 'id'); cur bigint;
BEGIN
  IF current_setting('hagane.signals_worker', true) IS DISTINCT FROM 'on' THEN
    RAISE EXCEPTION 'the signals worker''s' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO signals OVERRIDING SYSTEM VALUE
  SELECT r.* FROM jsonb_populate_recordset(NULL::signals, rows_) r
  WHERE NOT EXISTS (SELECT 1 FROM signals s WHERE s.id = r.id);
  GET DIAGNOSTICS n = ROW_COUNT;
  SELECT max(id) INTO top FROM signals;
  IF top IS NOT NULL THEN
    SELECT coalesce(q.last_value, 0) INTO cur FROM pg_sequences q
      WHERE format('%I.%I', q.schemaname, q.sequencename)::regclass = seq::regclass;
    IF top > coalesce(cur, 0) THEN
      PERFORM setval(seq, top);
    END IF;
  END IF;
  RETURN n;
END $$;

CREATE FUNCTION public.signals_restore_point(name_ text, OUT lsn text, OUT timeline integer, OUT wal_file text, OUT created_at timestamptz)
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $_$
DECLARE
  v pg_lsn;
BEGIN
  IF name_ IS NULL OR name_ !~ '^[A-Za-z0-9._:-]{1,63}$' THEN
    RAISE EXCEPTION 'a restore point''s name is 1 to 63 of [A-Za-z0-9._:-]' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  v := pg_create_restore_point(name_);
  lsn := v::text;
  wal_file := pg_walfile_name(v);
  timeline := ('x' || substr(wal_file, 1, 8))::bit(32)::int;
  created_at := clock_timestamp();
END $_$;

CREATE FUNCTION public.signals_restore_tail(since timestamptz) RETURNS SETOF jsonb
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  IF current_setting('hagane.signals_worker', true) IS DISTINCT FROM 'on' THEN
    RAISE EXCEPTION 'the signals worker''s' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY SELECT to_jsonb(s) FROM signals s WHERE s.recorded_at >= since ORDER BY s.id;
END $$;

CREATE FUNCTION public.signals_wal_archive(OUT archiving boolean, OUT last_archived_wal text, OUT last_archived_at timestamptz, OUT archive_failed bigint, OUT current_wal_file text, OUT now_ timestamptz)
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
  archiving := current_setting('archive_mode') <> 'off';
  SELECT a.last_archived_wal, a.last_archived_time, a.failed_count
    INTO last_archived_wal, last_archived_at, archive_failed FROM pg_stat_archiver a;
  current_wal_file := CASE WHEN pg_is_in_recovery() THEN NULL ELSE pg_walfile_name(pg_current_wal_lsn()) END;
  now_ := clock_timestamp();
END $$;

SET LOCAL default_tablespace = '';

SET LOCAL default_table_access_method = heap;

CREATE TABLE public.org_sightings (
    enterprise_id uuid NOT NULL,
    org_id uuid NOT NULL,
    credential_id uuid NOT NULL,
    principal_id uuid,
    network text NOT NULL,
    asn bigint DEFAULT 0 NOT NULL,
    ua_family text DEFAULT ''::text NOT NULL,
    first_seen timestamptz NOT NULL,
    last_seen timestamptz NOT NULL,
    seen bigint DEFAULT 1 NOT NULL,
    last_ip text,
    country text DEFAULT ''::text NOT NULL,
    city text DEFAULT ''::text NOT NULL,
    lat real,
    lon real
);

CREATE TABLE public.sightings (
    enterprise_id uuid NOT NULL,
    credential_id uuid NOT NULL,
    principal_id uuid,
    network text NOT NULL,
    asn bigint DEFAULT 0 NOT NULL,
    ua_family text DEFAULT ''::text NOT NULL,
    first_seen timestamptz NOT NULL,
    last_seen timestamptz NOT NULL,
    seen bigint DEFAULT 1 NOT NULL,
    last_ip text,
    country text DEFAULT ''::text NOT NULL,
    city text DEFAULT ''::text NOT NULL,
    lat real,
    lon real
);

CREATE TABLE public.signals (
    id bigint NOT NULL,
    at timestamptz NOT NULL,
    enterprise_id uuid NOT NULL,
    org_id uuid,
    repo_id uuid,
    class text NOT NULL,
    principal_id uuid,
    principal_kind text DEFAULT ''::text NOT NULL,
    on_behalf_of uuid,
    credential_id uuid,
    run text DEFAULT ''::text NOT NULL,
    source_ip text DEFAULT ''::text NOT NULL,
    asn bigint DEFAULT 0 NOT NULL,
    country text DEFAULT ''::text NOT NULL,
    city text DEFAULT ''::text NOT NULL,
    user_agent text DEFAULT ''::text NOT NULL,
    request_id text DEFAULT ''::text NOT NULL,
    outcome text DEFAULT 'allowed'::text NOT NULL,
    detail jsonb DEFAULT '{}'::jsonb NOT NULL,
    recorded_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT signals_class_check CHECK ((class ~ '^[a-z]+(\.[a-z_]+)+$'::text)),
    CONSTRAINT signals_outcome_check CHECK ((outcome = ANY (ARRAY['allowed'::text, 'refused'::text, 'error'::text])))
)
PARTITION BY RANGE (at);

CREATE TABLE public.signals_default (
    id bigint CONSTRAINT signals_id_not_null NOT NULL,
    at timestamptz CONSTRAINT signals_at_not_null NOT NULL,
    enterprise_id uuid CONSTRAINT signals_enterprise_id_not_null NOT NULL,
    org_id uuid,
    repo_id uuid,
    class text CONSTRAINT signals_class_not_null NOT NULL,
    principal_id uuid,
    principal_kind text DEFAULT ''::text CONSTRAINT signals_principal_kind_not_null NOT NULL,
    on_behalf_of uuid,
    credential_id uuid,
    run text DEFAULT ''::text CONSTRAINT signals_run_not_null NOT NULL,
    source_ip text DEFAULT ''::text CONSTRAINT signals_source_ip_not_null NOT NULL,
    asn bigint DEFAULT 0 CONSTRAINT signals_asn_not_null NOT NULL,
    country text DEFAULT ''::text CONSTRAINT signals_country_not_null NOT NULL,
    city text DEFAULT ''::text CONSTRAINT signals_city_not_null NOT NULL,
    user_agent text DEFAULT ''::text CONSTRAINT signals_user_agent_not_null NOT NULL,
    request_id text DEFAULT ''::text CONSTRAINT signals_request_id_not_null NOT NULL,
    outcome text DEFAULT 'allowed'::text CONSTRAINT signals_outcome_not_null NOT NULL,
    detail jsonb DEFAULT '{}'::jsonb CONSTRAINT signals_detail_not_null NOT NULL,
    recorded_at timestamptz DEFAULT now() CONSTRAINT signals_recorded_at_not_null NOT NULL,
    CONSTRAINT signals_class_check CHECK ((class ~ '^[a-z]+(\.[a-z_]+)+$'::text)),
    CONSTRAINT signals_outcome_check CHECK ((outcome = ANY (ARRAY['allowed'::text, 'refused'::text, 'error'::text])))
);

ALTER TABLE public.signals ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME public.signals_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

ALTER TABLE ONLY public.signals ATTACH PARTITION public.signals_default DEFAULT;

ALTER TABLE ONLY public.org_sightings
    ADD CONSTRAINT org_sightings_pkey PRIMARY KEY (enterprise_id, org_id, credential_id, network, asn, ua_family);

ALTER TABLE ONLY public.sightings
    ADD CONSTRAINT sightings_pkey PRIMARY KEY (enterprise_id, credential_id, network, asn, ua_family);

ALTER TABLE ONLY public.signals
    ADD CONSTRAINT signals_pkey PRIMARY KEY (id, at);

ALTER TABLE ONLY public.signals_default
    ADD CONSTRAINT signals_default_pkey PRIMARY KEY (id, at);

CREATE INDEX org_sightings_principal ON public.org_sightings USING btree (enterprise_id, org_id, principal_id, last_seen);

CREATE INDEX sightings_principal ON public.sightings USING btree (enterprise_id, principal_id, last_seen);

CREATE INDEX signals_class ON ONLY public.signals USING btree (enterprise_id, class, at);

CREATE INDEX signals_credential ON ONLY public.signals USING btree (enterprise_id, credential_id, at) WHERE (credential_id IS NOT NULL);

CREATE INDEX signals_default_enterprise_id_class_at_idx ON public.signals_default USING btree (enterprise_id, class, at);

CREATE INDEX signals_default_enterprise_id_credential_id_at_idx ON public.signals_default USING btree (enterprise_id, credential_id, at) WHERE (credential_id IS NOT NULL);

CREATE INDEX signals_on_behalf ON ONLY public.signals USING btree (enterprise_id, on_behalf_of, at) WHERE (on_behalf_of IS NOT NULL);

CREATE INDEX signals_default_enterprise_id_on_behalf_of_at_idx ON public.signals_default USING btree (enterprise_id, on_behalf_of, at) WHERE (on_behalf_of IS NOT NULL);

CREATE INDEX signals_org ON ONLY public.signals USING btree (enterprise_id, org_id, at);

CREATE INDEX signals_default_enterprise_id_org_id_at_idx ON public.signals_default USING btree (enterprise_id, org_id, at);

CREATE INDEX signals_principal ON ONLY public.signals USING btree (enterprise_id, principal_id, at);

CREATE INDEX signals_default_enterprise_id_principal_id_at_idx ON public.signals_default USING btree (enterprise_id, principal_id, at);

CREATE INDEX signals_repo ON ONLY public.signals USING btree (enterprise_id, repo_id, at) WHERE (repo_id IS NOT NULL);

CREATE INDEX signals_default_enterprise_id_repo_id_at_idx ON public.signals_default USING btree (enterprise_id, repo_id, at) WHERE (repo_id IS NOT NULL);

CREATE INDEX signals_recorded ON ONLY public.signals USING btree (recorded_at, enterprise_id);

CREATE INDEX signals_default_recorded_at_enterprise_id_idx ON public.signals_default USING btree (recorded_at, enterprise_id);

ALTER INDEX public.signals_class ATTACH PARTITION public.signals_default_enterprise_id_class_at_idx;

ALTER INDEX public.signals_credential ATTACH PARTITION public.signals_default_enterprise_id_credential_id_at_idx;

ALTER INDEX public.signals_on_behalf ATTACH PARTITION public.signals_default_enterprise_id_on_behalf_of_at_idx;

ALTER INDEX public.signals_org ATTACH PARTITION public.signals_default_enterprise_id_org_id_at_idx;

ALTER INDEX public.signals_principal ATTACH PARTITION public.signals_default_enterprise_id_principal_id_at_idx;

ALTER INDEX public.signals_repo ATTACH PARTITION public.signals_default_enterprise_id_repo_id_at_idx;

ALTER INDEX public.signals_pkey ATTACH PARTITION public.signals_default_pkey;

ALTER INDEX public.signals_recorded ATTACH PARTITION public.signals_default_recorded_at_enterprise_id_idx;

ALTER TABLE public.org_sightings ENABLE ROW LEVEL SECURITY;

CREATE POLICY org_sightings_read ON public.org_sightings FOR SELECT TO hagane_app USING ((((enterprise_id)::text = current_setting('hagane.enterprise_id'::text, true)) OR (current_setting('hagane.signals_worker'::text, true) = 'on'::text)));

ALTER TABLE public.sightings ENABLE ROW LEVEL SECURITY;

CREATE POLICY sightings_read ON public.sightings FOR SELECT TO hagane_app USING ((((enterprise_id)::text = current_setting('hagane.enterprise_id'::text, true)) OR (current_setting('hagane.signals_worker'::text, true) = 'on'::text)));

ALTER TABLE public.signals ENABLE ROW LEVEL SECURITY;

CREATE POLICY signals_read ON public.signals FOR SELECT TO hagane_app USING ((((enterprise_id)::text = current_setting('hagane.enterprise_id'::text, true)) OR (current_setting('hagane.signals_worker'::text, true) = 'on'::text)));

REVOKE ALL ON FUNCTION public.signals_clear_org_sightings(eid uuid, cutoff timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_clear_org_sightings(eid uuid, cutoff timestamptz) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_clear_sightings(eid uuid, cutoff timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_clear_sightings(eid uuid, cutoff timestamptz) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_delete_before(eid uuid, cut timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_delete_before(eid uuid, cut timestamptz) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_drop_before(cut timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_drop_before(cut timestamptz) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_ensure_partitions(from_day date, days integer) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_ensure_partitions(from_day date, days integer) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_insert(batch jsonb) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_insert(batch jsonb) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_insert_org_sightings(batch jsonb) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_insert_org_sightings(batch jsonb) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_restore_insert(rows_ jsonb) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_restore_insert(rows_ jsonb) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_restore_point(name_ text, OUT lsn text, OUT timeline integer, OUT wal_file text, OUT created_at timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_restore_point(name_ text, OUT lsn text, OUT timeline integer, OUT wal_file text, OUT created_at timestamptz) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_restore_tail(since timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_restore_tail(since timestamptz) TO hagane_app;

REVOKE ALL ON FUNCTION public.signals_wal_archive(OUT archiving boolean, OUT last_archived_wal text, OUT last_archived_at timestamptz, OUT archive_failed bigint, OUT current_wal_file text, OUT now_ timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION public.signals_wal_archive(OUT archiving boolean, OUT last_archived_wal text, OUT last_archived_at timestamptz, OUT archive_failed bigint, OUT current_wal_file text, OUT now_ timestamptz) TO hagane_app;

GRANT SELECT ON TABLE public.org_sightings TO hagane_app;

GRANT SELECT ON TABLE public.sightings TO hagane_app;

GRANT SELECT ON TABLE public.signals TO hagane_app;
-- +goose StatementEnd
