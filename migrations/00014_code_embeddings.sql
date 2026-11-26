-- +goose Up
-- Semantic search over code graph symbols (docs/decisions/code-embeddings.md).
--
-- Each non-file node of a code graph gets one vector per enabled embedding
-- model, computed from text the server already holds: kind, qualified name,
-- signature, summary (doc comment) and file path. No source code is stored.
-- Vectors are derived data: they cascade with their node and are rewritten
-- when the node's text changes (text_hash).

-- The embedding row's graph and scope must be its node's. A composite key
-- lets the foreign key below enforce that, so RLS by scope_id on the
-- embedding means the same as RLS on the node.
ALTER TABLE code_nodes ADD CONSTRAINT code_nodes_id_graph_scope_key UNIQUE (id, graph_id, scope_id);

CREATE TABLE code_node_embeddings (
    node_id    uuid NOT NULL,
    graph_id   uuid NOT NULL,
    org_id     uuid NOT NULL,
    scope_id   uuid NOT NULL,
    model      text NOT NULL,
    dimensions integer NOT NULL,
    -- sha256 of the embedded text (document prefix included), so the worker
    -- re-embeds only nodes whose text changed.
    text_hash  bytea NOT NULL CHECK (octet_length(text_hash) = 32),
    embedding  vector NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (node_id, model),
    FOREIGN KEY (node_id, graph_id, scope_id) REFERENCES code_nodes (id, graph_id, scope_id) ON DELETE CASCADE,
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id),
    FOREIGN KEY (model, dimensions) REFERENCES embedding_models (name, dimensions),
    CHECK (vector_dims(embedding) = dimensions)
);
-- Exact scans of one graph, and the per-model approximate indexes below.
CREATE INDEX code_node_embeddings_model_graph_idx ON code_node_embeddings (model, graph_id);

-- One partial HNSW index per registered model, named like
-- embeddings.Model.CodeIndexName: "code_embeddings_" + the first 30
-- characters of the name with anything outside [a-z0-9] replaced by "_" +
-- "_" + the first 8 hex digits of sha256(name) + "_hnsw". Models registered
-- later get theirs from `codeboard embeddings add-model`.
-- +goose StatementBegin
DO $$
DECLARE m record;
BEGIN
    FOR m IN SELECT name, dimensions FROM embedding_models LOOP
        EXECUTE format('CREATE INDEX %I ON code_node_embeddings USING hnsw ((embedding::vector(%s)) vector_cosine_ops) WHERE model = %L',
            'code_embeddings_' || regexp_replace(left(m.name, 30), '[^a-z0-9]', '_', 'g') || '_'
                || left(encode(sha256(convert_to(m.name, 'UTF8')), 'hex'), 8) || '_hnsw',
            m.dimensions, m.name);
    END LOOP;
END;
$$;
-- +goose StatementEnd

ALTER TABLE code_node_embeddings ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_node_embeddings FORCE ROW LEVEL SECURITY;

-- Readable with the graph; written only by the embedding worker.
CREATE POLICY app_select ON code_node_embeddings FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
CREATE POLICY worker_all ON code_node_embeddings TO codeboard_worker USING (true) WITH CHECK (true);

GRANT SELECT ON code_node_embeddings TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_node_embeddings TO codeboard_worker;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_node_embeddings TO codeboard_operator;

-- Jobs: one embed_code job per (model, graph, state version), enqueued by
-- the ingest that produced the version. The app may enqueue them only for
-- graphs it may write, and see them (for ON CONFLICT) only for graphs it
-- may read, as with memory embed jobs.
ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check CHECK (kind IN ('embed', 'git_mirror', 'embed_code'));

CREATE POLICY app_select_code ON jobs FOR SELECT TO codeboard_app
    USING (kind = 'embed_code'
           AND (payload->>'graph_id')::uuid IN (
               SELECT g.id FROM code_graphs g
               WHERE g.scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal())));
CREATE POLICY app_insert_code ON jobs FOR INSERT TO codeboard_app
    WITH CHECK (kind = 'embed_code'
                AND (payload->>'graph_id')::uuid IN (
                    SELECT g.id FROM code_graphs g
                    WHERE g.scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2)));

-- The embedding worker owns both embedding job kinds (00007 limited it to
-- 'embed'; git_mirror jobs stay the mirror worker's).
DROP POLICY worker_all ON jobs;
CREATE POLICY worker_all ON jobs TO codeboard_worker
    USING (kind IN ('embed', 'embed_code')) WITH CHECK (kind IN ('embed', 'embed_code'));

-- The embedding worker reads node text and graph versions, nothing else of
-- the code graph: no edges, no pgGraph, no writes. 00012 removed its
-- earlier access, which was for analytics (now the graph worker's); this
-- is a narrower, read-only grant for a different purpose.
GRANT SELECT (id, org_id, scope_id, graph_id, kind, name, qualified_name, file_path, signature, summary)
    ON code_nodes TO codeboard_worker;
CREATE POLICY worker_select ON code_nodes FOR SELECT TO codeboard_worker USING (true);
GRANT SELECT (id, org_id, scope_id, state_version) ON code_graphs TO codeboard_worker;
CREATE POLICY worker_select ON code_graphs FOR SELECT TO codeboard_worker USING (true);
