-- +goose NO TRANSACTION
-- +goose Up
-- Project the two partitions of code_nodes and code_edges (00055) as two
-- pgGraph graphs: default, the tenant partitions, and reference, the
-- dependency tier (docs/decisions/graph-projection-maintenance.md, part 2).
-- Each is built and maintained alone: on a copy of the LAN database,
-- maintaining default took 15 to 20 s instead of 89 to 94 s for the
-- combined projection, and reference (63 s) changes only when the reference
-- worker ingests. Outside a transaction, as 00011 and 00051: graph.build()
-- refuses the transaction that changed the registration.

SELECT graph.add_table(
    table_name    := 'public.code_nodes_tenant'::regclass,
    id_column     := 'id',
    columns       := ARRAY['name', 'qualified_name', 'kind', 'file_path'],
    tenant_column := 'graph_id');
SELECT graph.add_filter_column('public.code_nodes_tenant'::regclass, 'graph_id', 'uuid');
SELECT graph.add_filter_column('public.code_nodes_tenant'::regclass, 'kind', 'text');
SELECT graph.add_edge(
    from_table    := 'public.code_edges_tenant'::regclass,
    from_column   := 'src',
    to_table      := 'public.code_nodes_tenant'::regclass,
    to_column     := 'dst',
    label         := 'related',
    bidirectional := false,
    weight_column := 'confidence',
    label_column  := 'kind');
SELECT 1 FROM graph.build();

-- global, as the default graph is: pgGraph checks a graph's grants against
-- the exact role, not its members, so the graph worker's login (a member
-- of codeboard_graph) would not see a graph of kind user. Every identified
-- principal may read the tier anyway (app_select_reference).
SELECT 1 FROM graph.create_graph('reference', graph_kind := 'global');
SELECT graph.add_table_to_graph('reference', 'public.code_nodes_reference'::regclass, 'id',
    ARRAY['name', 'qualified_name', 'kind', 'file_path'], 'graph_id');
SELECT graph.add_filter_column_to_graph('reference', 'public.code_nodes_reference'::regclass, 'graph_id', 'uuid');
SELECT graph.add_filter_column_to_graph('reference', 'public.code_nodes_reference'::regclass, 'kind', 'text');
SELECT graph.add_edge_to_graph('reference', 'public.code_edges_reference'::regclass, 'src',
    'public.code_nodes_reference'::regclass, 'dst', 'related', false, 'confidence', 'kind');
SELECT 1 FROM graph.build_graph('reference');
SELECT 1 FROM graph.grant_graph('reference', 'codeboard_app', 'read');
SELECT 1 FROM graph.grant_graph('reference', 'codeboard_graph_reader', 'read');
-- The graph worker maintains it (codegraph.Maintainer.maintainReference).
SELECT 1 FROM graph.grant_graph('reference', 'codeboard_graph', 'read');
SELECT 1 FROM graph.grant_graph('reference', 'codeboard_graph', 'build');
-- The reader functions select a graph (graph.select_graph), which reads
-- pgGraph's grants, quotas and projection catalog as their owner.
GRANT SELECT ON graph._graph_grants, graph._graph_quotas, graph._projection_heads, graph._projection_generations,
    graph._sync_watermarks TO codeboard_graph_reader;
-- The graph worker maintains the reference graph by name
-- (graph.maintenance_graph), which selects it.
GRANT SELECT ON graph._graph_grants, graph._graph_quotas TO codeboard_graph;

-- How far each graph's projection reaches in the sync log (00053 kept one
-- row, for the one projection).
CREATE TABLE code_graph_projections (
    graph_name     text PRIMARY KEY CHECK (graph_name IN ('default', 'reference')),
    sync_watermark bigint NOT NULL DEFAULT 0,
    maintained_at  timestamptz
);
INSERT INTO code_graph_projections (graph_name) VALUES ('default'), ('reference');
DROP TABLE code_graph_projection;
GRANT SELECT, UPDATE (sync_watermark, maintained_at) ON code_graph_projections TO codeboard_graph;
GRANT SELECT ON code_graph_projections TO codeboard_graph_reader;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_graph_traverse(graph uuid, seed uuid, max_depth integer, edge_types text[], direction text, max_rows integer)
RETURNS TABLE (node_id uuid, depth integer, capped boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET graph.tenant_setting = 'app.graph_tenant'
SET graph.enforce_tenant_scope = on
SET graph.enabled = on
SET graph.query_freshness = 'off'
AS $$
DECLARE nodes oid;
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
    -- The graph holding this graph's tier, and its partition of code_nodes
    -- (00055, 00056). A backend has one graph loaded: selecting the other
    -- reloads it, so dependency reads use connections of their own
    -- (codegraph.Service.DependencyPool).
    IF EXISTS (SELECT 1 FROM public.code_graphs g WHERE g.id = graph AND g.org_id IS NOT DISTINCT FROM public.cb_reference_org()) THEN
        PERFORM graph.select_graph('reference');
        nodes := 'public.code_nodes_reference'::regclass::oid;
    ELSE
        PERFORM graph.select_graph('default');
        nodes := 'public.code_nodes_tenant'::regclass::oid;
    END IF;
    -- The last built projection, unless the transaction asks for pending
    -- changes to be applied first (codeboard.graph_freshness).
    IF current_setting('codeboard.graph_freshness', true) = 'apply_pending_sync' THEN
        PERFORM set_config('graph.query_freshness', 'apply_pending_sync', true);
    END IF;
    BEGIN
        RETURN QUERY
            SELECT t.node_id::uuid, t.depth, t.capped
            FROM graph.traverse(nodes, seed::text, max_depth, edge_types, direction,
                                NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text,
                                true, false, max_rows, 0::integer, 100000::integer, 100000::integer) t
            JOIN public.code_nodes n ON n.id = t.node_id::uuid AND n.graph_id = graph
            ORDER BY t.depth;
    EXCEPTION WHEN no_data_found THEN
        -- A node added since the projection was built (cb_graph_stale says so):
        -- it reaches nothing yet.
        RETURN;
    END;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_graph_shortest_path(graph uuid, src uuid, dst uuid, max_depth integer, edge_types text[])
RETURNS TABLE (node_id uuid, edge_label text, step integer)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET graph.tenant_setting = 'app.graph_tenant'
SET graph.enforce_tenant_scope = on
SET graph.enabled = on
SET graph.query_freshness = 'off'
SET graph.query_memory_mb = 256
AS $$
DECLARE nodes oid;
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
    -- The graph holding this graph's tier, and its partition of code_nodes
    -- (00055, 00056). A backend has one graph loaded: selecting the other
    -- reloads it, so dependency reads use connections of their own
    -- (codegraph.Service.DependencyPool).
    IF EXISTS (SELECT 1 FROM public.code_graphs g WHERE g.id = graph AND g.org_id IS NOT DISTINCT FROM public.cb_reference_org()) THEN
        PERFORM graph.select_graph('reference');
        nodes := 'public.code_nodes_reference'::regclass::oid;
    ELSE
        PERFORM graph.select_graph('default');
        nodes := 'public.code_nodes_tenant'::regclass::oid;
    END IF;
    -- The last built projection, unless the transaction asks for pending
    -- changes to be applied first (codeboard.graph_freshness).
    IF current_setting('codeboard.graph_freshness', true) = 'apply_pending_sync' THEN
        PERFORM set_config('graph.query_freshness', 'apply_pending_sync', true);
    END IF;
    IF edge_types IS NULL THEN
        BEGIN
            RETURN QUERY
                WITH p AS (
                    SELECT sp.node_id::uuid AS node_id, coalesce(sp.edge_label, '') AS edge_label, sp.step::integer AS step
                    FROM graph.shortest_path(nodes, src::text, nodes, dst::text,
                                             max_depth, false) sp)
                SELECT p.node_id, p.edge_label, p.step FROM p
                WHERE NOT EXISTS (SELECT 1 FROM p q LEFT JOIN public.code_nodes n ON n.id = q.node_id AND n.graph_id = graph
                                  WHERE n.id IS NULL)
                ORDER BY p.step;
        EXCEPTION WHEN no_data_found THEN
            -- A node added since the projection was built (cb_graph_stale says so):
            -- it reaches nothing yet.
            RETURN;
        END;
    ELSE
        BEGIN
            RETURN QUERY
                WITH p AS (
                    SELECT sp.node_id::uuid AS node_id, coalesce(sp.edge_label, '') AS edge_label, sp.step::integer AS step
                    FROM graph.shortest_path(nodes, src::text, nodes, dst::text,
                                             max_depth, false, edge_types) sp)
                SELECT p.node_id, p.edge_label, p.step FROM p
                WHERE NOT EXISTS (SELECT 1 FROM p q LEFT JOIN public.code_nodes n ON n.id = q.node_id AND n.graph_id = graph
                                  WHERE n.id IS NULL)
                ORDER BY p.step;
        EXCEPTION WHEN no_data_found THEN
            -- A node added since the projection was built (cb_graph_stale says so):
            -- it reaches nothing yet.
            RETURN;
        END;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_graph_stale(graph uuid) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE watermark bigint; tier boolean;
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF current_setting('codeboard.graph_freshness', true) = 'apply_pending_sync' THEN
        RETURN false;
    END IF;
    SELECT g.org_id IS NOT DISTINCT FROM public.cb_reference_org() INTO tier FROM public.code_graphs g WHERE g.id = graph;
    SELECT p.sync_watermark INTO watermark FROM public.code_graph_projections p
    WHERE p.graph_name = CASE WHEN tier THEN 'reference' ELSE 'default' END;
    RETURN EXISTS (
        SELECT 1 FROM graph._sync_log l
        WHERE l.id > coalesce(watermark, 0)
          AND (l.table_name IN ('public.code_edges_tenant', 'public.code_edges_reference') OR l.op <> 'U')
          AND coalesce(l.new_row->>'graph_id', l.old_row->>'graph_id') = graph::text);
END
$$;
-- +goose StatementEnd
