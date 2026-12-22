-- +goose Up
-- What the reference worker needs to run continuously
-- (docs/decisions/reference-graphs.md, build order step 4).

------------------------------------------------------------------------------
-- Private module patterns, per organization
------------------------------------------------------------------------------
-- The worker sends module paths taken from tenants' external references to
-- a public proxy. A private module's name is information too, so an
-- organization's maintainers list the modules that are private, in
-- GOPRIVATE syntax (comma-separated path-prefix globs). The worker skips a
-- module any organization lists. Unset, everything a tenant uses is
-- fetched, as the go command does without GOPRIVATE.
CREATE TABLE org_private_modules (
    org_id     uuid PRIMARY KEY REFERENCES scopes (id),
    patterns   text NOT NULL CHECK (length(patterns) BETWEEN 1 AND 4096 AND patterns !~ '[[:cntrl:][:space:]]'),
    -- NULL when set by the operator.
    updated_by uuid REFERENCES principals (id),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose StatementBegin
CREATE FUNCTION cb_private_modules_on_root() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.scopes s WHERE s.id = NEW.org_id AND s.parent_id IS NULL) THEN
        RAISE EXCEPTION 'private module patterns belong to an organization root' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_private_modules_on_root() FROM PUBLIC;
CREATE TRIGGER org_private_modules_on_root BEFORE INSERT OR UPDATE OF org_id ON org_private_modules
    FOR EACH ROW EXECUTE FUNCTION cb_private_modules_on_root();

ALTER TABLE org_private_modules ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_private_modules FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON org_private_modules TO codeboard_operator USING (true) WITH CHECK (true);
-- Members anywhere in the organization read them (they decide what of the
-- organization's code is sent out); maintainers of the root itself change
-- them.
CREATE POLICY app_select ON org_private_modules FOR SELECT TO codeboard_app
    USING (org_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
CREATE POLICY app_insert ON org_private_modules FOR INSERT TO codeboard_app
    WITH CHECK (updated_by = cb_principal()
                AND org_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
CREATE POLICY app_update ON org_private_modules FOR UPDATE TO codeboard_app
    USING (org_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3))
    WITH CHECK (updated_by = cb_principal()
                AND org_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
CREATE POLICY app_delete ON org_private_modules FOR DELETE TO codeboard_app
    USING (org_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
-- The worker reads every organization's patterns, and nothing else about
-- the organization.
CREATE POLICY reference_select ON org_private_modules FOR SELECT TO codeboard_reference USING (true);
GRANT SELECT, INSERT, DELETE ON org_private_modules TO codeboard_app;
GRANT UPDATE (patterns, updated_by, updated_at) ON org_private_modules TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON org_private_modules TO codeboard_operator;
GRANT SELECT (org_id, patterns) ON org_private_modules TO codeboard_reference;

------------------------------------------------------------------------------
-- Ingest into the tier
------------------------------------------------------------------------------
-- The worker ingests through the same code as clients (internal/codegraph),
-- which resolves the scope, logs each commit's changes, enqueues symbol
-- embeddings and audits the ingest. Each is limited to the tier's rows.
GRANT SELECT ON scopes TO codeboard_reference;
GRANT SELECT, INSERT ON code_graph_changes TO codeboard_reference;
CREATE POLICY reference_own ON code_graph_changes TO codeboard_reference
    USING (org_id = (SELECT cb_reference_org())) WITH CHECK (org_id = (SELECT cb_reference_org()));
-- Embedding jobs for the tier's graphs, so dependency symbols are found by
-- meaning too. ON CONFLICT (dedupe_key) reads that column of the role's
-- own jobs.
GRANT SELECT ON embedding_models TO codeboard_reference;
GRANT INSERT, SELECT (dedupe_key) ON jobs TO codeboard_reference;
CREATE POLICY reference_insert_code ON jobs FOR INSERT TO codeboard_reference
    WITH CHECK (kind = 'embed_code' AND org_id = (SELECT cb_reference_org()));
CREATE POLICY reference_select_code ON jobs FOR SELECT TO codeboard_reference
    USING (kind = 'embed_code' AND org_id = (SELECT cb_reference_org()));
GRANT INSERT ON audit_events TO codeboard_reference;
CREATE POLICY reference_insert ON audit_events FOR INSERT TO codeboard_reference
    WITH CHECK (org_id = (SELECT cb_reference_org()) AND actor_id = cb_principal());

------------------------------------------------------------------------------
-- Fetches and resolution attempts
------------------------------------------------------------------------------
-- One row per dependency version the worker tried: what the archive held,
-- and when a failed fetch may be retried.
CREATE TABLE reference_fetches (
    ecosystem       text NOT NULL CHECK (ecosystem ~ '^[a-z][a-z0-9]{0,15}$'),
    package         text NOT NULL CHECK (length(package) BETWEEN 1 AND 512),
    version         text NOT NULL CHECK (length(version) BETWEEN 1 AND 128),
    status          text NOT NULL CHECK (status IN ('ok', 'failed')),
    -- The archive's checksum (Go: h1:) and how it was verified.
    hash            text CHECK (length(hash) <= 200),
    verified        text CHECK (verified IN ('sumdb', 'proxy')),
    -- Import paths asked for that the archive has no package for.
    missing         text[] NOT NULL DEFAULT '{}',
    attempts        integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error      text CHECK (length(last_error) <= 2000),
    next_attempt_at timestamptz,
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (ecosystem, package, version)
);
ALTER TABLE reference_fetches ENABLE ROW LEVEL SECURITY;
ALTER TABLE reference_fetches FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON reference_fetches TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY reference_all ON reference_fetches TO codeboard_reference USING (true) WITH CHECK (true);
GRANT SELECT, INSERT, UPDATE ON reference_fetches TO codeboard_reference;
GRANT SELECT, INSERT, UPDATE, DELETE ON reference_fetches TO codeboard_operator;

-- A use the worker looked for and did not find (a method the extractor
-- could not see, a package the version lacks) is marked, so it is not
-- looked up every pass; the mark is cleared when the version's graph
-- grows, and a tenant's re-ingest replaces the row unmarked.
ALTER TABLE code_external_refs ADD COLUMN resolve_attempted_at timestamptz;
CREATE INDEX code_external_refs_unresolved_idx ON code_external_refs (ecosystem, package, version)
    WHERE resolved_node IS NULL AND resolve_attempted_at IS NULL;

-- Tenants' rows only through these functions. 00030 let the reference
-- role select and update every organization's rows, limited by column
-- grants; but its own (tier) rows need every column for ingest, and
-- column grants cannot tell the two apart. So the role now reads and
-- writes the tier's rows like any other tier table (reference_own), and
-- touches tenants' rows only through fixed statements: which versions
-- are wanted, and resolving or marking the uses of one version.
DROP POLICY reference_resolve_select ON code_external_refs;
DROP POLICY reference_resolve_update ON code_external_refs;
REVOKE SELECT, UPDATE ON code_external_refs FROM codeboard_reference;
GRANT SELECT ON code_external_refs TO codeboard_reference;

-- Go versions with uses not yet looked up, in every organization, and the
-- package directories (target key prefixes) the uses name. Nothing about
-- who uses them.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_wanted_go()
RETURNS TABLE (package text, version text, dirs text[], uses bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT x.package, x.version,
           array_agg(DISTINCT split_part(x.target_key, '::', 1) ORDER BY split_part(x.target_key, '::', 1)),
           count(*)
    FROM public.code_external_refs x
    WHERE x.ecosystem = 'go' AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
    GROUP BY x.package, x.version
    ORDER BY x.package, x.version
$$;
-- +goose StatementEnd

-- Resolves the unresolved uses of ecosystem/package@version to the nodes
-- of the tier graph graph_id with their target keys (extracted: the exact
-- version), and returns how many.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_resolve(graph_id uuid, eco text, pkg text, ver text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_graphs g JOIN public.reference_tier t ON t.org_id = g.org_id
                   WHERE g.id = graph_id) THEN
        RAISE EXCEPTION 'uses resolve to graphs of the reference tier' USING ERRCODE = 'insufficient_privilege';
    END IF;
    UPDATE public.code_external_refs x
    SET resolved_node = nd.id, resolved_provenance = 'extracted', resolved_at = now()
    FROM public.code_nodes nd
    WHERE nd.graph_id = cb_reference_resolve.graph_id AND nd.key = x.target_key
      AND x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.resolved_node IS NULL;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd

-- Marks the still-unresolved uses of a version as looked up (attempted =
-- true) or clears the mark after its graph grew (false).
-- +goose StatementBegin
CREATE FUNCTION cb_reference_mark(eco text, pkg text, ver text, attempted boolean) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    IF attempted THEN
        UPDATE public.code_external_refs SET resolve_attempted_at = now()
        WHERE ecosystem = eco AND package = pkg AND version = ver AND resolved_node IS NULL AND resolve_attempted_at IS NULL;
    ELSE
        UPDATE public.code_external_refs SET resolve_attempted_at = NULL
        WHERE ecosystem = eco AND package = pkg AND version = ver AND resolved_node IS NULL AND resolve_attempted_at IS NOT NULL;
    END IF;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reference_wanted_go() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_resolve(uuid, text, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_mark(text, text, text, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_wanted_go() TO codeboard_reference;
GRANT EXECUTE ON FUNCTION cb_reference_resolve(uuid, text, text, text) TO codeboard_reference;
GRANT EXECUTE ON FUNCTION cb_reference_mark(text, text, text, boolean) TO codeboard_reference;

-- Losing the resolved node (its graph re-extracted without it) makes the
-- use unresolved and unattempted again.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_code_external_refs_resolved_public() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NEW.resolved_node IS NULL THEN
        NEW.resolved_provenance := NULL;
        NEW.resolved_at := NULL;
        IF TG_OP = 'UPDATE' AND OLD.resolved_node IS NOT NULL THEN
            NEW.resolve_attempted_at := NULL;
        END IF;
        RETURN NEW;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM public.code_nodes n JOIN public.reference_tier t ON t.org_id = n.org_id
        WHERE n.id = NEW.resolved_node) THEN
        RAISE EXCEPTION 'external references resolve to nodes of the reference tier'
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    IF NEW.resolved_provenance IS NULL THEN
        RAISE EXCEPTION 'a resolved external reference needs a provenance' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

------------------------------------------------------------------------------
-- The checksum database's latest signed tree
------------------------------------------------------------------------------
-- golang.org/x/mod/sumdb keeps the newest signed tree head it has verified
-- and refuses one that does not extend it, which is what detects a
-- database serving different trees to different clients. Kept across
-- restarts so a restarted worker cannot be rolled back.
CREATE TABLE reference_sumdb_state (
    name       text PRIMARY KEY CHECK (length(name) BETWEEN 1 AND 300),
    value      bytea NOT NULL CHECK (octet_length(value) <= 65536),
    updated_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE reference_sumdb_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE reference_sumdb_state FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON reference_sumdb_state TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY reference_all ON reference_sumdb_state TO codeboard_reference USING (true) WITH CHECK (true);
GRANT SELECT, INSERT, UPDATE ON reference_sumdb_state TO codeboard_reference;
GRANT SELECT, INSERT, UPDATE, DELETE ON reference_sumdb_state TO codeboard_operator;
