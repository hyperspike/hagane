-- +goose Up
-- Vulnerability advisories (docs/decisions/dependency-advisories.md): OSV
-- records, fetched in bulk by the reference worker or imported with
-- `codeboard advisories import`. Public data holding nothing of any
-- tenant, like reference_fetches: the reference role writes it, every
-- authenticated principal reads it. Matches are computed when read, from
-- each graph's dependency nodes and external references, so no tenant
-- table derives from these.
CREATE TABLE advisories (
    id                text PRIMARY KEY CHECK (id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$'),
    modified          timestamptz NOT NULL,
    published         timestamptz,
    withdrawn         timestamptz,
    aliases           text[] NOT NULL DEFAULT '{}' CHECK (cardinality(aliases) <= 50),
    summary           text NOT NULL DEFAULT '' CHECK (length(summary) <= 2000),
    details           text NOT NULL DEFAULT '' CHECK (length(details) <= 20000),
    -- OSV severity entries as given ([{type, score}]); no score recomputed.
    severity          jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(severity) = 'array'),
    -- The database's own label (GHSA: LOW, MODERATE, HIGH, CRITICAL).
    database_severity text NOT NULL DEFAULT '' CHECK (length(database_severity) <= 32),
    raw               jsonb NOT NULL CHECK (octet_length(raw::text) <= 4194304),
    imported_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX advisories_aliases_idx ON advisories USING gin (aliases);

CREATE TABLE advisory_affected (
    advisory_id text NOT NULL REFERENCES advisories (id) ON DELETE CASCADE,
    ord         integer NOT NULL CHECK (ord >= 0),
    -- Codeboard's ecosystem and the package as dependency nodes name it
    -- (PyPI in PEP 503 form, NuGet ids lower-cased).
    ecosystem   text NOT NULL CHECK (ecosystem IN ('go', 'cargo', 'npm', 'pypi', 'maven', 'nuget')),
    package     text NOT NULL CHECK (length(package) BETWEEN 1 AND 1024),
    -- OSV ranges ([{type, events: [{kind, version}]}]) and listed versions.
    ranges      jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(ranges) = 'array'),
    versions    text[] NOT NULL DEFAULT '{}',
    -- Vulnerable declarations, as dependency graph nodes answer to them.
    symbols     text[] NOT NULL DEFAULT '{}' CHECK (cardinality(symbols) <= 500),
    PRIMARY KEY (advisory_id, ord)
);
CREATE INDEX advisory_affected_package_idx ON advisory_affected (ecosystem, package);

-- Each ecosystem's bulk download: its ETag, when it was last checked, and
-- what the last import read.
CREATE TABLE advisory_sources (
    ecosystem   text PRIMARY KEY CHECK (ecosystem IN ('go', 'cargo', 'npm', 'pypi', 'maven', 'nuget')),
    etag        text CHECK (length(etag) <= 256),
    checked_at  timestamptz,
    imported_at timestamptz,
    records     integer NOT NULL DEFAULT 0,
    skipped     integer NOT NULL DEFAULT 0,
    last_error  text CHECK (length(last_error) <= 2000)
);

ALTER TABLE advisories ENABLE ROW LEVEL SECURITY;
ALTER TABLE advisories FORCE ROW LEVEL SECURITY;
ALTER TABLE advisory_affected ENABLE ROW LEVEL SECURITY;
ALTER TABLE advisory_affected FORCE ROW LEVEL SECURITY;
ALTER TABLE advisory_sources ENABLE ROW LEVEL SECURITY;
ALTER TABLE advisory_sources FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON advisories TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY operator_all ON advisory_affected TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY operator_all ON advisory_sources TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY reference_all ON advisories TO codeboard_reference USING (true) WITH CHECK (true);
CREATE POLICY reference_all ON advisory_affected TO codeboard_reference USING (true) WITH CHECK (true);
CREATE POLICY reference_all ON advisory_sources TO codeboard_reference USING (true) WITH CHECK (true);
CREATE POLICY app_select ON advisories FOR SELECT TO codeboard_app USING (cb_principal() IS NOT NULL);
CREATE POLICY app_select ON advisory_affected FOR SELECT TO codeboard_app USING (cb_principal() IS NOT NULL);
CREATE POLICY app_select ON advisory_sources FOR SELECT TO codeboard_app USING (cb_principal() IS NOT NULL);
GRANT SELECT, INSERT, UPDATE, DELETE ON advisories, advisory_affected, advisory_sources TO codeboard_reference;
GRANT SELECT, INSERT, UPDATE, DELETE ON advisories, advisory_affected, advisory_sources TO codeboard_operator;
GRANT SELECT ON advisories, advisory_affected, advisory_sources TO codeboard_app;
