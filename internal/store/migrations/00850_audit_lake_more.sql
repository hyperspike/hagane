-- +goose Up
-- The audit lake, part 3 (docs/design/audit-iceberg-and-shred.md):
--   - two more tables an export may carry, signals and security_findings,
--     each with its pointer and cursor in audit_lake_tables, moved by
--     compare-and-set as audit_events' is (hagane_audit_lake_table_commit);
--   - GCS (gs://) and Azure (abfss://) warehouses beside S3, their
--     credentials (static, or web identity through each cloud's token
--     exchange) and a per-object key (kms_key);
--   - the customer's own catalog, Glue or Iceberg REST, kept up to date
--     behind Hagane's pointer (catalog_*);
--   - hosted tables (mode hosted, auth hosted): Hagane's own bucket, which
--     Hagane's read-only REST catalog vends read credentials for.

-- The constraints 00521 left unnamed, on warehouse, auth and the
-- credentials, give way to these.
-- +goose StatementBegin
DO $$
DECLARE c record;
BEGIN
  FOR c IN SELECT conname FROM pg_constraint WHERE conrelid = 'audit_lakes'::regclass AND contype = 'c'
    AND pg_get_constraintdef(oid) ~ '(warehouse|auth|access_key_id|role_arn)' LOOP
    EXECUTE format('ALTER TABLE audit_lakes DROP CONSTRAINT %I', c.conname);
  END LOOP;
END $$;
-- +goose StatementEnd

ALTER TABLE audit_lakes
  ADD COLUMN mode              text NOT NULL DEFAULT 'customer',
  ADD COLUMN tables            text[] NOT NULL DEFAULT '{}',
  ADD COLUMN kms_key           text NOT NULL DEFAULT '',
  ADD COLUMN tenant_id         text NOT NULL DEFAULT '',
  ADD COLUMN client_id         text NOT NULL DEFAULT '',
  ADD COLUMN service_account   text NOT NULL DEFAULT '',
  ADD COLUMN catalog           text NOT NULL DEFAULT '',
  ADD COLUMN catalog_uri       text NOT NULL DEFAULT '',
  ADD COLUMN catalog_warehouse text NOT NULL DEFAULT '',
  ADD COLUMN catalog_namespace text NOT NULL DEFAULT 'hagane',
  ADD COLUMN catalog_id        text NOT NULL DEFAULT '',
  ADD COLUMN catalog_auth      text NOT NULL DEFAULT '',
  ADD COLUMN catalog_secret    text NOT NULL DEFAULT '',
  ADD COLUMN catalog_scope     text NOT NULL DEFAULT '',
  ADD COLUMN catalog_synced    text NOT NULL DEFAULT '',
  ADD COLUMN catalog_error     text NOT NULL DEFAULT '',
  ADD CONSTRAINT audit_lakes_warehouse CHECK (
    warehouse ~ '^s3://[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/.*)?$'
    OR warehouse ~ '^gs://[a-z0-9][a-z0-9._-]{1,220}[a-z0-9](/.*)?$'
    OR warehouse ~ '^abfss://[a-z0-9][a-z0-9-]{1,61}[a-z0-9]@[a-z0-9]{3,24}\.dfs\.core\.windows\.net(/.*)?$'),
  ADD CONSTRAINT audit_lakes_mode CHECK (mode IN ('customer', 'hosted')),
  ADD CONSTRAINT audit_lakes_auth CHECK (auth IN ('static', 'web_identity', 'hosted') AND (auth = 'hosted') = (mode = 'hosted')),
  ADD CONSTRAINT audit_lakes_hosted CHECK (mode <> 'hosted' OR warehouse ~ '^s3://'),
  ADD CONSTRAINT audit_lakes_static CHECK (auth <> 'static' OR (secret <> '' AND (warehouse !~ '^s3://' OR access_key_id <> ''))),
  ADD CONSTRAINT audit_lakes_web_identity CHECK (auth <> 'web_identity' OR CASE
    WHEN warehouse ~ '^s3://' THEN role_arn <> ''
    WHEN warehouse ~ '^gs://' THEN audience LIKE '//iam.googleapis.com/%'
    ELSE tenant_id <> '' AND client_id <> '' END),
  ADD CONSTRAINT audit_lakes_tables CHECK (tables <@ ARRAY['signals', 'security_findings']),
  ADD CONSTRAINT audit_lakes_catalog CHECK (catalog IN ('', 'glue', 'rest')
    AND (catalog <> 'rest' OR catalog_uri ~ '^https?://')
    AND (catalog <> 'glue' OR warehouse ~ '^s3://')
    AND catalog_auth IN ('', 'token', 'oauth2') AND (catalog_auth = '' OR catalog_secret <> '')
    AND catalog_namespace ~ '^[a-z0-9_]{1,128}$');

-- The other tables of each export: where each is (its metadata file) and
-- how far it has got, by the time its rows are ordered by (through_at,
-- through_id): signals' recorded_at and id, findings' raised_at and id.
-- A row of an older generation is a table of a warehouse no longer used.
CREATE TABLE audit_lake_tables (
  enterprise_id     uuid NOT NULL REFERENCES enterprises,
  name              text NOT NULL CHECK (name IN ('signals', 'security_findings')),
  generation        int NOT NULL,
  metadata_location text NOT NULL,
  through_at        timestamptz NOT NULL,
  through_id        text NOT NULL,
  last_error        text NOT NULL DEFAULT '',
  last_success_at   timestamptz,
  PRIMARY KEY (enterprise_id, name)
);
ALTER TABLE audit_lake_tables ENABLE ROW LEVEL SECURITY;
CREATE POLICY audit_lake_tables_read ON audit_lake_tables FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.audit.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
GRANT SELECT ON audit_lake_tables TO hagane_app;

-- ---- The worker's ----

DROP FUNCTION hagane_audit_lakes_due(timestamptz);
CREATE FUNCTION hagane_audit_lakes_due(now_ timestamptz)
RETURNS TABLE (enterprise_id uuid, slug text, warehouse text, region text, endpoint text, path_style boolean, auth text,
  access_key_id text, secret text, role_arn text, audience text, sts_endpoint text, generation int,
  metadata_location text, through_seq bigint, mode text, tables text[], kms_key text, tenant_id text, client_id text,
  service_account text, catalog text, catalog_uri text, catalog_warehouse text, catalog_namespace text, catalog_id text,
  catalog_auth text, catalog_secret text, catalog_scope text, catalog_synced text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT l.enterprise_id, e.slug, l.warehouse, l.region, l.endpoint, l.path_style, l.auth, l.access_key_id, l.secret,
    l.role_arn, l.audience, l.sts_endpoint, l.generation, coalesce(l.metadata_location, ''), l.through_seq, l.mode, l.tables,
    l.kms_key, l.tenant_id, l.client_id, l.service_account, l.catalog, l.catalog_uri, l.catalog_warehouse, l.catalog_namespace,
    l.catalog_id, l.catalog_auth, l.catalog_secret, l.catalog_scope, l.catalog_synced
  FROM audit_lakes l JOIN enterprises e ON e.id = l.enterprise_id
  WHERE hagane_current_principal() IS NULL AND l.enabled
    AND (l.last_attempt_at IS NULL OR l.last_attempt_at <= now_ - make_interval(mins => l.interval_minutes)
      OR EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = l.enterprise_id AND a.seq = l.through_seq + 10000)
      OR EXISTS (SELECT 1 FROM audit_lake_rewrites w WHERE w.enterprise_id = l.enterprise_id AND w.done_at IS NULL
                 AND w.generation = l.generation))
$$;

-- The export's other tables, of generation gen.
CREATE FUNCTION hagane_audit_lake_tables(eid uuid, gen int)
RETURNS TABLE (name text, metadata_location text, through_at timestamptz, through_id text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.name, t.metadata_location, t.through_at, t.through_id FROM audit_lake_tables t
  WHERE hagane_current_principal() IS NULL AND t.enterprise_id = eid AND t.generation = gen
$$;

-- Moves table name's pointer from old to new and its cursor to (at_, id_),
-- if it is still at old and the export still that generation. old '' is
-- the table's first commit, which replaces a row of an older generation.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_lake_table_commit(eid uuid, gen int, name_ text, old text, new text, at_ timestamptz,
  id_ text, now_ timestamptz)
RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF NOT EXISTS (SELECT 1 FROM audit_lakes l WHERE l.enterprise_id = eid AND l.generation = gen) THEN
    RETURN false;
  END IF;
  IF old = '' THEN
    INSERT INTO audit_lake_tables AS t (enterprise_id, name, generation, metadata_location, through_at, through_id,
      last_success_at)
    VALUES (eid, name_, gen, new, at_, id_, now_)
    ON CONFLICT (enterprise_id, name) DO UPDATE SET generation = EXCLUDED.generation,
      metadata_location = EXCLUDED.metadata_location, through_at = EXCLUDED.through_at, through_id = EXCLUDED.through_id,
      last_error = '', last_success_at = EXCLUDED.last_success_at
    WHERE t.generation < EXCLUDED.generation;
    RETURN FOUND;
  END IF;
  UPDATE audit_lake_tables t SET metadata_location = new, through_at = at_, through_id = id_, last_error = '',
    last_success_at = now_
  WHERE t.enterprise_id = eid AND t.name = name_ AND t.generation = gen AND t.metadata_location = old;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

-- Records why table name's run failed ('' clears it).
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_lake_table_result(eid uuid, gen int, name_ text, err text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE audit_lake_tables t SET last_error = left(err, 1000)
  WHERE t.enterprise_id = eid AND t.name = name_ AND t.generation = gen;
END $$;
-- +goose StatementEnd

-- Records where the customer's catalog was left (synced) and why it isn't
-- at Hagane's pointer (err).
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_lake_catalog_result(eid uuid, gen int, synced text, err text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE audit_lakes SET catalog_synced = synced, catalog_error = left(err, 1000)
  WHERE enterprise_id = eid AND generation = gen;
END $$;
-- +goose StatementEnd

-- The enterprise's findings raised after (after_at, after_id) and before
-- until, in that order, with the logins they name.
CREATE FUNCTION hagane_audit_lake_findings(eid uuid, after_at timestamptz, after_id uuid, until timestamptz, lim int)
RETURNS TABLE (id uuid, raised_at timestamptz, rule_id text, severity text, mode text, state text, response text,
  group_key text, principal_id uuid, principal_login text, principal_kind text, on_behalf_of uuid, on_behalf_login text,
  credential_id uuid, org_id uuid, org_login text, run text, source_ip text, first_at timestamptz, last_at timestamptz,
  count bigint, evidence jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT f.id, f.raised_at, f.rule_id, f.severity, f.mode, f.state, f.response, f.group_key,
    coalesce(f.principal_id, '00000000-0000-0000-0000-000000000000'), coalesce(p.login::text, ''), coalesce(p.kind::text, ''),
    coalesce(p.on_behalf_of, '00000000-0000-0000-0000-000000000000'), coalesce(h.login::text, ''),
    coalesce(f.credential_id, '00000000-0000-0000-0000-000000000000'),
    coalesce(f.org_id, '00000000-0000-0000-0000-000000000000'), coalesce(o.login::text, ''), f.run, f.source_ip,
    f.first_at, f.last_at, f.count, f.evidence
  FROM security_findings f
  LEFT JOIN principals p ON p.id = f.principal_id
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN orgs o ON o.id = f.org_id
  WHERE hagane_current_principal() IS NULL AND f.enterprise_id = eid AND f.raised_at < until
    AND (f.raised_at, f.id) > (after_at, after_id)
  ORDER BY f.raised_at, f.id
  LIMIT lim
$$;

-- Everyone whose audit trail the enterprise has shredded: the exporter
-- blanks their rows as it writes the other tables.
CREATE FUNCTION hagane_audit_shredded_subjects(eid uuid) RETURNS uuid[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(array_agg(DISTINCT s.subject_id), '{}') FROM audit_shreds s
  WHERE hagane_current_principal() IS NULL AND s.enterprise_id = eid
$$;

-- +goose StatementBegin
DO $$
DECLARE f text;
BEGIN
  FOREACH f IN ARRAY ARRAY['hagane_audit_lakes_due(timestamptz)', 'hagane_audit_lake_tables(uuid, int)',
    'hagane_audit_lake_table_commit(uuid, int, text, text, text, timestamptz, text, timestamptz)',
    'hagane_audit_lake_table_result(uuid, int, text, text)', 'hagane_audit_lake_catalog_result(uuid, int, text, text)',
    'hagane_audit_lake_findings(uuid, timestamptz, uuid, timestamptz, int)', 'hagane_audit_shredded_subjects(uuid)'] LOOP
    EXECUTE 'REVOKE ALL ON FUNCTION ' || f || ' FROM PUBLIC';
    EXECUTE 'GRANT EXECUTE ON FUNCTION ' || f || ' TO hagane_app';
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION hagane_audit_shredded_subjects(uuid);
DROP FUNCTION hagane_audit_lake_findings(uuid, timestamptz, uuid, timestamptz, int);
DROP FUNCTION hagane_audit_lake_catalog_result(uuid, int, text, text);
DROP FUNCTION hagane_audit_lake_table_result(uuid, int, text, text);
DROP FUNCTION hagane_audit_lake_table_commit(uuid, int, text, text, text, timestamptz, text, timestamptz);
DROP FUNCTION hagane_audit_lake_tables(uuid, int);
DROP FUNCTION hagane_audit_lakes_due(timestamptz);
CREATE FUNCTION hagane_audit_lakes_due(now_ timestamptz)
RETURNS TABLE (enterprise_id uuid, slug text, warehouse text, region text, endpoint text, path_style boolean, auth text,
  access_key_id text, secret text, role_arn text, audience text, sts_endpoint text, generation int,
  metadata_location text, through_seq bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT l.enterprise_id, e.slug, l.warehouse, l.region, l.endpoint, l.path_style, l.auth, l.access_key_id, l.secret,
    l.role_arn, l.audience, l.sts_endpoint, l.generation, coalesce(l.metadata_location, ''), l.through_seq
  FROM audit_lakes l JOIN enterprises e ON e.id = l.enterprise_id
  WHERE hagane_current_principal() IS NULL AND l.enabled
    AND (l.last_attempt_at IS NULL OR l.last_attempt_at <= now_ - make_interval(mins => l.interval_minutes)
      OR EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = l.enterprise_id AND a.seq = l.through_seq + 10000)
      OR EXISTS (SELECT 1 FROM audit_lake_rewrites w WHERE w.enterprise_id = l.enterprise_id AND w.done_at IS NULL
                 AND w.generation = l.generation))
$$;
REVOKE ALL ON FUNCTION hagane_audit_lakes_due(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_lakes_due(timestamptz) TO hagane_app;
DROP TABLE audit_lake_tables;
DELETE FROM audit_lakes WHERE warehouse !~ '^s3://' OR mode = 'hosted' OR (auth = 'static' AND access_key_id = '');
ALTER TABLE audit_lakes
  DROP CONSTRAINT audit_lakes_warehouse, DROP CONSTRAINT audit_lakes_mode, DROP CONSTRAINT audit_lakes_auth,
  DROP CONSTRAINT audit_lakes_hosted, DROP CONSTRAINT audit_lakes_static, DROP CONSTRAINT audit_lakes_web_identity,
  DROP CONSTRAINT audit_lakes_tables, DROP CONSTRAINT audit_lakes_catalog,
  DROP COLUMN mode, DROP COLUMN tables, DROP COLUMN kms_key, DROP COLUMN tenant_id, DROP COLUMN client_id,
  DROP COLUMN service_account, DROP COLUMN catalog, DROP COLUMN catalog_uri, DROP COLUMN catalog_warehouse,
  DROP COLUMN catalog_namespace, DROP COLUMN catalog_id, DROP COLUMN catalog_auth, DROP COLUMN catalog_secret,
  DROP COLUMN catalog_scope, DROP COLUMN catalog_synced, DROP COLUMN catalog_error,
  ADD CONSTRAINT audit_lakes_warehouse_check CHECK (warehouse ~ '^s3://[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/.*)?$'),
  ADD CONSTRAINT audit_lakes_auth_check CHECK (auth IN ('static', 'web_identity')),
  ADD CONSTRAINT audit_lakes_check CHECK (auth <> 'static' OR (access_key_id <> '' AND secret <> '')),
  ADD CONSTRAINT audit_lakes_check1 CHECK (auth <> 'web_identity' OR role_arn <> '');
