-- +goose Up
-- Style findings, per scope opt-in (docs/decisions/code-graph-findings.md,
-- "Style"). Lint is noisy, so uploads store security and correctness
-- findings only, unless the scope stores style findings too: a row of
-- scope_finding_style says it does. Like scope_doc_imports it applies to
-- the scope itself, not those below it, and only a maintainer with a role
-- on the scope itself (not an inherited one) changes it.

CREATE TABLE scope_finding_style (
    scope_id   uuid PRIMARY KEY,
    org_id     uuid NOT NULL,
    -- NULL when set by the operator.
    enabled_by uuid REFERENCES principals (id),
    enabled_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);

ALTER TABLE scope_finding_style ENABLE ROW LEVEL SECURITY;
ALTER TABLE scope_finding_style FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON scope_finding_style TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY app_select ON scope_finding_style FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
CREATE POLICY app_insert ON scope_finding_style FOR INSERT TO codeboard_app
    WITH CHECK (enabled_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
CREATE POLICY app_delete ON scope_finding_style FOR DELETE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
GRANT SELECT, INSERT, DELETE ON scope_finding_style TO codeboard_app;
GRANT SELECT, INSERT, DELETE ON scope_finding_style TO codeboard_operator;

ALTER TABLE code_findings DROP CONSTRAINT code_findings_category_check;
ALTER TABLE code_findings ADD CONSTRAINT code_findings_category_check
    CHECK (category IN ('security', 'correctness', 'style'));
ALTER TABLE code_finding_changes DROP CONSTRAINT code_finding_changes_category_check;
ALTER TABLE code_finding_changes ADD CONSTRAINT code_finding_changes_category_check
    CHECK (category IN ('security', 'correctness', 'style'));

-- +goose Down
-- Intentionally irreversible.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00060_finding_style cannot be reversed'; END $$;
-- +goose StatementEnd
