-- The planning file (.hagane/planning) is synthetic too: left out unless
-- asked for, and then what the caller may read of it.
--
-- Whole-graph reads for exports and the portal's community overview
-- (internal/codegraph/export.go, communitygraph.go). Both page by key so an
-- export of a large graph streams in bounded memory inside one snapshot.

-- name: CodeExportNodes :many
SELECT * FROM code_nodes
WHERE graph_id = @graph_id AND key > @after::text
  AND (@include_synthetic::boolean OR NOT (kind = ANY(@synthetic_node_kinds::text[]) OR file_path = '.hagane/planning'))
ORDER BY key
LIMIT @max_rows;

-- Outgoing edges of a page of nodes (code_edges_src_idx), with the keys of
-- both ends.
-- name: CodeExportEdgesFrom :many
SELECT a.key AS src_key, b.key AS dst_key, e.kind, e.provenance, e.confidence, e.origin_path, e.line
FROM code_edges e
JOIN code_nodes a ON a.id = e.src
JOIN code_nodes b ON b.id = e.dst
WHERE e.src = ANY(@src_ids::uuid[]) AND e.graph_id = @graph_id
  AND (@include_synthetic::boolean OR NOT (e.kind = ANY(@synthetic_kinds::text[]) OR b.kind = ANY(@synthetic_node_kinds::text[])
                                         OR e.origin_path = '.hagane/planning' OR b.file_path = '.hagane/planning'))
ORDER BY a.key, b.key, e.kind;

-- Edge counts between pairs of the given communities, structural edges only.
-- name: CodeCommunityPairLinks :many
SELECT a.community::integer AS src, b.community::integer AS dst, count(*)::bigint AS edges
FROM code_edges e
JOIN code_nodes a ON a.id = e.src
JOIN code_nodes b ON b.id = e.dst
WHERE e.graph_id = @graph_id
  AND a.community = ANY(@communities::integer[]) AND b.community = ANY(@communities::integer[])
  AND a.community <> b.community
  AND e.kind NOT IN ('semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')
GROUP BY a.community, b.community
ORDER BY edges DESC
LIMIT @max_rows;

-- name: CodeCommunityCount :one
SELECT count(DISTINCT community)::bigint FROM code_nodes WHERE graph_id = @graph_id AND community IS NOT NULL;

-- The whole-graph view (layout.go): laid-out nodes that still exist, most
-- connected first.
-- name: CodeLayoutNodes :many
WITH l AS (
    SELECT unnest(node_ids) AS id, unnest(xs) AS x, unnest(ys) AS y
    FROM code_graph_layouts WHERE graph_id = @graph_id
)
SELECT n.id, n.key, n.kind, n.name, n.file_path, n.community, n.degree, n.hub_score, l.x::real AS x, l.y::real AS y
FROM l JOIN code_nodes n ON n.id = l.id AND n.graph_id = @graph_id
ORDER BY n.degree DESC, n.key
LIMIT @max_rows;

-- name: CodeLayoutNodeCount :one
WITH l AS (SELECT unnest(node_ids) AS id FROM code_graph_layouts WHERE graph_id = @graph_id)
SELECT count(*)::bigint FROM l JOIN code_nodes n ON n.id = l.id AND n.graph_id = @graph_id;

-- Every stored position, for exports.
-- name: CodeGraphLayout :many
SELECT node_ids, xs, ys FROM code_graph_layouts WHERE graph_id = @graph_id;

-- Structural edges between the given nodes, one per pair and kind.
-- name: CodeLayoutEdges :many
WITH s AS (SELECT unnest(@ids::uuid[]) AS id)
SELECT DISTINCT e.src, e.dst, e.kind
FROM code_edges e
JOIN s a ON a.id = e.src
JOIN s b ON b.id = e.dst
WHERE e.graph_id = @graph_id AND e.src <> e.dst
  AND e.kind NOT IN ('semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')
LIMIT @max_rows;
