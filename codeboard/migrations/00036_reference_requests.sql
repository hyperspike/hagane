-- +goose Up
-- Upgrade impact (docs/decisions/reference-graphs.md, build order step 8)
-- compares the version a graph uses with one it might move to, which the
-- tier may not hold yet. Asking for it files a request the reference
-- worker serves like a use waiting on it. A request records the
-- dependency version and the package directories wanted, never who asked:
-- the tier says what some graph needs, not whose.

CREATE TABLE reference_requests (
    ecosystem    text NOT NULL CHECK (ecosystem ~ '^[a-z][a-z0-9]{0,15}$'),
    package      text NOT NULL CHECK (length(package) BETWEEN 1 AND 512),
    version      text NOT NULL CHECK (length(version) BETWEEN 1 AND 128),
    dirs         text[] NOT NULL DEFAULT '{}' CHECK (cardinality(dirs) <= 1000),
    requested_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (ecosystem, package, version)
);
ALTER TABLE reference_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE reference_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON reference_requests TO codeboard_operator USING (true) WITH CHECK (true);
-- Any authenticated principal files one; nobody but the worker reads them.
CREATE POLICY app_insert ON reference_requests FOR INSERT TO codeboard_app WITH CHECK (cb_principal() IS NOT NULL);
CREATE POLICY reference_all ON reference_requests TO codeboard_reference USING (true) WITH CHECK (true);
GRANT INSERT (ecosystem, package, version, dirs) ON reference_requests TO codeboard_app;
GRANT SELECT, DELETE ON reference_requests TO codeboard_reference;
GRANT SELECT, INSERT, DELETE ON reference_requests TO codeboard_operator;

-- Whether a dependency version could be fetched, so the tool can say
-- why one never arrives. These name public versions only, like the tier.
GRANT SELECT (ecosystem, package, version, status, last_error, next_attempt_at) ON reference_fetches TO codeboard_app;
CREATE POLICY app_select ON reference_fetches FOR SELECT TO codeboard_app USING (cb_principal() IS NOT NULL);
