-- +goose Up
-- Runtime processes (serve, the workers, the mirror) check at startup that
-- the database has every migration their binary embeds, and refuse to run
-- against an older schema (internal/postgres/schema.go). Without the check
-- a binary upgraded without `codeboard migrate` fails later and quietly:
-- the graph worker retried a missing table every pass while analytics
-- stayed pending.
--
-- goose's version table holds migration numbers and timestamps only.
GRANT SELECT (version_id, is_applied) ON goose_db_version
    TO codeboard_app, codeboard_worker, codeboard_mirror, codeboard_graph;
