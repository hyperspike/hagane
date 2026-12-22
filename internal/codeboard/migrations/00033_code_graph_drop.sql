-- +goose Up
-- Dropping a repository's graphs from the portal (codegraph.Service.DropGraphs,
-- docs/decisions/code-graph-schema.md, "Dropping a graph").
--
-- A drop empties the graph and leaves its code_graphs row with no head
-- commit, which listings hide. The row stays because code_graph_commits and
-- code_graph_changes refer to it and are append-only: the ingest history of
-- a dropped graph is kept (the change log until its retention runs out), as
-- it is for any other graph. Nodes, edges, external references and their
-- embeddings are deleted by the app role, which may already delete them on
-- ingest.
--
-- The stored layout stays the graph worker's to write: the app role still
-- may not delete it. This function deletes one graph's layout for the app
-- role only when the graph has been emptied (no head commit) and the caller
-- is a writer on the graph's own scope, the role the database asks to
-- replace a graph's contents (the service itself requires a maintainer).
-- SECURITY DEFINER so it can delete what the app role cannot; search_path
-- pinned (TestFunctionsIgnoreTempTables).
-- +goose StatementBegin
CREATE FUNCTION cb_drop_code_graph_layout(graph uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    DELETE FROM public.code_graph_layouts l
    USING public.code_graphs g
    WHERE l.graph_id = graph AND g.id = l.graph_id AND g.head_commit IS NULL
      AND g.scope_id IN (SELECT a.scope_id FROM public.scope_access a
                         WHERE a.principal_id = public.cb_principal() AND a.rank >= 2);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_drop_code_graph_layout(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_drop_code_graph_layout(uuid) TO codeboard_app;
