-- Through edges (docs/decisions/reference-graphs.md, step 5), written by
-- the graph worker for one tenant graph.

-- name: DeleteThroughEdges :execrows
DELETE FROM code_edges WHERE graph_id = @graph_id AND origin_path = '.codeboard/through';

-- A caller of a dependency function F gets an inferred calls edge to each
-- function of the graph bound to a callback field F may invoke (its
-- summary), and a function handing a callback to an argument F calls
-- gets one to the callback. Each edge records F as its via.
-- name: InsertThroughEdges :execrows
WITH field AS (
    SELECT c.src, b.bound_node AS dst, c.resolved_node AS via
    FROM code_external_refs c
    JOIN code_callback_summaries s ON s.func_node = c.resolved_node
    JOIN code_external_refs b ON b.graph_id = c.graph_id AND b.kind = 'binds' AND b.resolved_node = s.slot_node
    WHERE c.graph_id = @graph_id AND c.kind = 'calls' AND b.bound_node IS NOT NULL),
arg AS (
    SELECT b.src, b.bound_node AS dst, b.resolved_node AS via
    FROM code_external_refs b
    JOIN code_nodes f ON f.id = b.resolved_node
    WHERE b.graph_id = @graph_id AND b.kind = 'binds' AND b.bound_node IS NOT NULL
      AND strpos(b.target_key, '#') > 0
      AND coalesce(f.attrs->'invokes_params', '[]'::jsonb) @> to_jsonb(split_part(b.target_key, '#', 2)::integer)),
cand AS (
    SELECT DISTINCT ON (src, dst) src, dst, via
    FROM (SELECT * FROM field UNION ALL SELECT * FROM arg) u
    WHERE src <> dst
    ORDER BY src, dst, via),
ins AS (
    INSERT INTO code_edges (org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path, reference)
    SELECT g.org_id, g.scope_id, g.id, c.src, c.dst, 'calls', 'inferred', 50, '.codeboard/through',
           g.org_id IS NOT DISTINCT FROM cb_reference_org()
    FROM cand c JOIN code_graphs g ON g.id = @graph_id
    ON CONFLICT (graph_id, src, dst, kind, reference) DO NOTHING
    RETURNING id, org_id, scope_id, graph_id, src, dst, reference)
INSERT INTO code_edge_vias (edge_id, org_id, scope_id, graph_id, via_node, edge_reference)
SELECT i.id, i.org_id, i.scope_id, i.graph_id, c.via, i.reference FROM ins i JOIN cand c ON c.src = i.src AND c.dst = i.dst;
