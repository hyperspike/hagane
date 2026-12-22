-- +goose NO TRANSACTION
-- +goose Up
-- Register the code graph with pgGraph and build it. graph.build() refuses to
-- run while the caller holds write locks on registered tables, so this runs
-- outside a transaction, after 00010 has committed. Registration and build
-- need a graph administrator (superuser, or CREATE on schema graph).
--
-- The default graph covers every scope. Traversal stays inside one code
-- graph because edges never cross graphs, and pgGraph applies the caller's
-- RLS on code_nodes and code_edges, so readers see only their scopes.

SELECT graph.add_table(
    table_name := 'public.code_nodes'::regclass,
    id_column  := 'id',
    columns    := ARRAY['name', 'qualified_name', 'kind', 'file_path']);

SELECT graph.add_filter_column('public.code_nodes'::regclass, 'graph_id', 'uuid');
SELECT graph.add_filter_column('public.code_nodes'::regclass, 'kind', 'text');

-- Edge-table relationship: each code_edges row is a directed edge from src to
-- dst, labelled by kind and weighted by confidence.
SELECT graph.add_edge(
    from_table    := 'public.code_edges'::regclass,
    from_column   := 'src',
    to_table      := 'public.code_nodes'::regclass,
    to_column     := 'dst',
    label         := 'related',
    bidirectional := false,
    weight_column := 'confidence',
    label_column  := 'kind');

-- Installs the sync triggers on both tables and persists the (empty) graph.
SELECT 1 FROM graph.build();

-- Readers. Besides the documented grants, pgGraph 1.2.1 reads these catalog
-- tables in the caller's role during traversal; they hold graph names and the
-- primary keys of changed rows (opaque UUIDs here), not node content.
GRANT USAGE ON SCHEMA graph TO codeboard_app, codeboard_worker;
GRANT SELECT ON graph._graphs, graph._sync_log, graph._sync_buffer TO codeboard_app, codeboard_worker;
SELECT 1 FROM graph.grant_graph('default', 'codeboard_app', 'read');
SELECT 1 FROM graph.grant_graph('default', 'codeboard_worker', 'read');
