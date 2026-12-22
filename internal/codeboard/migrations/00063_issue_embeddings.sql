-- +goose Up
-- Embeddings of Hagane's issues and pull requests (their title and body),
-- for semantic issue search (Hagane's docs/design/search.md, P4). They
-- live here, beside the code's, because this database has pgvector and
-- the model registry. Hagane's issue embedder (internal/issuesem) writes
-- them as codeboard_worker. A search reads them as codeboard_app, in the
-- repos the request may read issues in (cb_read_repos(), as Hagane
-- grants); Hagane then reads each hit under its own RLS, which drops a
-- pull request the caller may not read, or an issue moved since.

CREATE TABLE issue_embeddings (
    issue_id   uuid NOT NULL,
    repo_id    uuid NOT NULL,
    pull       boolean NOT NULL,
    model      text NOT NULL,
    dimensions integer NOT NULL,
    -- sha256 of the embedded text (document prefix included), so the
    -- embedder re-embeds only issues whose text changed.
    text_hash  bytea NOT NULL CHECK (octet_length(text_hash) = 32),
    embedding  vector NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (issue_id, model),
    FOREIGN KEY (model, dimensions) REFERENCES embedding_models (name, dimensions),
    CHECK (vector_dims(embedding) = dimensions)
);
CREATE INDEX issue_embeddings_model_repo_idx ON issue_embeddings (model, repo_id);

-- One partial HNSW index per registered model, named like
-- embeddings.Model.IssueIndexName, as 00014 names the code's. Models
-- registered later get theirs from `codeboard embeddings add-model`.
-- +goose StatementBegin
DO $$
DECLARE m record;
BEGIN
    FOR m IN SELECT name, dimensions FROM embedding_models LOOP
        EXECUTE format('CREATE INDEX %I ON issue_embeddings USING hnsw ((embedding::vector(%s)) vector_cosine_ops) WHERE model = %L',
            'issue_embeddings_' || regexp_replace(left(m.name, 30), '[^a-z0-9]', '_', 'g') || '_'
                || left(encode(sha256(convert_to(m.name, 'UTF8')), 'hex'), 8) || '_hnsw',
            m.dimensions, m.name);
    END LOOP;
END;
$$;
-- +goose StatementEnd

ALTER TABLE issue_embeddings ENABLE ROW LEVEL SECURITY;
ALTER TABLE issue_embeddings FORCE ROW LEVEL SECURITY;
CREATE POLICY app_select ON issue_embeddings FOR SELECT TO codeboard_app USING (repo_id = ANY (cb_read_repos()));
CREATE POLICY worker_all ON issue_embeddings TO codeboard_worker USING (true) WITH CHECK (true);
CREATE POLICY operator_all ON issue_embeddings TO codeboard_operator USING (true) WITH CHECK (true);
GRANT SELECT ON issue_embeddings TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON issue_embeddings TO codeboard_worker, codeboard_operator;

-- How far the embedder has read Hagane's issues, per model: the last
-- issue it embedded, by (updated_at, id).
CREATE TABLE issue_embedding_cursors (
    model      text PRIMARY KEY,
    updated_at timestamptz NOT NULL,
    issue_id   uuid NOT NULL
);
ALTER TABLE issue_embedding_cursors ENABLE ROW LEVEL SECURITY;
ALTER TABLE issue_embedding_cursors FORCE ROW LEVEL SECURITY;
CREATE POLICY worker_all ON issue_embedding_cursors TO codeboard_worker USING (true) WITH CHECK (true);
CREATE POLICY operator_all ON issue_embedding_cursors TO codeboard_operator USING (true) WITH CHECK (true);
GRANT SELECT, INSERT, UPDATE, DELETE ON issue_embedding_cursors TO codeboard_worker, codeboard_operator;

-- +goose Down
DROP TABLE issue_embedding_cursors;
DROP TABLE issue_embeddings;
