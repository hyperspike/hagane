-- +goose Up
-- Source storage settings (docs/decisions/source-on-server.md, step 2).
--
-- A scope's mode says whether clients upload its repositories' files:
-- off, index (embedded, no readable copy kept) or full. NULL inherits the
-- nearest ancestor's setting; with none, the deployment default applies.
-- An organization root may also carry a ceiling no scope below exceeds.
-- Nothing is stored yet; storage and its purges come with step 3.

CREATE TABLE scope_source_settings (
    scope_id   uuid PRIMARY KEY,
    org_id     uuid NOT NULL,
    mode       text CHECK (mode IN ('off', 'index', 'full')),
    ceiling    text CHECK (ceiling IN ('off', 'index')),
    -- NULL when set by the operator or a migration.
    updated_by uuid REFERENCES principals (id),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (mode IS NOT NULL OR ceiling IS NOT NULL),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);

-- Only an organization root carries a ceiling. SECURITY DEFINER so the
-- check sees the scope whatever RLS hides; search_path pinned
-- (TestFunctionsIgnoreTempTables).
-- +goose StatementBegin
CREATE FUNCTION cb_source_ceiling_on_root() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NEW.ceiling IS NOT NULL AND (SELECT s.depth FROM public.scopes s WHERE s.id = NEW.scope_id) <> 0 THEN
        RAISE EXCEPTION 'a source ceiling can be set only on an organization root'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_source_ceiling_on_root() FROM PUBLIC;
CREATE TRIGGER scope_source_settings_ceiling_on_root BEFORE INSERT OR UPDATE ON scope_source_settings
    FOR EACH ROW EXECUTE FUNCTION cb_source_ceiling_on_root();

ALTER TABLE scope_source_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE scope_source_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON scope_source_settings TO codeboard_operator USING (true) WITH CHECK (true);
-- Readable wherever the scope is, inherited readers included: ancestors'
-- settings decide a scope's effective mode.
CREATE POLICY app_select ON scope_source_settings FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
-- Changed only by a maintainer with a role on the scope itself (rank 3:
-- direct or cascading, never inherited).
CREATE POLICY app_insert ON scope_source_settings FOR INSERT TO codeboard_app
    WITH CHECK (updated_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
CREATE POLICY app_update ON scope_source_settings FOR UPDATE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3))
    WITH CHECK (updated_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
CREATE POLICY app_delete ON scope_source_settings FOR DELETE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));

GRANT SELECT, INSERT, DELETE ON scope_source_settings TO codeboard_app;
GRANT UPDATE (mode, ceiling, updated_by, updated_at) ON scope_source_settings TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON scope_source_settings TO codeboard_operator;

-- Existing organizations start at off: an upgrade must not begin
-- collecting source. Organizations created later follow the deployment
-- default (opt-out).
INSERT INTO scope_source_settings (scope_id, org_id, mode)
SELECT id, org_id, 'off' FROM scopes WHERE depth = 0;
