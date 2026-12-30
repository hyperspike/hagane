-- +goose NO TRANSACTION
-- +goose Up
-- The code graph's two pgGraph graphs, as the baseline's tables feed them:
-- default, the tenants' code (code_nodes_tenant, code_edges_tenant), and
-- reference, the dependency tier (code_nodes_reference,
-- code_edges_reference). Each has its own projection, so the tenants'
-- (rebuilt often) and the reference tier's (changed only when the reference
-- worker ingests) are built apart.
--
-- Outside a transaction: graph.build() refuses the transaction that changed
-- the registration. Part of the squash of 2026-12-30 (see 00001).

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
SELECT 1 FROM graph.grant_graph('default', 'codeboard_app', 'read');
SELECT 1 FROM graph.grant_graph('default', 'codeboard_graph_reader', 'read');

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
