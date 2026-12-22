-- +goose Up
-- Callbacks through dependencies (docs/decisions/reference-graphs.md,
-- build order step 5): tests that reach tenant code only through a
-- dependency (rootCmd.Execute() running a RunE, a Connect handler running
-- its implementation) get "through" calls edges in the tenant graph.
--
--   * Tenants' "binds" external references name the tenant function handed
--     to the dependency (bound_node).
--   * The reference worker summarises, per dependency function, the
--     callback fields it may end up invoking (code_callback_summaries).
--   * The graph worker joins the two and writes inferred calls edges with
--     origin .codeboard/through, and which dependency function each goes
--     through (code_edge_vias).

------------------------------------------------------------------------------
-- Bindings
------------------------------------------------------------------------------
ALTER TABLE code_external_refs ADD COLUMN bound_node uuid REFERENCES code_nodes (id) ON DELETE CASCADE;
ALTER TABLE code_external_refs DROP CONSTRAINT code_external_refs_graph_id_src_kind_ecosystem_package_targ_key;
CREATE UNIQUE INDEX code_external_refs_identity_idx ON code_external_refs
    (graph_id, src, kind, ecosystem, package, target_key, bound_node) NULLS NOT DISTINCT;
CREATE INDEX code_external_refs_bound_idx ON code_external_refs (bound_node) WHERE bound_node IS NOT NULL;
GRANT INSERT (bound_node) ON code_external_refs TO codeboard_app, codeboard_reference;

-- The using node and the bound node both belong to the row's graph.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_code_external_refs_same_graph() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_nodes n WHERE n.id = NEW.src AND n.graph_id = NEW.graph_id) THEN
        RAISE EXCEPTION 'external reference source must belong to graph %', NEW.graph_id
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    IF NEW.bound_node IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM public.code_nodes n WHERE n.id = NEW.bound_node AND n.graph_id = NEW.graph_id) THEN
        RAISE EXCEPTION 'a bound function must belong to graph %', NEW.graph_id
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER code_external_refs_same_graph ON code_external_refs;
CREATE TRIGGER code_external_refs_same_graph BEFORE INSERT OR UPDATE OF src, graph_id, bound_node ON code_external_refs
    FOR EACH ROW EXECUTE FUNCTION cb_code_external_refs_same_graph();

-- A binding of an argument names its slot "F#i": it resolves to F. A graph
-- whose uses resolve is due for analytics, which writes its through edges.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_resolve(graph_id uuid, eco text, pkg text, ver text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_graphs g JOIN public.reference_tier t ON t.org_id = g.org_id
                   WHERE g.id = graph_id) THEN
        RAISE EXCEPTION 'uses resolve to graphs of the reference tier' USING ERRCODE = 'insufficient_privilege';
    END IF;
    WITH resolved AS (
        UPDATE public.code_external_refs x
        SET resolved_node = nd.id, resolved_provenance = 'extracted', resolved_at = now()
        FROM public.code_nodes nd
        WHERE nd.graph_id = cb_reference_resolve.graph_id AND nd.key = split_part(x.target_key, '#', 1)
          AND x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.resolved_node IS NULL
        RETURNING x.graph_id),
    due AS (
        UPDATE public.code_graphs g SET analytics_due = true
        FROM (SELECT DISTINCT r.graph_id FROM resolved r) d
        WHERE g.id = d.graph_id
        RETURNING g.id)
    SELECT count(*) INTO n FROM resolved;
    RETURN n;
END;
$$;
-- +goose StatementEnd

------------------------------------------------------------------------------
-- Callback summaries, per dependency graph
------------------------------------------------------------------------------
-- func_node (a function or method of a tier graph) may invoke the callback
-- field slot_node, directly or through its calls within that graph.
-- Argument slots need no rows: a function's attrs.invokes_params lists the
-- arguments it calls.
CREATE TABLE code_callback_summaries (
    org_id    uuid NOT NULL,
    scope_id  uuid NOT NULL,
    graph_id  uuid NOT NULL,
    func_node uuid NOT NULL REFERENCES code_nodes (id) ON DELETE CASCADE,
    slot_node uuid NOT NULL REFERENCES code_nodes (id) ON DELETE CASCADE,
    PRIMARY KEY (func_node, slot_node),
    FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs (id, scope_id) ON DELETE CASCADE,
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_callback_summaries_graph_idx ON code_callback_summaries (graph_id);
ALTER TABLE code_callback_summaries ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_callback_summaries FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON code_callback_summaries TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY reference_own ON code_callback_summaries TO codeboard_reference
    USING (org_id = (SELECT cb_reference_org())) WITH CHECK (org_id = (SELECT cb_reference_org()));
CREATE POLICY app_select_reference ON code_callback_summaries FOR SELECT TO codeboard_app
    USING (org_id = (SELECT cb_reference_org() WHERE cb_principal() IS NOT NULL));
CREATE POLICY graph_select ON code_callback_summaries FOR SELECT TO codeboard_graph USING (true);
GRANT SELECT, INSERT, DELETE ON code_callback_summaries TO codeboard_reference;
GRANT SELECT ON code_callback_summaries TO codeboard_app, codeboard_graph;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_callback_summaries TO codeboard_operator;

------------------------------------------------------------------------------
-- Through edges, written by the graph worker
------------------------------------------------------------------------------
-- The graph worker reads tenants' external references (it already reads
-- every graph's nodes and edges) and writes calls edges with origin
-- .codeboard/through, and only those: no other origin, kind or provenance.
GRANT SELECT ON code_external_refs TO codeboard_graph;
CREATE POLICY graph_select ON code_external_refs FOR SELECT TO codeboard_graph USING (true);
CREATE POLICY graph_insert_through ON code_edges FOR INSERT TO codeboard_graph
    WITH CHECK (kind = 'calls' AND provenance = 'inferred' AND origin_path = '.codeboard/through');
CREATE POLICY graph_delete_through ON code_edges FOR DELETE TO codeboard_graph
    USING (origin_path = '.codeboard/through');
GRANT SELECT (origin_path) ON code_edges TO codeboard_graph;

-- Clients cannot write edges under that origin (a file of that path would
-- otherwise pass ingest validation).
ALTER POLICY app_insert ON code_edges TO codeboard_app
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2)
                AND kind <> 'semantically_similar_to' AND origin_path <> '.codeboard/through');

-- Which dependency function each through edge goes through.
CREATE TABLE code_edge_vias (
    edge_id  uuid PRIMARY KEY REFERENCES code_edges (id) ON DELETE CASCADE,
    org_id   uuid NOT NULL,
    scope_id uuid NOT NULL,
    graph_id uuid NOT NULL,
    via_node uuid NOT NULL REFERENCES code_nodes (id) ON DELETE CASCADE,
    FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs (id, scope_id) ON DELETE CASCADE,
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_edge_vias_graph_idx ON code_edge_vias (graph_id);
-- The edge is a through edge of the row's graph; the via node is in the
-- reference tier.
-- +goose StatementBegin
CREATE FUNCTION cb_code_edge_vias_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_edges e WHERE e.id = NEW.edge_id AND e.graph_id = NEW.graph_id
                   AND e.origin_path = '.codeboard/through') THEN
        RAISE EXCEPTION 'vias describe through edges of graph %', NEW.graph_id USING ERRCODE = 'foreign_key_violation';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM public.code_nodes n JOIN public.reference_tier t ON t.org_id = n.org_id
                   WHERE n.id = NEW.via_node) THEN
        RAISE EXCEPTION 'a via is a node of the reference tier' USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_code_edge_vias_check() FROM PUBLIC;
CREATE TRIGGER code_edge_vias_check BEFORE INSERT OR UPDATE ON code_edge_vias
    FOR EACH ROW EXECUTE FUNCTION cb_code_edge_vias_check();
ALTER TABLE code_edge_vias ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_edge_vias FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON code_edge_vias TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY app_select ON code_edge_vias FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
CREATE POLICY graph_all ON code_edge_vias TO codeboard_graph USING (true) WITH CHECK (true);
GRANT SELECT ON code_edge_vias TO codeboard_app;
GRANT SELECT, INSERT, DELETE ON code_edge_vias TO codeboard_graph;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_edge_vias TO codeboard_operator;
