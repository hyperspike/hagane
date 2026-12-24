-- +goose Up
-- Security signals (docs/design/security-signals.md §2): what was attempted
-- or read, in a database of its own. Far more rows than the audit log, so
-- they aren't chained one by one: an hourly digest per enterprise goes into
-- the audit chain instead (§2.5). Rows hold ids, never names, so erasing a
-- person in Hagane's database leaves their signals unattributable.
--
-- The server connects as hagane_app, which may read its enterprise's rows,
-- once a transaction names it, and write through signals_insert.
-- Partitions are made and dropped, and rows deleted, only through the
-- SECURITY DEFINER functions below, which the migrator owns.

-- +goose StatementBegin
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'hagane_app') THEN
    CREATE ROLE hagane_app NOLOGIN;
  END IF;
END $$;
-- +goose StatementEnd

CREATE TABLE signals (
  id             bigint GENERATED ALWAYS AS IDENTITY,
  at             timestamptz NOT NULL,
  enterprise_id  uuid NOT NULL,
  org_id         uuid,
  repo_id        uuid,
  class          text NOT NULL CHECK (class ~ '^[a-z]+(\.[a-z_]+)+$'),
  principal_id   uuid,
  principal_kind text NOT NULL DEFAULT '',
  on_behalf_of   uuid,
  credential_id  uuid,
  run            text NOT NULL DEFAULT '',
  source_ip      text NOT NULL DEFAULT '',
  asn            bigint NOT NULL DEFAULT 0,
  country        text NOT NULL DEFAULT '',
  city           text NOT NULL DEFAULT '',
  user_agent     text NOT NULL DEFAULT '',
  request_id     text NOT NULL DEFAULT '',
  outcome        text NOT NULL DEFAULT 'allowed' CHECK (outcome IN ('allowed', 'refused', 'error')),
  detail         jsonb NOT NULL DEFAULT '{}',
  -- When the row was written, by the database's clock. Digests go by it,
  -- not by at: a signal can arrive long after it happened (a consumer
  -- catching up), and must not change an hour already anchored.
  recorded_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (id, at)
) PARTITION BY RANGE (at);

-- Rows outside every day's partition (a clock far off, or a day the
-- partition job missed) land here rather than fail.
CREATE TABLE signals_default PARTITION OF signals DEFAULT;

CREATE INDEX signals_principal ON signals (enterprise_id, principal_id, at);
CREATE INDEX signals_credential ON signals (enterprise_id, credential_id, at) WHERE credential_id IS NOT NULL;
CREATE INDEX signals_org ON signals (enterprise_id, org_id, at);
CREATE INDEX signals_class ON signals (enterprise_id, class, at);
CREATE INDEX signals_repo ON signals (enterprise_id, repo_id, at) WHERE repo_id IS NOT NULL;
CREATE INDEX signals_recorded ON signals (recorded_at, enterprise_id);

ALTER TABLE signals ENABLE ROW LEVEL SECURITY;
-- Readers see the enterprise their transaction names (hagane.enterprise_id);
-- the digest worker, every enterprise.
CREATE POLICY signals_read ON signals FOR SELECT TO hagane_app
  USING (enterprise_id::text = current_setting('hagane.enterprise_id', true)
    OR current_setting('hagane.signals_worker', true) = 'on');
GRANT SELECT ON signals TO hagane_app;

-- +goose StatementBegin
-- Writes a batch: a JSON array of rows, as the writer sends them. The only
-- way in, for any enterprise (COPY can't pass row-level security, and
-- hagane_app has no INSERT of its own). Returns how many it wrote.
CREATE FUNCTION signals_insert(batch jsonb) RETURNS bigint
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

-- +goose StatementBegin
-- Makes the day partitions for [from, from + days), skipping those that
-- exist. A day whose rows already fell into the default partition is left
-- there: the partition can't be made over them.
CREATE FUNCTION signals_ensure_partitions(from_day date, days int) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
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
-- +goose StatementEnd

-- +goose StatementBegin
-- Drops the day partitions that end at or before cut: retention for
-- everyone. Returns how many it dropped.
CREATE FUNCTION signals_drop_before(cut timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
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
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Deletes one enterprise's rows before cut: retention shorter than the
-- partitions'. Returns how many.
CREATE FUNCTION signals_delete_before(eid uuid, cut timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH d AS (DELETE FROM signals WHERE enterprise_id = eid AND at < cut RETURNING 1)
  SELECT count(*) FROM d
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION signals_insert(jsonb), signals_ensure_partitions(date, int), signals_drop_before(timestamptz),
  signals_delete_before(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION signals_insert(jsonb), signals_ensure_partitions(date, int), signals_drop_before(timestamptz),
  signals_delete_before(uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION signals_insert(jsonb);
DROP FUNCTION signals_delete_before(uuid, timestamptz);
DROP FUNCTION signals_drop_before(timestamptz);
DROP FUNCTION signals_ensure_partitions(date, int);
DROP TABLE signals;
