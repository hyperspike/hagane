-- +goose Up
-- Findings imported from SARIF, todos that cite them, and the last check of
-- each claimed todo's evidence. See docs/decisions/code-graph-findings.md
-- and docs/decisions/todos.md.

-- A finding is one SARIF result for a repository branch, from one tool.
-- An upload replaces the branch's findings from that tool. Messages are
-- untrusted data (a forked pull request's CI can write them), capped and
-- redacted by the server. Findings are a map of the repository's
-- weaknesses, so only writers of the scope read them.
CREATE TABLE code_findings (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id       uuid NOT NULL,
    scope_id     uuid NOT NULL,
    repo         text NOT NULL CHECK (length(repo) BETWEEN 1 AND 512),
    ref          text NOT NULL CHECK (length(ref) BETWEEN 1 AND 512),
    found_commit text NOT NULL CHECK (found_commit ~ '^[0-9a-f]{7,64}$'),
    tool         text NOT NULL CHECK (length(tool) BETWEEN 1 AND 100 AND tool !~ '[[:cntrl:]|]'),
    tool_version text NOT NULL DEFAULT '' CHECK (length(tool_version) <= 100),
    rule_id      text NOT NULL CHECK (length(rule_id) BETWEEN 1 AND 200 AND rule_id !~ '[[:cntrl:]]'),
    severity     text NOT NULL CHECK (severity IN ('error', 'warning', 'note')),
    category     text NOT NULL CHECK (category IN ('security', 'correctness')),
    path         text NOT NULL CHECK (length(path) BETWEEN 1 AND 1024),
    start_line   integer NOT NULL DEFAULT 0 CHECK (start_line >= 0),
    end_line     integer NOT NULL DEFAULT 0 CHECK (end_line >= start_line OR end_line = 0),
    -- The innermost declaration of the branch graph containing start_line.
    node_key     text CHECK (length(node_key) <= 4096),
    message      text NOT NULL DEFAULT '' CHECK (length(message) <= 1000),
    fingerprint  text NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{32}$'),
    suppressed   boolean NOT NULL DEFAULT false,
    uploaded_by  uuid NOT NULL REFERENCES principals (id),
    uploaded_at  timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE UNIQUE INDEX code_findings_key_idx ON code_findings (scope_id, repo, ref, tool, fingerprint);
CREATE INDEX code_findings_path_idx ON code_findings (scope_id, repo, ref, path);
CREATE TRIGGER code_findings_append_only BEFORE UPDATE ON code_findings
    FOR EACH ROW EXECUTE FUNCTION cb_reject_mutation();

-- The last check of a claimed todo's evidence that the server made after a
-- sync, so it signals the claimant once per change rather than once per
-- sync. Forging one only repeats or skips a signal.
CREATE TABLE todo_checks (
    todo_id      uuid PRIMARY KEY REFERENCES todos (id),
    org_id       uuid NOT NULL,
    scope_id     uuid NOT NULL,
    checked_commit text NOT NULL CHECK (length(checked_commit) <= 64),
    status       text NOT NULL CHECK (status IN ('current', 'stale', 'no_longer_detected', 'unavailable')),
    -- A hash of the facts that differ from the pinned ones.
    digest       text NOT NULL CHECK (length(digest) <= 64),
    checked_at   timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);

-- Todos may cite findings: the key is tool|fingerprint.
ALTER TABLE todos DROP CONSTRAINT todos_source_kind_check;
ALTER TABLE todos ADD CONSTRAINT todos_source_kind_check CHECK (source_kind IN ('rule', 'cycle', 'hotspot', 'finding'));

------------------------------------------------------------------------------
-- Row-level security
------------------------------------------------------------------------------

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['code_findings', 'todo_checks'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY operator_all ON %I TO codeboard_operator USING (true) WITH CHECK (true)', t);
    END LOOP;
END;
$$;
-- +goose StatementEnd

CREATE POLICY app_select ON code_findings FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
CREATE POLICY app_insert ON code_findings FOR INSERT TO codeboard_app
    WITH CHECK (uploaded_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
CREATE POLICY app_delete ON code_findings FOR DELETE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));

CREATE POLICY app_select ON todo_checks FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 1));
CREATE POLICY app_insert ON todo_checks FOR INSERT TO codeboard_app
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2)
                AND todo_id IN (SELECT t.id FROM todos t WHERE t.scope_id = todo_checks.scope_id));
CREATE POLICY app_update ON todo_checks FOR UPDATE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));

------------------------------------------------------------------------------
-- Privileges
------------------------------------------------------------------------------

GRANT SELECT, INSERT, DELETE ON code_findings TO codeboard_app;
GRANT SELECT, INSERT ON todo_checks TO codeboard_app;
GRANT UPDATE (checked_commit, status, digest, checked_at) ON todo_checks TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_findings, todo_checks TO codeboard_operator;

-- +goose Down
-- Intentionally irreversible.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00058_findings cannot be reversed'; END $$;
-- +goose StatementEnd
