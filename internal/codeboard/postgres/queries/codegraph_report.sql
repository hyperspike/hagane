-- Stored graph reports (migration 00039, report.go).

-- The graph's stored report, when it was built from the graph's state
-- (app role, RLS decides visibility). Analytics due again with the same
-- state (resolved dependency uses) do not stop it being served: refreshing
-- says the graph worker has yet to refresh them.
-- name: CodeGraphReportSnapshot :one
SELECT r.report, r.state_version, r.built_at, g.analytics_due AS refreshing
FROM code_graph_reports r JOIN code_graphs g ON g.id = r.graph_id
WHERE r.graph_id = @graph_id AND r.format = @format AND r.state_version = g.state_version
  AND r.similarity_at IS NOT DISTINCT FROM g.similarity_at;

-- Graphs whose report is missing or stale and whose analytics are current
-- (graph role): repositories' graphs before the reference tier's, which
-- the reference worker ingests by the dozen while it catches up and which
-- would otherwise fill every batch; then most recently changed first.
-- @skip holds graphs whose last build failed and are backing off.
-- name: StaleCodeGraphReports :many
SELECT g.id
FROM code_graphs g LEFT JOIN code_graph_reports r ON r.graph_id = g.id
WHERE NOT g.analytics_due AND g.head_commit IS NOT NULL
  AND NOT (g.id = ANY(coalesce(@skip::uuid[], '{}')))
  AND (r.graph_id IS NULL OR r.format <> @format OR r.state_version <> g.state_version
       OR r.similarity_at IS DISTINCT FROM g.similarity_at)
ORDER BY (g.org_id IS NOT DISTINCT FROM cb_reference_org()), g.updated_at DESC, g.id
LIMIT @max_rows;

-- What a report is built from, read in the building transaction (graph role).
-- name: CodeGraphReportState :one
SELECT state_version, similarity_at, analytics_due, (head_commit IS NOT NULL)::boolean AS has_head
FROM code_graphs WHERE id = @id;

-- The graph's org and scope are copied from the graph itself.
-- name: UpsertCodeGraphReport :exec
INSERT INTO code_graph_reports (graph_id, org_id, scope_id, format, state_version, similarity_at, report)
SELECT g.id, g.org_id, g.scope_id, @format, @state_version, sqlc.narg('similarity_at')::timestamptz, @report
FROM code_graphs g WHERE g.id = @graph_id::uuid
ON CONFLICT (graph_id) DO UPDATE SET format = EXCLUDED.format, state_version = EXCLUDED.state_version,
    similarity_at = EXCLUDED.similarity_at, report = EXCLUDED.report, built_at = now();

-- Only once the graph is cleared (migration 00039).
-- name: DropCodeGraphReport :one
SELECT cb_drop_code_graph_report(@graph_id::uuid)::bigint AS dropped;

-- An analytics refresh makes the graphs' stored reports stale without
-- changing the state they are checked against (graph role).
-- name: DeleteCodeGraphReports :exec
DELETE FROM code_graph_reports WHERE graph_id = ANY(@ids::uuid[]);
