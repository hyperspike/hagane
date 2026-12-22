-- +goose NO TRANSACTION
-- +goose Up
-- Unregister code_nodes and code_edges from pgGraph before 00055 rebuilds
-- them as partitioned tables (docs/decisions/graph-projection-maintenance.md,
-- part 2). 00056 registers the partitions as two graphs. Between the two,
-- graph traversals fail; run 00054 to 00056 together.
SELECT graph.remove_edge('related');
SELECT graph.remove_table('public.code_nodes'::regclass);
