-- +goose Up
-- Decision records become memory proposals
-- (docs/decisions/decision-record-memories.md).
--
-- scope_doc_imports is the per-scope switch, off by default: a row means
-- clients syncing the scope's repositories import their decision records
-- as memories. It is honoured only while the scope's effective source mode
-- is full, and lowering the mode below full deletes it.
--
-- memory_doc_links maps a document in a repository to the memory imported
-- from it, so a later sync updates that memory instead of creating another.

CREATE TABLE scope_doc_imports (
    scope_id   uuid PRIMARY KEY,
    org_id     uuid NOT NULL,
    -- NULL when set by the operator.
    enabled_by uuid REFERENCES principals (id),
    enabled_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);

ALTER TABLE scope_doc_imports ENABLE ROW LEVEL SECURITY;
ALTER TABLE scope_doc_imports FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON scope_doc_imports TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY app_select ON scope_doc_imports FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
-- Changed only by a maintainer with a role on the scope itself.
CREATE POLICY app_insert ON scope_doc_imports FOR INSERT TO codeboard_app
    WITH CHECK (enabled_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
CREATE POLICY app_delete ON scope_doc_imports FOR DELETE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
GRANT SELECT, INSERT, DELETE ON scope_doc_imports TO codeboard_app;
GRANT SELECT, INSERT, DELETE ON scope_doc_imports TO codeboard_operator;

CREATE TABLE memory_doc_links (
    org_id      uuid NOT NULL,
    scope_id    uuid NOT NULL,
    repo_id     uuid NOT NULL,
    -- Repository-relative, slash-separated.
    path        text NOT NULL CHECK (length(path) BETWEEN 1 AND 1024 AND path !~ '[[:cntrl:]]'),
    memory_id   uuid NOT NULL UNIQUE,
    -- Git blob and commit last imported.
    blob        text NOT NULL CHECK (blob ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
    commit      text NOT NULL CHECK (commit ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
    -- The record says it is superseded by the record this memory was
    -- imported from, and the importer could not supersede (it needs
    -- maintainer); the review queue offers it to a maintainer.
    pending_superseded_by uuid,
    updated_by  uuid REFERENCES principals (id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repo_id, path),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id),
    FOREIGN KEY (repo_id, scope_id) REFERENCES code_repos (id, scope_id) ON DELETE CASCADE,
    FOREIGN KEY (memory_id, scope_id) REFERENCES memories (id, scope_id),
    FOREIGN KEY (pending_superseded_by, scope_id) REFERENCES memories (id, scope_id),
    CHECK (pending_superseded_by IS NULL OR pending_superseded_by <> memory_id)
);
CREATE INDEX memory_doc_links_scope_idx ON memory_doc_links (scope_id);
CREATE INDEX memory_doc_links_pending_idx ON memory_doc_links (scope_id) WHERE pending_superseded_by IS NOT NULL;

ALTER TABLE memory_doc_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE memory_doc_links FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON memory_doc_links TO codeboard_operator USING (true) WITH CHECK (true);
-- Readable wherever the memory is: inherited readers see where an
-- inherited memory came from.
CREATE POLICY app_select ON memory_doc_links FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
-- Written by writers of the scope itself (the syncing principal), and
-- cleared by its maintainers (applying a pending supersession).
CREATE POLICY app_insert ON memory_doc_links FOR INSERT TO codeboard_app
    WITH CHECK (updated_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
CREATE POLICY app_update ON memory_doc_links FOR UPDATE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))
    WITH CHECK (updated_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
CREATE POLICY app_delete ON memory_doc_links FOR DELETE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
GRANT SELECT, INSERT, DELETE ON memory_doc_links TO codeboard_app;
GRANT UPDATE (path, blob, commit, pending_superseded_by, updated_by, updated_at) ON memory_doc_links TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON memory_doc_links TO codeboard_operator;

-- Turns imports off for changed and every scope below it whose effective
-- source mode is no longer full, in the transaction that lowered a
-- setting. Like cb_purge_scope_blobs, the caller must maintain changed
-- itself; it need not see the scopes below. The operator, whose policy
-- sees every row, deletes directly (DisableDocImportsBelowFull).
-- +goose StatementBegin
CREATE FUNCTION cb_disable_doc_imports_below_full(changed uuid, dep_default text, dep_max text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.scope_access a
                   WHERE a.principal_id = public.cb_principal() AND a.scope_id = changed AND a.rank >= 3) THEN
        RAISE EXCEPTION 'changing imports needs maintainer on the scope'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    DELETE FROM public.scope_doc_imports d
    WHERE d.scope_id IN (SELECT c.descendant_id FROM public.scope_closure c WHERE c.ancestor_id = changed)
      AND public.cb_source_mode(d.scope_id, dep_default, dep_max) <> 'full';
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_disable_doc_imports_below_full(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_disable_doc_imports_below_full(uuid, text, text) TO codeboard_app;
