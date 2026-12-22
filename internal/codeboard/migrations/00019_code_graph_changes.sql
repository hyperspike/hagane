-- +goose Up
-- Per-ingest change log for graph_diff between two commits of one branch
-- (docs/decisions/code-graph-cycles-and-diff.md, "Ingest history").
--
-- A graph holds only its branch head, so the diff between two ingests
-- cannot be rebuilt from the graph. Each ingest instead records the nodes
-- and edges it added, removed or changed, by key. Rows hold keys, kinds and
-- paths, never signatures or summaries: the log is append-only, so source
-- text in it could never be removed.

-- The log's position in the graph's history (state_version after the
-- ingest), and exact change counts. The counts are NULL on ingests from
-- before this migration and on a graph's first ingest, which have no log.
ALTER TABLE code_graph_commits
    ADD COLUMN state_version     bigint CHECK (state_version >= 2),
    ADD COLUMN nodes_added       integer CHECK (nodes_added >= 0),
    ADD COLUMN nodes_removed     integer CHECK (nodes_removed >= 0),
    ADD COLUMN nodes_changed     integer CHECK (nodes_changed >= 0),
    ADD COLUMN edges_added       integer CHECK (edges_added >= 0),
    ADD COLUMN edges_removed     integer CHECK (edges_removed >= 0),
    -- More changes than the log keeps per ingest; the counts stay exact.
    ADD COLUMN changes_truncated boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT code_graph_commits_id_graph_key UNIQUE (id, graph_id);
CREATE INDEX code_graph_commits_version_idx ON code_graph_commits (graph_id, state_version)
    WHERE state_version IS NOT NULL;

CREATE TABLE code_graph_changes (
    commit_id   uuid NOT NULL,
    seq         integer NOT NULL CHECK (seq >= 0),
    org_id      uuid NOT NULL,
    scope_id    uuid NOT NULL,
    graph_id    uuid NOT NULL,
    change      text NOT NULL CHECK (change IN ('added', 'removed', 'changed')),
    item        text NOT NULL CHECK (item IN ('node', 'edge')),
    -- Node kind, or edge kind.
    kind        text NOT NULL CHECK (kind ~ '^[a-z][a-z0-9_]{0,31}$'),
    -- Node key, or the edge's source key.
    key         text NOT NULL CHECK (length(key) BETWEEN 1 AND 2048),
    -- The edge's target key.
    dst_key     text CHECK (length(dst_key) BETWEEN 1 AND 2048),
    -- The node's file, or the file whose extraction produced the edge.
    file_path   text NOT NULL CHECK (length(file_path) BETWEEN 1 AND 4096),
    provenance  text CHECK (provenance IN ('extracted', 'inferred', 'ambiguous')),
    line        integer CHECK (line >= 1),
    -- What changed on a changed node: kind, signature, file.
    fields      text[] CHECK (cardinality(fields) <= 4),
    PRIMARY KEY (commit_id, seq),
    CHECK ((item = 'edge') = (dst_key IS NOT NULL AND provenance IS NOT NULL)),
    CHECK (item = 'node' OR change <> 'changed'),
    CHECK ((change = 'changed') = (fields IS NOT NULL)),
    FOREIGN KEY (commit_id, graph_id) REFERENCES code_graph_commits (id, graph_id),
    FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs (id, scope_id),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE TRIGGER code_graph_changes_append_only BEFORE UPDATE OR DELETE ON code_graph_changes
    FOR EACH ROW EXECUTE FUNCTION cb_reject_mutation();
CREATE TRIGGER code_graph_changes_no_truncate BEFORE TRUNCATE ON code_graph_changes
    FOR EACH STATEMENT EXECUTE FUNCTION cb_reject_mutation();

-- Same model as code_graph_commits (00010).
ALTER TABLE code_graph_changes ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_graph_changes FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON code_graph_changes TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY app_select ON code_graph_changes FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
-- Only for the caller's own ingest, in the transaction that logged it
-- (now() is the transaction's start time, which ingested_at defaults to),
-- so nobody can append to an older commit's history.
CREATE POLICY app_insert ON code_graph_changes FOR INSERT TO codeboard_app
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2)
                AND EXISTS (SELECT 1 FROM code_graph_commits c
                            WHERE c.id = commit_id AND c.ingested_by = cb_principal() AND c.ingested_at = now()));

GRANT SELECT, INSERT ON code_graph_changes TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_graph_changes TO codeboard_operator;
