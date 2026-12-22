-- +goose Up
-- Resolving a tenant's uses into the reference tier marked the tenant
-- graph due for analytics, so the graph worker recomputed its through
-- edges, degrees, communities, layout and hub scores. Only the through
-- edges read resolved uses (codegraph_through.sql), and the rest change
-- only when those do. While the reference worker catches up it resolves
-- uses every pass, so repositories' graphs were refreshed every minute
-- for hours with nothing to change.
--
-- A graph is now marked due only when a use resolved can change its
-- through edges: a callback it hands to a dependency (binds, with the
-- bound function), or a call of a dependency function whose callback
-- summary says it invokes callbacks, in a graph that hands any over.
-- Otherwise as in 00034 and 00037.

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
        RETURNING x.graph_id, x.kind, x.bound_node, x.resolved_node),
    due AS (
        UPDATE public.code_graphs g SET analytics_due = true
        FROM (SELECT DISTINCT r.graph_id FROM resolved r WHERE public.cb_resolved_changes_through(r.graph_id, r.kind, r.bound_node, r.resolved_node)) d
        WHERE g.id = d.graph_id AND NOT g.analytics_due
        RETURNING g.id)
    SELECT count(*) INTO n FROM resolved;
    RETURN n;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_resolve_map(graph_id uuid, eco text, pkg text, ver text, targets text[], nodes uuid[])
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_graphs g JOIN public.reference_tier t ON t.org_id = g.org_id
                   WHERE g.id = graph_id) THEN
        RAISE EXCEPTION 'uses resolve to graphs of the reference tier' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF cardinality(targets) <> cardinality(nodes) THEN
        RAISE EXCEPTION 'targets and nodes differ in length' USING ERRCODE = 'invalid_parameter_value';
    END IF;
    WITH m AS (
        SELECT u.target, u.node FROM unnest(targets, nodes) AS u(target, node)
        JOIN public.code_nodes nd ON nd.id = u.node AND nd.graph_id = cb_reference_resolve_map.graph_id),
    resolved AS (
        UPDATE public.code_external_refs x
        SET resolved_node = m.node, resolved_provenance = 'extracted', resolved_at = now()
        FROM m
        WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.target_key = m.target
          AND x.resolved_node IS NULL
        RETURNING x.graph_id, x.kind, x.bound_node, x.resolved_node),
    due AS (
        UPDATE public.code_graphs g SET analytics_due = true
        FROM (SELECT DISTINCT r.graph_id FROM resolved r WHERE public.cb_resolved_changes_through(r.graph_id, r.kind, r.bound_node, r.resolved_node)) d
        WHERE g.id = d.graph_id AND NOT g.analytics_due
        RETURNING g.id)
    SELECT count(*) INTO n FROM resolved;
    RETURN n;
END;
$$;
-- +goose StatementEnd

-- Whether a use of graph_id just resolved to resolved_node can change the
-- graph's through edges (InsertThroughEdges): a binds use with its bound
-- function, or a call of a function with a callback summary in a graph
-- with any such binds use.
-- +goose StatementBegin
CREATE FUNCTION cb_resolved_changes_through(graph_id uuid, kind text, bound_node uuid, resolved_node uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT (kind = 'binds' AND bound_node IS NOT NULL)
        OR (kind = 'calls'
            AND EXISTS (SELECT 1 FROM public.code_callback_summaries s WHERE s.func_node = resolved_node)
            AND EXISTS (SELECT 1 FROM public.code_external_refs b
                        WHERE b.graph_id = cb_resolved_changes_through.graph_id AND b.kind = 'binds' AND b.bound_node IS NOT NULL))
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_resolved_changes_through(uuid, text, uuid, uuid) FROM PUBLIC;
