-- +goose Up
-- cb_graph_shortest_path (00051) gives pgGraph 256 MB of query memory
-- instead of the default 64 (graph.query_memory_mb). pgGraph's path search
-- reserves memory in proportion to the whole projection, not the path: on
-- the LAN stack, 1.2 M nodes, every search wanted about 97 MB and failed
-- at once, so graph_path reported every path as limited. Under RLS (before
-- 00051) the same searches returned, slowly. 256 MB leaves room for the
-- projection to grow about 2.5 times; graph.memory_limit_mb (2048 per
-- backend) still bounds the whole backend. Traversal stays at the default.
ALTER FUNCTION cb_graph_shortest_path(uuid, uuid, uuid, integer, text[]) SET graph.query_memory_mb = 256;
