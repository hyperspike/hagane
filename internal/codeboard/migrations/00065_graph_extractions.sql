-- +goose Up
-- Incremental builds (docs/design/s5-graph.md, §3.2). The builder keeps a
-- hash of each file's extraction beside the branch graph it built, at the
-- commit and extractor it built it from. The next build extracts the whole
-- tree again (references resolve across files), but ingests only the files
-- whose hash changed, and the paths that went. A row only counts while it
-- matches the graph's head: a graph dropped or written by anything else is
-- rebuilt in full. The row goes with its graph.
CREATE TABLE code_graph_extractions (
    graph_id   uuid PRIMARY KEY,
    repo_id    uuid NOT NULL,
    org_id     uuid NOT NULL,
    commit_id  text NOT NULL CHECK (length(commit_id) BETWEEN 1 AND 128),
    extractor  text NOT NULL CHECK (length(extractor) BETWEEN 1 AND 100),
    -- path -> the hex sha256 of the file's extraction
    files      jsonb NOT NULL CHECK (jsonb_typeof(files) = 'object'),
    updated_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (graph_id, repo_id) REFERENCES code_graphs (id, repo_id) ON DELETE CASCADE,
    FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id)
);
ALTER TABLE code_graph_extractions ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_graph_extractions FORCE ROW LEVEL SECURITY;
-- Only the builder, which holds write on the repo, reads and writes them.
CREATE POLICY app_all ON code_graph_extractions FOR ALL TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]))
    WITH CHECK (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY operator_all ON code_graph_extractions FOR ALL TO codeboard_operator USING (true) WITH CHECK (true);
GRANT SELECT, INSERT, UPDATE, DELETE ON code_graph_extractions TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_graph_extractions TO codeboard_operator;

-- +goose Down
DROP TABLE code_graph_extractions;
