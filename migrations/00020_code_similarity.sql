-- +goose Up
-- semantically_similar_to edges (docs/decisions/code-graph-similarity.md).
--
-- The graph worker joins declarations whose symbol embeddings are close.
-- The edges are derived, like degrees and communities: only the graph
-- worker writes them, and only of this kind; clients cannot.

-- When the graph worker last computed a graph's similarity edges, as the
-- newest embedding it saw. NULL until the first pass.
ALTER TABLE code_graphs ADD COLUMN similarity_at timestamptz;
GRANT SELECT (similarity_at), UPDATE (similarity_at) ON code_graphs TO codeboard_graph;

-- The newest embedding of a graph, per model, without a scan.
CREATE INDEX code_node_embeddings_updated_idx ON code_node_embeddings (model, graph_id, updated_at);

-- The graph worker reads vectors (not node text, which it already has).
GRANT SELECT (node_id, graph_id, model, embedding, updated_at) ON code_node_embeddings TO codeboard_graph;
CREATE POLICY graph_select ON code_node_embeddings FOR SELECT TO codeboard_graph USING (true);

-- ...and writes similarity edges, and only those.
GRANT INSERT, DELETE ON code_edges TO codeboard_graph;
CREATE POLICY graph_insert ON code_edges FOR INSERT TO codeboard_graph
    WITH CHECK (kind = 'semantically_similar_to' AND provenance = 'inferred');
CREATE POLICY graph_delete ON code_edges FOR DELETE TO codeboard_graph
    USING (kind = 'semantically_similar_to');

-- Clients cannot write them. Writers still delete them with the rest of a
-- file's edges on ingest.
ALTER POLICY app_insert ON code_edges TO codeboard_app
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2)
                AND kind <> 'semantically_similar_to');
