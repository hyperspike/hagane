-- Whole-graph reads for exports and the portal's community overview
-- (internal/codegraph/export.go, communitygraph.go). Both page by key so an
-- export of a large graph streams in bounded memory inside one snapshot.

-- name: CodeExportNodes :many
SELECT * FROM code_nodes
WHERE graph_id = @graph_id AND key > @after::text
  AND (@include_synthetic::boolean OR NOT (kind = ANY(@synthetic_node_kinds::text[])))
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
  AND (@include_synthetic::boolean OR NOT (e.kind = ANY(@synthetic_kinds::text[]) OR b.kind = ANY(@synthetic_node_kinds::text[])))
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
  AND e.kind NOT IN ('semantically_similar_to', 'changes_with', 'member')
GROUP BY a.community, b.community
ORDER BY edges DESC
LIMIT @max_rows;

-- name: CodeCommunityCount :one
SELECT count(DISTINCT community)::bigint FROM code_nodes WHERE graph_id = @graph_id AND community IS NOT NULL;
