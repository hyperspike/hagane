-- +goose Up
-- Let the graph worker prune pgGraph's sync log (docs/decisions/
-- code-graph-schema.md, "Maintenance must follow each ingest").
--
-- graph.maintenance() folds graph._sync_log into the traversal base but
-- prunes it only when an unexpired backend heartbeat proves every reader has
-- replayed it. Codeboard's readers rarely leave one, so the log was never
-- pruned: on the LAN server it reached 24 million rows and 18 GB in a day.
-- The graph worker now records its own heartbeat after maintenance and calls
-- graph.projection_gc(), which deletes the rows and then records how far it
-- pruned in graph._graphs as the calling role. That one column (and
-- updated_at, which the same statement sets) is all it may change there.
-- projection_gc() reads these as the caller to decide the floor: heartbeats,
-- every graph's registered sources (a source another graph consumes is not
-- pruned) and published projection heads.
GRANT SELECT ON graph._graphs, graph._sync_watermarks, graph._registered_tables, graph._registered_edges,
    graph._projection_generations, graph._projection_heads TO codeboard_graph;
GRANT UPDATE (sync_log_pruned_before_id, updated_at) ON graph._graphs TO codeboard_graph;
-- The prune itself: DELETE ... WHERE id <= floor, as the caller. The log
-- holds only opaque primary keys and row images of code_nodes and
-- code_edges, which this role already reads in full.
GRANT SELECT, DELETE ON graph._sync_log TO codeboard_graph;
