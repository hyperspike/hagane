-- Code graph ingest. Every statement runs as the app role under RLS; see
-- migrations/00010_code_graph.sql and docs/decisions/code-graph-schema.md.

-- name: EnsureCodeRepo :exec
INSERT INTO code_repos (org_id, scope_id, name, created_by)
VALUES (@org_id, @scope_id, @name, @created_by)
ON CONFLICT (scope_id, name) DO NOTHING;

-- name: GetCodeRepo :one
SELECT * FROM code_repos WHERE scope_id = @scope_id AND name = @name;

-- name: EnsureCodeGraph :exec
INSERT INTO code_graphs (org_id, scope_id, repo_id, ref, created_by)
VALUES (@org_id, @scope_id, @repo_id, @ref, @created_by)
ON CONFLICT (repo_id, ref) DO NOTHING;

-- name: LockCodeGraph :one
SELECT * FROM code_graphs WHERE repo_id = @repo_id AND ref = @ref FOR UPDATE;

-- name: DeleteCodeEdgesByOrigin :execrows
DELETE FROM code_edges WHERE graph_id = @graph_id AND origin_path = ANY(@paths::text[]);

-- name: DeleteCodeEdgesOfGraph :execrows
DELETE FROM code_edges WHERE graph_id = @graph_id;

-- Parallel arrays, one element per row; the Go caller passes equal lengths
-- (PostgreSQL zips select-list unnest calls row by row).
-- Unchanged nodes are left alone so pgGraph's sync log only sees real
-- changes; ids stay stable across commits.
-- name: UpsertCodeNodes :exec
INSERT INTO code_nodes (org_id, scope_id, graph_id, key, kind, name, qualified_name, file_path,
                        language, start_line, end_line, signature, summary, attrs)
SELECT @org_id, @scope_id, @graph_id, u.key, u.kind, u.name, NULLIF(u.qualified_name, ''), u.file_path,
       NULLIF(u.language, ''), NULLIF(u.start_line, 0), NULLIF(u.end_line, 0),
       NULLIF(u.signature, ''), NULLIF(u.summary, ''), u.attrs::jsonb
FROM (SELECT unnest(@keys::text[]) AS key, unnest(@kinds::text[]) AS kind, unnest(@names::text[]) AS name,
             unnest(@qualified_names::text[]) AS qualified_name, unnest(@file_paths::text[]) AS file_path,
             unnest(@languages::text[]) AS language, unnest(@start_lines::integer[]) AS start_line,
             unnest(@end_lines::integer[]) AS end_line, unnest(@signatures::text[]) AS signature,
             unnest(@summaries::text[]) AS summary, unnest(@attrs::text[]) AS attrs) u
ON CONFLICT (graph_id, key) DO UPDATE SET
    kind = EXCLUDED.kind, name = EXCLUDED.name, qualified_name = EXCLUDED.qualified_name,
    file_path = EXCLUDED.file_path, language = EXCLUDED.language, start_line = EXCLUDED.start_line,
    end_line = EXCLUDED.end_line, signature = EXCLUDED.signature, summary = EXCLUDED.summary,
    attrs = EXCLUDED.attrs, updated_at = now()
WHERE (code_nodes.kind, code_nodes.name, code_nodes.qualified_name, code_nodes.file_path, code_nodes.language,
       code_nodes.start_line, code_nodes.end_line, code_nodes.signature, code_nodes.summary, code_nodes.attrs)
      IS DISTINCT FROM
      (EXCLUDED.kind, EXCLUDED.name, EXCLUDED.qualified_name, EXCLUDED.file_path, EXCLUDED.language,
       EXCLUDED.start_line, EXCLUDED.end_line, EXCLUDED.signature, EXCLUDED.summary, EXCLUDED.attrs);

-- Nodes of the given files whose keys are no longer extracted. Edges into
-- them go with them (ON DELETE CASCADE).
-- name: DeleteStaleCodeNodes :execrows
DELETE FROM code_nodes
WHERE graph_id = @graph_id AND file_path = ANY(@paths::text[]) AND NOT (key = ANY(@keep::text[]));

-- name: DeleteCodeNodesNotIn :execrows
DELETE FROM code_nodes WHERE graph_id = @graph_id AND NOT (key = ANY(@keep::text[]));

-- name: CodeNodeIDsByKey :many
SELECT id, key FROM code_nodes WHERE graph_id = @graph_id AND key = ANY(@keys::text[]);

-- name: InsertCodeEdges :execrows
INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path, line)
SELECT @org_id, @scope_id, @graph_id, u.src, u.dst, u.kind, u.provenance, u.confidence, u.origin_path,
       NULLIF(u.line, 0)
FROM (SELECT unnest(@srcs::uuid[]) AS src, unnest(@dsts::uuid[]) AS dst, unnest(@kinds::text[]) AS kind,
             unnest(@provenances::text[]) AS provenance, unnest(@confidences::smallint[]) AS confidence,
             unnest(@origin_paths::text[]) AS origin_path, unnest(@lines::integer[]) AS line) u
ON CONFLICT (graph_id, src, dst, kind) DO NOTHING;

-- name: AdvanceCodeGraph :one
UPDATE code_graphs
SET head_commit = @head_commit, extractor = @extractor, state_version = state_version + 1,
    analytics_due = true, updated_at = now()
WHERE id = @id
RETURNING state_version;

-- name: InsertCodeGraphCommit :exec
INSERT INTO code_graph_commits (org_id, scope_id, graph_id, commit_sha, base_commit, full_extract, files_changed,
                                files_removed, nodes_written, edges_written, extractor, attribution, ingested_by)
VALUES (@org_id, @scope_id, @graph_id, @commit_sha, @base_commit, @full_extract, @files_changed, @files_removed,
        @nodes_written, @edges_written, @extractor, @attribution, @ingested_by);

-- Graph maintenance (codeboard_graph role). Graphs changed by an ingest are
-- claimed with SKIP LOCKED, so an ingest in progress (which holds the row)
-- is picked up on a later pass.
-- name: ClaimDueCodeGraphs :many
SELECT id FROM code_graphs WHERE analytics_due ORDER BY updated_at LIMIT @batch FOR UPDATE SKIP LOCKED;

-- In+out edge count per node. Only changed values are written, so pgGraph's
-- sync log sees only nodes whose degree moved.
-- name: RefreshCodeNodeDegrees :execrows
WITH ends AS (
    SELECT src AS id FROM code_edges WHERE graph_id = @graph_id::uuid
    UNION ALL
    SELECT dst FROM code_edges WHERE graph_id = @graph_id::uuid
), d AS (
    SELECT n.id, count(ends.id)::integer AS degree
    FROM code_nodes n LEFT JOIN ends ON ends.id = n.id
    WHERE n.graph_id = @graph_id::uuid
    GROUP BY n.id
)
UPDATE code_nodes c SET degree = d.degree
FROM d WHERE c.id = d.id AND c.degree <> d.degree;

-- name: ClearCodeGraphsDue :exec
UPDATE code_graphs SET analytics_due = false WHERE id = ANY(@ids::uuid[]);
