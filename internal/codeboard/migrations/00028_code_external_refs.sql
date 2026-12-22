-- +goose Up
-- External references (docs/decisions/reference-graphs.md, build order step
-- 2): uses of symbols in dependencies outside the corpus. Edges never cross
-- graphs (cb_code_edges_same_graph), so each use is a row owned by the
-- tenant graph that names its target by key in the dependency version's
-- graph. The reference worker fills in the resolved node once that graph
-- exists; until then, and for versions never fetched, the row stays
-- unresolved, so a later fetch can still resolve it.

CREATE TABLE code_external_refs (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id              uuid NOT NULL,
    scope_id            uuid NOT NULL,
    graph_id            uuid NOT NULL,
    -- The using node; its graph is the row's (code_external_refs_same_graph).
    src                 uuid NOT NULL REFERENCES code_nodes (id) ON DELETE CASCADE,
    kind                text NOT NULL CHECK (kind ~ '^[a-z][a-z0-9_]{0,31}$'),
    -- The dependency as its dependency node names it: "go" and the module
    -- path, "cargo" and the crate.
    ecosystem           text NOT NULL CHECK (ecosystem ~ '^[a-z][a-z0-9]{0,15}$'),
    package             text NOT NULL CHECK (length(package) BETWEEN 1 AND 512),
    -- The version the using file's manifest requires; '' when none says.
    version             text NOT NULL DEFAULT '' CHECK (length(version) <= 128),
    -- The symbol's key in the dependency version's graph.
    target_key          text NOT NULL CHECK (length(target_key) BETWEEN 1 AND 2048),
    -- File whose extraction produced the row, replaced with it on ingest.
    origin_path         text NOT NULL CHECK (length(origin_path) BETWEEN 1 AND 4096),
    line                integer CHECK (line >= 1),
    -- Resolution, written by the reference worker only (no app grant):
    -- extracted for the exact version, inferred for the nearest one.
    resolved_node       uuid REFERENCES code_nodes (id) ON DELETE SET NULL,
    resolved_provenance text CHECK (resolved_provenance IN ('extracted', 'inferred')),
    resolved_at         timestamptz,
    UNIQUE (graph_id, src, kind, ecosystem, package, target_key),
    FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs (id, scope_id) ON DELETE CASCADE,
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_external_refs_src_idx ON code_external_refs (src);
CREATE INDEX code_external_refs_graph_origin_idx ON code_external_refs (graph_id, origin_path);
-- The reference worker's lookup: which uses a dependency version has.
CREATE INDEX code_external_refs_target_idx ON code_external_refs (ecosystem, package, version);
CREATE INDEX code_external_refs_resolved_idx ON code_external_refs (resolved_node) WHERE resolved_node IS NOT NULL;

-- The using node must belong to the row's graph. SECURITY DEFINER so the
-- check cannot be satisfied by hiding a node from the caller with RLS.
-- +goose StatementBegin
CREATE FUNCTION cb_code_external_refs_same_graph() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_nodes n WHERE n.id = NEW.src AND n.graph_id = NEW.graph_id) THEN
        RAISE EXCEPTION 'external reference source must belong to graph %', NEW.graph_id
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_code_external_refs_same_graph() FROM PUBLIC;
CREATE TRIGGER code_external_refs_same_graph BEFORE INSERT OR UPDATE OF src, graph_id ON code_external_refs
    FOR EACH ROW EXECUTE FUNCTION cb_code_external_refs_same_graph();

-- Same model as code_edges (00010): readable with the graph, including by
-- inherited readers; written by writers on the owning scope on ingest.
ALTER TABLE code_external_refs ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_external_refs FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON code_external_refs TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY app_select ON code_external_refs FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
CREATE POLICY app_insert ON code_external_refs FOR INSERT TO codeboard_app
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
CREATE POLICY app_delete ON code_external_refs FOR DELETE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));

-- Rows are derived from the repository, like edges, so writers delete them.
-- The app inserts the extracted columns only and never updates: a tenant
-- must not claim a resolution into another graph.
GRANT SELECT, DELETE ON code_external_refs TO codeboard_app;
GRANT INSERT (org_id, scope_id, graph_id, src, kind, ecosystem, package, version, target_key, origin_path, line)
    ON code_external_refs TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_external_refs TO codeboard_operator;
