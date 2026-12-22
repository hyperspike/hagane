-- The decision record graph (docs/decisions/decision-record-graph.md). App
-- role under RLS: the caller reads the graph, and sees an imported memory
-- only where memory RLS lets it.

-- Decision records of a graph: Markdown files under docs/decisions/ (one
-- level) or docs/adr/ (any depth), or imported as memories from this
-- repository, with their first heading and the memory imported from each.
-- name: DecisionRecordNodes :many
SELECT f.file_path::text AS path, coalesce(f.summary, '')::text AS summary,
       coalesce((SELECT h.name FROM code_nodes h
                 WHERE h.graph_id = f.graph_id AND h.file_path = f.file_path AND h.kind = 'section'
                 ORDER BY h.start_line, h.key LIMIT 1), '')::text AS heading,
       m.id AS memory_id, coalesce(m.trust, '')::text AS trust, coalesce(m.status, '')::text AS memory_status
FROM code_nodes f
JOIN code_graphs g ON g.id = f.graph_id
LEFT JOIN memory_doc_links l ON l.repo_id = g.repo_id AND l.path = f.file_path
LEFT JOIN memories m ON m.id = l.memory_id
WHERE f.graph_id = @graph_id AND f.kind = 'file'
  AND (f.file_path ~ '^docs/decisions/[^/]+\.md$' OR f.file_path ~ '^docs/adr/.+\.md$' OR l.memory_id IS NOT NULL)
ORDER BY f.file_path
LIMIT @max_rows;

-- References between the given records: from any node of one record's
-- file to any node of another's, strongest first.
-- name: DecisionRecordEdges :many
SELECT sn.file_path::text AS src, dn.file_path::text AS dst,
       max(e.confidence)::integer AS confidence, count(*)::integer AS mentions
FROM code_edges e
JOIN code_nodes sn ON sn.id = e.src
JOIN code_nodes dn ON dn.id = e.dst
WHERE e.graph_id = @graph_id AND e.kind = 'references'
  AND sn.file_path = ANY(@paths::text[]) AND dn.file_path = ANY(@paths::text[])
  AND sn.file_path <> dn.file_path
GROUP BY sn.file_path, dn.file_path
ORDER BY sn.file_path, dn.file_path;
