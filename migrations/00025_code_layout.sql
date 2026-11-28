-- +goose Up
-- A stored two-dimensional layout of each code graph (layout.go;
-- docs/decisions/code-graph-layout.md). The graph worker computes it with
-- the other analytics, so the portal's whole-graph view and the SVG and
-- canvas exports draw a graph of any size without laying it out per
-- request.
--
-- One row per graph holds every position as parallel arrays. A layout
-- moves most nodes whenever communities change, and writing a position
-- into each code_nodes row cost about 1.9 s per 22,000 nodes, so about
-- 20 s a sync for a large graph; one row is one write. Nodes outside
-- every community (no structural edges, or dependency nodes) are not in
-- it, and ids of nodes deleted since are ignored by the readers' joins.
CREATE TABLE code_graph_layouts (
    graph_id   uuid PRIMARY KEY,
    org_id     uuid NOT NULL,
    scope_id   uuid NOT NULL,
    node_ids   uuid[] NOT NULL,
    xs         real[] NOT NULL,
    ys         real[] NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (array_ndims(node_ids) IS NULL OR array_ndims(node_ids) = 1),
    CHECK (cardinality(xs) = cardinality(node_ids) AND cardinality(ys) = cardinality(node_ids)),
    CHECK (cardinality(node_ids) <= 5000000),
    FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs (id, scope_id) ON DELETE CASCADE,
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);

ALTER TABLE code_graph_layouts ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_graph_layouts FORCE ROW LEVEL SECURITY;

-- Readable with the graph; written only by the graph worker, which copies
-- the graph's own org and scope (the foreign key holds it to them).
CREATE POLICY app_select ON code_graph_layouts FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
CREATE POLICY graph_all ON code_graph_layouts TO codeboard_graph USING (true) WITH CHECK (true);

GRANT SELECT ON code_graph_layouts TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_graph_layouts TO codeboard_graph;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_graph_layouts TO codeboard_operator;
GRANT SELECT (org_id, scope_id) ON code_graphs TO codeboard_graph;
