-- +goose NO TRANSACTION
-- +goose Up
-- Graph traversal through reader functions
-- (docs/decisions/graph-reader-functions.md).
--
-- pgGraph's default graph.rls_mode = enforce intersects the topology with
-- the caller's visible rows on every query: as cb_app, a hub traverse took
-- more than 60 s where a reader that bypasses RLS took 17 ms
-- (research/perf/graph-queries-2026-12-01.md). legacy_bypass is refused to
-- non-superusers. So traversal moves into SECURITY DEFINER functions owned
-- by codeboard_graph_reader, a NOLOGIN role with BYPASSRLS, which:
--   - check the caller's read access to the graph with the predicates of
--     the policies they bypass (cb_graph_readable);
--   - name the graph as pgGraph's tenant themselves;
--   - pin the tenancy settings a caller could relax;
--   - return only nodes of that graph, and no path that leaves it
--     (pgGraph 1.2.1 does not apply tenancy to shortest_path).
-- code_nodes is registered again with graph_id as its tenant column, so a
-- search stays in the graph named. With a tenant column, pgGraph refuses
-- tenant-less queries: the app's direct calls stop working, and
-- internal/codegraph calls these functions instead.
--
-- Runs outside a transaction, as 00011 does: graph.build() refuses to run
-- in the transaction that changed the registration. Creating the role
-- needs a superuser (see below). Until the server runs a binary that calls
-- the functions, its graph traversals fail: pgGraph refuses their
-- tenant-less queries.

-- Registration, in place, so the grants on the default graph (00011,
-- 00012, 00031) stay.
SELECT graph.remove_edge('related');
SELECT graph.remove_table('public.code_nodes'::regclass);
SELECT graph.add_table(
    table_name    := 'public.code_nodes'::regclass,
    id_column     := 'id',
    columns       := ARRAY['name', 'qualified_name', 'kind', 'file_path'],
    tenant_column := 'graph_id');
SELECT graph.add_filter_column('public.code_nodes'::regclass, 'graph_id', 'uuid');
SELECT graph.add_filter_column('public.code_nodes'::regclass, 'kind', 'text');
SELECT graph.add_edge(
    from_table    := 'public.code_edges'::regclass,
    from_column   := 'src',
    to_table      := 'public.code_nodes'::regclass,
    to_column     := 'dst',
    label         := 'related',
    bidirectional := false,
    weight_column := 'confidence',
    label_column  := 'kind');
SELECT 1 FROM graph.build();

-- Creating a BYPASSRLS role needs a superuser. Where migrations run as a
-- non-superuser operator, a superuser runs, before this migration:
--   CREATE ROLE codeboard_graph_reader NOLOGIN BYPASSRLS;
--   GRANT codeboard_graph_reader TO <operator role>;
-- (the grant lets the operator make it the functions' owner). Whoever
-- created it, it must have exactly these attributes.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'codeboard_graph_reader') THEN
        BEGIN
            CREATE ROLE codeboard_graph_reader NOLOGIN NOSUPERUSER BYPASSRLS NOCREATEDB NOCREATEROLE;
        EXCEPTION
            WHEN duplicate_object OR unique_violation THEN NULL;
            WHEN insufficient_privilege THEN
                RAISE EXCEPTION 'creating codeboard_graph_reader (NOLOGIN BYPASSRLS) needs a superuser'
                    USING HINT = 'Have a superuser run: CREATE ROLE codeboard_graph_reader NOLOGIN BYPASSRLS; GRANT codeboard_graph_reader TO '
                                 || quote_ident(current_user) || '; then migrate again (docs/operations/deploy.md).';
        END;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'codeboard_graph_reader'
               AND (rolcanlogin OR rolsuper OR NOT rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) THEN
        RAISE EXCEPTION 'codeboard_graph_reader must be NOLOGIN NOSUPERUSER BYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION';
    END IF;
END;
$$;
-- +goose StatementEnd

-- What the functions read, as their owner.
GRANT SELECT ON code_graphs, code_nodes, scope_access TO codeboard_graph_reader;
GRANT EXECUTE ON FUNCTION cb_principal(), cb_org_ok(uuid), cb_reference_org() TO codeboard_graph_reader;
GRANT USAGE ON SCHEMA graph TO codeboard_graph_reader;
GRANT SELECT ON graph._graphs, graph._sync_log, graph._sync_buffer TO codeboard_graph_reader;
SELECT 1 FROM graph.grant_graph('default', 'codeboard_graph_reader', 'read');

-- Whether the caller may read graph: code_graphs.app_select (the caller's
-- scope_access rows, which scope_access.app_select limits to the acting
-- organization) or app_select_reference (the dependency tier, for any
-- identified caller). Keep it equal to those policies:
-- TestGraphReaderAccessMatchesRLS fails when they diverge.
-- +goose StatementBegin
CREATE FUNCTION cb_graph_readable(graph uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT public.cb_principal() IS NOT NULL AND EXISTS (
        SELECT 1 FROM public.code_graphs g
        WHERE g.id = graph
          AND (g.scope_id IN (SELECT a.scope_id FROM public.scope_access a
                              WHERE a.principal_id = public.cb_principal() AND public.cb_org_ok(a.org_id))
               OR g.org_id = public.cb_reference_org()))
$$;
-- +goose StatementEnd

-- traverse is pgGraph's breadth-first traversal from seed within graph,
-- with the arguments codegraph.traverseSQL passed: depth, edge kinds (NULL
-- for all), direction ('out' or 'in') and the most rows to return.
-- +goose StatementBegin
CREATE FUNCTION cb_graph_traverse(graph uuid, seed uuid, max_depth integer, edge_types text[], direction text, max_rows integer)
RETURNS TABLE (node_id uuid, depth integer, capped boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET graph.tenant_setting = 'app.graph_tenant'
SET graph.enforce_tenant_scope = on
SET graph.enabled = on
AS $$
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
    RETURN QUERY
        SELECT t.node_id::uuid, t.depth, t.capped
        FROM graph.traverse('public.code_nodes'::regclass::oid, seed::text, max_depth, edge_types, direction,
                            NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text,
                            true, false, max_rows, 0::integer, 100000::integer, 100000::integer) t
        JOIN public.code_nodes n ON n.id = t.node_id::uuid AND n.graph_id = graph
        ORDER BY t.depth;
END
$$;
-- +goose StatementEnd

-- shortest_path is pgGraph's shortest directed path from src to dst within
-- graph, along edge_types (NULL for all), as codegraph.shortestPathSQL
-- and shortestPathKindsSQL passed. A path that leaves the graph anywhere
-- is no path.
-- +goose StatementBegin
CREATE FUNCTION cb_graph_shortest_path(graph uuid, src uuid, dst uuid, max_depth integer, edge_types text[])
RETURNS TABLE (node_id uuid, edge_label text, step integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET graph.tenant_setting = 'app.graph_tenant'
SET graph.enforce_tenant_scope = on
SET graph.enabled = on
AS $$
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
    IF edge_types IS NULL THEN
        RETURN QUERY
            WITH p AS (
                SELECT sp.node_id::uuid AS node_id, coalesce(sp.edge_label, '') AS edge_label, sp.step::integer AS step
                FROM graph.shortest_path('public.code_nodes'::regclass::oid, src::text, 'public.code_nodes'::regclass::oid, dst::text,
                                         max_depth, false) sp)
            SELECT p.node_id, p.edge_label, p.step FROM p
            WHERE NOT EXISTS (SELECT 1 FROM p q LEFT JOIN public.code_nodes n ON n.id = q.node_id AND n.graph_id = graph
                              WHERE n.id IS NULL)
            ORDER BY p.step;
    ELSE
        RETURN QUERY
            WITH p AS (
                SELECT sp.node_id::uuid AS node_id, coalesce(sp.edge_label, '') AS edge_label, sp.step::integer AS step
                FROM graph.shortest_path('public.code_nodes'::regclass::oid, src::text, 'public.code_nodes'::regclass::oid, dst::text,
                                         max_depth, false, edge_types) sp)
            SELECT p.node_id, p.edge_label, p.step FROM p
            WHERE NOT EXISTS (SELECT 1 FROM p q LEFT JOIN public.code_nodes n ON n.id = q.node_id AND n.graph_id = graph
                              WHERE n.id IS NULL)
            ORDER BY p.step;
    END IF;
END
$$;
-- +goose StatementEnd

ALTER FUNCTION cb_graph_readable(uuid) OWNER TO codeboard_graph_reader;
ALTER FUNCTION cb_graph_traverse(uuid, uuid, integer, text[], text, integer) OWNER TO codeboard_graph_reader;
ALTER FUNCTION cb_graph_shortest_path(uuid, uuid, uuid, integer, text[]) OWNER TO codeboard_graph_reader;
REVOKE EXECUTE ON FUNCTION cb_graph_readable(uuid) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_graph_traverse(uuid, uuid, integer, text[], text, integer) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_graph_shortest_path(uuid, uuid, uuid, integer, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_graph_traverse(uuid, uuid, integer, text[], text, integer) TO codeboard_app;
GRANT EXECUTE ON FUNCTION cb_graph_shortest_path(uuid, uuid, uuid, integer, text[]) TO codeboard_app;
