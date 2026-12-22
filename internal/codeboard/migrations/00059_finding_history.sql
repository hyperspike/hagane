-- +goose Up
-- Findings history (docs/decisions/code-graph-findings.md, "History").
--
-- An upload still replaces the branch's findings from each tool it names.
-- Each replacement is now logged: code_finding_uploads holds one row per
-- tool and upload, and code_finding_changes the findings that upload
-- introduced or fixed, compared with the tool's previous upload on the
-- branch. graph_diff since a commit nets the changes of the uploads after
-- that commit's. A finding's first_seen_commit carries over from upload to
-- upload while it stays.
--
-- The log keeps the last 100 uploads per tool and branch (older ones are
-- deleted by the upload that pushes them out), and goes with the branch's
-- graph. Its rows are as sensitive as the findings, so only writers read
-- them, and they never change in place.

ALTER TABLE code_findings ADD COLUMN first_seen_commit text CHECK (first_seen_commit ~ '^[0-9a-f]{7,64}$');

CREATE TABLE code_finding_uploads (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    org_id       uuid NOT NULL,
    scope_id     uuid NOT NULL,
    repo         text NOT NULL CHECK (length(repo) BETWEEN 1 AND 512),
    ref          text NOT NULL CHECK (length(ref) BETWEEN 1 AND 512),
    tool         text NOT NULL CHECK (length(tool) BETWEEN 1 AND 100 AND tool !~ '[[:cntrl:]|]'),
    commit_sha   text NOT NULL CHECK (commit_sha ~ '^[0-9a-f]{7,64}$'),
    findings     integer NOT NULL CHECK (findings >= 0),
    introduced   integer NOT NULL CHECK (introduced >= 0),
    fixed        integer NOT NULL CHECK (fixed >= 0),
    -- The tool's first upload on the branch: nothing to compare with, so
    -- it introduced nothing.
    baseline     boolean NOT NULL,
    uploaded_by  uuid NOT NULL REFERENCES principals (id),
    uploaded_at  timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_finding_uploads_branch_idx ON code_finding_uploads (scope_id, repo, ref, tool, id);

CREATE TABLE code_finding_changes (
    upload_id    bigint NOT NULL REFERENCES code_finding_uploads (id) ON DELETE CASCADE,
    org_id       uuid NOT NULL,
    scope_id     uuid NOT NULL,
    change       text NOT NULL CHECK (change IN ('introduced', 'fixed')),
    fingerprint  text NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{32}$'),
    rule_id      text NOT NULL CHECK (length(rule_id) BETWEEN 1 AND 200 AND rule_id !~ '[[:cntrl:]]'),
    severity     text NOT NULL CHECK (severity IN ('error', 'warning', 'note')),
    category     text NOT NULL CHECK (category IN ('security', 'correctness')),
    path         text NOT NULL CHECK (length(path) BETWEEN 1 AND 1024),
    start_line   integer NOT NULL DEFAULT 0 CHECK (start_line >= 0),
    node_key     text CHECK (length(node_key) <= 4096),
    message      text NOT NULL DEFAULT '' CHECK (length(message) <= 1000),
    suppressed   boolean NOT NULL DEFAULT false,
    PRIMARY KEY (upload_id, fingerprint),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);

CREATE TRIGGER code_finding_uploads_append_only BEFORE UPDATE ON code_finding_uploads
    FOR EACH ROW EXECUTE FUNCTION cb_reject_mutation();
CREATE TRIGGER code_finding_changes_append_only BEFORE UPDATE ON code_finding_changes
    FOR EACH ROW EXECUTE FUNCTION cb_reject_mutation();

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['code_finding_uploads', 'code_finding_changes'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY operator_all ON %I TO codeboard_operator USING (true) WITH CHECK (true)', t);
        EXECUTE format('CREATE POLICY app_select ON %I FOR SELECT TO codeboard_app USING (scope_id IN '
            '(SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))', t);
        EXECUTE format('CREATE POLICY app_delete ON %I FOR DELETE TO codeboard_app USING (scope_id IN '
            '(SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))', t);
    END LOOP;
END;
$$;
-- +goose StatementEnd
CREATE POLICY app_insert ON code_finding_uploads FOR INSERT TO codeboard_app
    WITH CHECK (uploaded_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
-- A change belongs to an upload of the same scope, made by the caller.
CREATE POLICY app_insert ON code_finding_changes FOR INSERT TO codeboard_app
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2)
                AND upload_id IN (SELECT u.id FROM code_finding_uploads u
                                  WHERE u.scope_id = code_finding_changes.scope_id AND u.uploaded_by = cb_principal()));

GRANT SELECT, INSERT, DELETE ON code_finding_uploads, code_finding_changes TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_finding_uploads, code_finding_changes TO codeboard_operator;

-- +goose Down
-- Intentionally irreversible.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00059_finding_history cannot be reversed'; END $$;
-- +goose StatementEnd
