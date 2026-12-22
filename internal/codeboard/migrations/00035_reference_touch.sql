-- +goose Up
-- After the reference worker re-extracts a tier graph and recomputes its
-- callback summaries, the tenant graphs whose uses resolve into it need
-- their through edges recomputed (docs/decisions/reference-graphs.md,
-- step 5). The reference role cannot touch tenants' graphs, so this marks
-- them due for analytics, and nothing else.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_touch(graph_id uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_graphs g JOIN public.reference_tier t ON t.org_id = g.org_id
                   WHERE g.id = graph_id) THEN
        RAISE EXCEPTION 'only graphs of the reference tier touch their users' USING ERRCODE = 'insufficient_privilege';
    END IF;
    UPDATE public.code_graphs g SET analytics_due = true
    WHERE NOT g.analytics_due AND g.id IN (
        SELECT DISTINCT x.graph_id FROM public.code_external_refs x
        JOIN public.code_nodes nd ON nd.id = x.resolved_node
        WHERE nd.graph_id = cb_reference_touch.graph_id);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reference_touch(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_touch(uuid) TO codeboard_reference;
