-- +goose Up
-- Graph reads use the last built projection
-- (docs/decisions/graph-projection-maintenance.md, part 1).
--
-- Under pgGraph's default graph.query_freshness = apply_pending_sync, every
-- backend replays the sync log rows written since the last
-- graph.maintenance() before it reads: about 60 ms a row on a copy of the
-- LAN database, so a read after 1,000 changes took 62 s, and while
-- maintenance runs reads are refused (55P03). The reader functions now pin
-- graph.query_freshness = off: a read sees the topology the last
-- maintenance built, joined to the graph's current nodes, in milliseconds,
-- and is never refused for maintenance. cb_graph_stale says whether a
-- graph has changed since, so answers can say they may lag.
--
-- A transaction can still ask for pending changes to be applied, by
-- setting codeboard.graph_freshness = 'apply_pending_sync'. That can only
-- make its own reads slower and fresher. Test databases set it, so tests
-- that query right after an ingest need no graph worker.
--
-- Same signatures and results as 00051 and 00052, so the grants and
-- owners stay.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_graph_traverse(graph uuid, seed uuid, max_depth integer, edge_types text[], direction text, max_rows integer)
RETURNS TABLE (node_id uuid, depth integer, capped boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET graph.tenant_setting = 'app.graph_tenant'
SET graph.enforce_tenant_scope = on
SET graph.enabled = on
SET graph.query_freshness = 'off'
AS $$
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
    -- The last built projection, unless the transaction asks for pending
    -- changes to be applied first (codeboard.graph_freshness).
    IF current_setting('codeboard.graph_freshness', true) = 'apply_pending_sync' THEN
        PERFORM set_config('graph.query_freshness', 'apply_pending_sync', true);
    END IF;
    BEGIN
        RETURN QUERY
            SELECT t.node_id::uuid, t.depth, t.capped
            FROM graph.traverse('public.code_nodes'::regclass::oid, seed::text, max_depth, edge_types, direction,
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
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET graph.tenant_setting = 'app.graph_tenant'
SET graph.enforce_tenant_scope = on
SET graph.enabled = on
SET graph.query_freshness = 'off'
SET graph.query_memory_mb = 256
AS $$
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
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
                    FROM graph.shortest_path('public.code_nodes'::regclass::oid, src::text, 'public.code_nodes'::regclass::oid, dst::text,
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
                    FROM graph.shortest_path('public.code_nodes'::regclass::oid, src::text, 'public.code_nodes'::regclass::oid, dst::text,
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

-- Where the projection reads use stands in the sync log: the graph worker
-- records it after each graph.maintenance(), from its own connection's
-- graph.sync_health(), where maintenance leaves the backend at the head of
-- what it folded (codegraph.Maintainer). pgGraph keeps this only in the
-- generation's manifest on disk. One deployment-wide row, like
-- code_change_log_settings; 0 until the first maintenance, so every graph
-- reads as stale until then.
CREATE TABLE code_graph_projection (
    id             boolean PRIMARY KEY DEFAULT true CHECK (id),
    sync_watermark bigint NOT NULL DEFAULT 0,
    maintained_at  timestamptz
);
INSERT INTO code_graph_projection DEFAULT VALUES;
GRANT SELECT, UPDATE (sync_watermark, maintained_at) ON code_graph_projection TO codeboard_graph;
GRANT SELECT ON code_graph_projection TO codeboard_graph_reader;

-- Whether graph has changed since the projection reads now use was built:
-- a sync log row past the current generation's watermark that adds or
-- removes one of its nodes or changes one of its edges. (Node updates are
-- the graph worker's analytics columns, which do not change topology.)
-- False when the transaction applies pending changes. Same access check as
-- the readers: a graph the caller cannot read is refused.
-- +goose StatementBegin
CREATE FUNCTION cb_graph_stale(graph uuid) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE watermark bigint;
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF current_setting('codeboard.graph_freshness', true) = 'apply_pending_sync' THEN
        RETURN false;
    END IF;
    SELECT p.sync_watermark INTO watermark FROM public.code_graph_projection p;
    RETURN EXISTS (
        SELECT 1 FROM graph._sync_log l
        WHERE l.id > coalesce(watermark, 0)
          AND (l.table_name = 'public.code_edges' OR l.op <> 'U')
          AND coalesce(l.new_row->>'graph_id', l.old_row->>'graph_id') = graph::text);
END
$$;
-- +goose StatementEnd
ALTER FUNCTION cb_graph_stale(uuid) OWNER TO codeboard_graph_reader;
REVOKE EXECUTE ON FUNCTION cb_graph_stale(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_graph_stale(uuid) TO codeboard_app;
