-- +goose Up
-- Stored graph reports (codegraph/report.go; docs/decisions/code-graph-report.md,
-- "Caching"). Building a report reads every edge of the graph several times
-- (community pairs, surprising connections, import cycles), so the graph
-- worker builds it once after each analytics refresh and the portal, MCP
-- and RPC read the row instead of rebuilding it per request.
--
-- A row is served only while it still describes the graph: built from the
-- graph's current state_version and similarity_at, with analytics not due,
-- in the current report format. Anything else (a newer ingest, new
-- similarity edges, dependency uses resolved, a report format change, a
-- dropped graph) falls back to building the report per request until the
-- worker writes a new row.
CREATE TABLE code_graph_reports (
    graph_id      uuid PRIMARY KEY,
    org_id        uuid NOT NULL,
    scope_id      uuid NOT NULL,
    -- The codegraph.reportFormat it was built with.
    format        integer NOT NULL,
    -- What it was built from (code_graphs columns of the same names).
    state_version bigint NOT NULL,
    similarity_at timestamptz,
    report        jsonb NOT NULL CHECK (jsonb_typeof(report) = 'object'),
    built_at      timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs (id, scope_id) ON DELETE CASCADE,
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);

ALTER TABLE code_graph_reports ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_graph_reports FORCE ROW LEVEL SECURITY;

-- Readable with the graph, the reference tier's included (migration
-- 00030); written only by the graph worker, which copies the graph's own
-- org and scope (the foreign key holds it to them).
CREATE POLICY app_select ON code_graph_reports FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
CREATE POLICY app_select_reference ON code_graph_reports FOR SELECT TO codeboard_app
    USING (org_id = (SELECT cb_reference_org() WHERE cb_principal() IS NOT NULL));
CREATE POLICY graph_all ON code_graph_reports TO codeboard_graph USING (true) WITH CHECK (true);

GRANT SELECT ON code_graph_reports TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_graph_reports TO codeboard_graph;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_graph_reports TO codeboard_operator;
-- The worker finds the graphs whose report is missing or stale.
GRANT SELECT (head_commit, state_version) ON code_graphs TO codeboard_graph;

-- Dropping a graph deletes its report with its layout (migration 00033):
-- a report names the graph's declarations and files. Same conditions as
-- cb_drop_code_graph_layout: the graph is emptied and the caller writes its
-- scope.
-- +goose StatementBegin
CREATE FUNCTION cb_drop_code_graph_report(graph uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    DELETE FROM public.code_graph_reports r
    USING public.code_graphs g
    WHERE r.graph_id = graph AND g.id = r.graph_id AND g.head_commit IS NULL
      AND g.scope_id IN (SELECT a.scope_id FROM public.scope_access a
                         WHERE a.principal_id = public.cb_principal() AND a.rank >= 2);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_drop_code_graph_report(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_drop_code_graph_report(uuid) TO codeboard_app;
