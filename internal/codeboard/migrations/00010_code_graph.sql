-- +goose Up
-- Code knowledge graph. See docs/decisions/code-graph-schema.md.
--
-- A repository belongs to a scope. Each (repository, ref) pair has one graph
-- that tracks that ref's head; clients replace the records of changed files
-- on every commit. code_graph_commits logs each ingest. Nodes and edges are
-- traversed through pgGraph (registered in 00011).
--
-- Primary keys are random UUIDs on purpose: pgGraph's sync log stores the
-- primary keys of changed rows, is not filtered by RLS, and must be readable
-- by every graph reader. Paths, names and extractor keys stay in RLS-protected
-- columns.

CREATE TABLE code_repos (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id     uuid NOT NULL,
    scope_id   uuid NOT NULL,
    name       text NOT NULL CHECK (name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'),
    created_by uuid NOT NULL REFERENCES principals (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (scope_id, name),
    UNIQUE (id, scope_id),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);

CREATE TABLE code_graphs (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id         uuid NOT NULL,
    scope_id       uuid NOT NULL,
    repo_id        uuid NOT NULL,
    -- Branch name (refs/heads/ stripped), or "HEAD" for a detached checkout.
    ref            text NOT NULL CHECK (length(ref) BETWEEN 1 AND 255 AND ref !~ '[[:cntrl:]]'),
    -- Commit the graph currently reflects; NULL until the first ingest.
    head_commit    text CHECK (head_commit ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
    -- Extractor that produced the records, e.g. "codeboard/1"; a change
    -- means clients must re-extract everything.
    extractor      text CHECK (length(extractor) <= 100),
    -- Optimistic concurrency for ingests: an ingest names the version it
    -- built on, and fails if another client moved the head first.
    state_version  bigint NOT NULL DEFAULT 1,
    -- Set by ingest; cleared by the worker after recomputing analytics.
    analytics_due  boolean NOT NULL DEFAULT false,
    created_by     uuid NOT NULL REFERENCES principals (id),
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (repo_id, ref),
    UNIQUE (id, scope_id),
    FOREIGN KEY (repo_id, scope_id) REFERENCES code_repos (id, scope_id),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_graphs_analytics_due_idx ON code_graphs (updated_at) WHERE analytics_due;

-- Append-only ingest log.
CREATE TABLE code_graph_commits (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id         uuid NOT NULL,
    scope_id       uuid NOT NULL,
    graph_id       uuid NOT NULL,
    commit_sha     text NOT NULL CHECK (commit_sha ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
    -- The graph head this ingest built on (NULL for a full extraction).
    base_commit    text CHECK (base_commit ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
    full_extract   boolean NOT NULL,
    files_changed  integer NOT NULL CHECK (files_changed >= 0),
    files_removed  integer NOT NULL CHECK (files_removed >= 0),
    nodes_written  integer NOT NULL CHECK (nodes_written >= 0),
    edges_written  integer NOT NULL CHECK (edges_written >= 0),
    extractor      text NOT NULL CHECK (length(extractor) BETWEEN 1 AND 100),
    -- MCP client attribution, as on memory revisions.
    attribution    jsonb NOT NULL DEFAULT '{}'::jsonb
                   CHECK (jsonb_typeof(attribution) = 'object' AND octet_length(attribution::text) <= 16384),
    ingested_by    uuid NOT NULL REFERENCES principals (id),
    ingested_at    timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs (id, scope_id),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_graph_commits_graph_idx ON code_graph_commits (graph_id, ingested_at DESC);
CREATE TRIGGER code_graph_commits_append_only BEFORE UPDATE OR DELETE ON code_graph_commits
    FOR EACH ROW EXECUTE FUNCTION cb_reject_mutation();
CREATE TRIGGER code_graph_commits_no_truncate BEFORE TRUNCATE ON code_graph_commits
    FOR EACH STATEMENT EXECUTE FUNCTION cb_reject_mutation();

-- Nodes: files, symbols, rationale comments and document references. Files
-- are nodes too, so one node table and one edge table cover the whole graph.
CREATE TABLE code_nodes (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id         uuid NOT NULL,
    scope_id       uuid NOT NULL,
    graph_id       uuid NOT NULL,
    -- Extractor-assigned identity, stable across commits for an unchanged
    -- declaration (for example "internal/mcp/server.go::Server.Handle").
    -- Ingest upserts by it so edges into unchanged nodes survive.
    key            text NOT NULL CHECK (length(key) BETWEEN 1 AND 2048),
    kind           text NOT NULL CHECK (kind ~ '^[a-z][a-z0-9_]{0,31}$'),
    name           text NOT NULL CHECK (length(name) BETWEEN 1 AND 1024),
    qualified_name text CHECK (length(qualified_name) <= 2048),
    -- Repository-relative path of the file the node was extracted from; for
    -- a file node, its own path. Ingest replaces records by this path.
    file_path      text NOT NULL CHECK (length(file_path) BETWEEN 1 AND 4096),
    language       text CHECK (language ~ '^[a-z][a-z0-9_+#-]{0,31}$'),
    start_line     integer CHECK (start_line >= 1),
    end_line       integer CHECK (end_line >= start_line),
    signature      text CHECK (length(signature) <= 4096),
    -- Docstring or rationale text (graphify's NOTE/WHY comments).
    summary        text CHECK (length(summary) <= 16384),
    attrs          jsonb NOT NULL DEFAULT '{}'::jsonb
                   CHECK (jsonb_typeof(attrs) = 'object' AND octet_length(attrs::text) <= 16384),
    -- Analytics computed by the worker; pgGraph has no centrality or
    -- community detection.
    community      integer,
    degree         integer NOT NULL DEFAULT 0 CHECK (degree >= 0),
    hub_score      real,
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (graph_id, key),
    FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs (id, scope_id) ON DELETE CASCADE,
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_nodes_graph_file_idx ON code_nodes (graph_id, file_path);
CREATE INDEX code_nodes_graph_name_idx ON code_nodes (graph_id, lower(name));
CREATE INDEX code_nodes_graph_community_idx ON code_nodes (graph_id, community) WHERE community IS NOT NULL;

-- Directed edges. pgGraph resolves each endpoint through exactly one
-- single-column FK, so a composite (id, graph_id) FK is not possible here;
-- the code_edges_same_graph trigger keeps both endpoints in the edge's graph.
CREATE TABLE code_edges (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id      uuid NOT NULL,
    scope_id    uuid NOT NULL,
    graph_id    uuid NOT NULL,
    src         uuid NOT NULL REFERENCES code_nodes (id) ON DELETE CASCADE,
    dst         uuid NOT NULL REFERENCES code_nodes (id) ON DELETE CASCADE,
    -- graphify relation names: calls, imports, imports_from, references,
    -- contains, defines, method, inherits, mixes_in, re_exports,
    -- rationale_for, cites, ...
    kind        text NOT NULL CHECK (kind ~ '^[a-z][a-z0-9_]{0,31}$'),
    provenance  text NOT NULL CHECK (provenance IN ('extracted', 'inferred', 'ambiguous')),
    -- 0-100; the pgGraph weight column (integers only).
    confidence  smallint NOT NULL CHECK (confidence BETWEEN 0 AND 100),
    -- File whose extraction produced the edge. Ingest replaces a changed
    -- file's edges by this path, including inferred edges into other files.
    origin_path text NOT NULL CHECK (length(origin_path) BETWEEN 1 AND 4096),
    line        integer CHECK (line >= 1),
    UNIQUE (graph_id, src, dst, kind),
    FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs (id, scope_id) ON DELETE CASCADE,
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_edges_src_idx ON code_edges (src);
CREATE INDEX code_edges_dst_idx ON code_edges (dst);
CREATE INDEX code_edges_graph_origin_idx ON code_edges (graph_id, origin_path);

-- Both endpoints must belong to the edge's graph. SECURITY DEFINER so the
-- check cannot be satisfied by hiding a node from the caller with RLS, and
-- schema-qualified with a pinned search_path (see TestFunctionsIgnoreTempTables).
-- +goose StatementBegin
CREATE FUNCTION cb_code_edges_same_graph() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    expected integer := CASE WHEN NEW.src = NEW.dst THEN 1 ELSE 2 END;
BEGIN
    IF (SELECT count(*) FROM public.code_nodes n
        WHERE n.id IN (NEW.src, NEW.dst) AND n.graph_id = NEW.graph_id) <> expected THEN
        RAISE EXCEPTION 'code edge endpoints must belong to graph %', NEW.graph_id
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_code_edges_same_graph() FROM PUBLIC;
CREATE TRIGGER code_edges_same_graph BEFORE INSERT OR UPDATE OF src, dst, graph_id ON code_edges
    FOR EACH ROW EXECUTE FUNCTION cb_code_edges_same_graph();

------------------------------------------------------------------------------
-- Row-level security (same model as memories; docs/decisions/rls.md)
------------------------------------------------------------------------------

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['code_repos', 'code_graphs', 'code_graph_commits', 'code_nodes', 'code_edges'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY operator_all ON %I TO codeboard_operator USING (true) WITH CHECK (true)', t);
        -- Readable scopes, including ancestors read as inherited.
        EXECUTE format('CREATE POLICY app_select ON %I FOR SELECT TO codeboard_app
            USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()))', t);
        EXECUTE format('CREATE POLICY worker_select ON %I FOR SELECT TO codeboard_worker USING (true)', t);
    END LOOP;
    -- Graph contents: writers on the owning scope (never an inherited one)
    -- replace them on ingest.
    FOREACH t IN ARRAY ARRAY['code_nodes', 'code_edges'] LOOP
        EXECUTE format('CREATE POLICY app_insert ON %I FOR INSERT TO codeboard_app
            WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))', t);
        EXECUTE format('CREATE POLICY app_update ON %I FOR UPDATE TO codeboard_app
            USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))
            WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))', t);
        EXECUTE format('CREATE POLICY app_delete ON %I FOR DELETE TO codeboard_app
            USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))', t);
    END LOOP;
END;
$$;
-- +goose StatementEnd

CREATE POLICY app_insert ON code_repos FOR INSERT TO codeboard_app
    WITH CHECK (created_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));

CREATE POLICY app_insert ON code_graphs FOR INSERT TO codeboard_app
    WITH CHECK (created_by = cb_principal() AND head_commit IS NULL AND state_version = 1
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
CREATE POLICY app_update ON code_graphs FOR UPDATE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
-- The worker clears analytics_due after recomputing (column grant below).
CREATE POLICY worker_update ON code_graphs FOR UPDATE TO codeboard_worker USING (true) WITH CHECK (true);

CREATE POLICY app_insert ON code_graph_commits FOR INSERT TO codeboard_app
    WITH CHECK (ingested_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));

-- The worker writes analytics columns only (column grants below).
CREATE POLICY worker_update ON code_nodes FOR UPDATE TO codeboard_worker USING (true) WITH CHECK (true);

------------------------------------------------------------------------------
-- Privileges
------------------------------------------------------------------------------
-- Graph rows are a derived projection of the repository, not history, so
-- writers may delete them. Identity columns never change after insert.

GRANT SELECT, INSERT ON code_repos TO codeboard_app;
GRANT SELECT, INSERT ON code_graphs TO codeboard_app;
GRANT UPDATE (head_commit, extractor, state_version, analytics_due, updated_at) ON code_graphs TO codeboard_app;
GRANT SELECT, INSERT ON code_graph_commits TO codeboard_app;
GRANT SELECT, INSERT, DELETE ON code_nodes, code_edges TO codeboard_app;
GRANT UPDATE (kind, name, qualified_name, file_path, language, start_line, end_line, signature, summary, attrs, updated_at)
    ON code_nodes TO codeboard_app;
GRANT UPDATE (provenance, confidence, origin_path, line) ON code_edges TO codeboard_app;

GRANT SELECT ON code_repos, code_graph_commits TO codeboard_worker;
GRANT SELECT (id, org_id, scope_id, repo_id, ref, head_commit, state_version, analytics_due, updated_at) ON code_graphs TO codeboard_worker;
GRANT UPDATE (analytics_due) ON code_graphs TO codeboard_worker;
GRANT SELECT (id, org_id, scope_id, graph_id, kind, name, file_path, community, degree, hub_score) ON code_nodes TO codeboard_worker;
GRANT UPDATE (community, degree, hub_score) ON code_nodes TO codeboard_worker;
GRANT SELECT (id, graph_id, src, dst, kind, provenance, confidence) ON code_edges TO codeboard_worker;

GRANT SELECT, INSERT, UPDATE, DELETE ON code_repos, code_graphs, code_graph_commits, code_nodes, code_edges
    TO codeboard_operator;
