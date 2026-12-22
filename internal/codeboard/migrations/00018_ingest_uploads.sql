-- +goose Up
-- Staged code graph ingests (docs/decisions/client.md, "Large
-- repositories"). An extraction too large for one request is sent as
-- parts, staged here, and applied by a final Ingest in one transaction, so
-- readers never see half a commit and edges between parts still resolve.
--
-- An upload belongs to the principal that started it, in one scope it can
-- write. Parts are the client's JSON for its files (TOAST compresses them).
-- Uploads expire after an hour; cb_purge_ingest_uploads removes them.

CREATE TABLE code_ingest_uploads (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id       uuid NOT NULL,
    scope_id     uuid NOT NULL,
    principal_id uuid NOT NULL REFERENCES principals (id),
    -- The ingest every part and the final request must repeat exactly.
    repo         text NOT NULL CHECK (repo ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'),
    ref          text NOT NULL CHECK (length(ref) BETWEEN 1 AND 255 AND ref !~ '[[:cntrl:]]'),
    commit_sha   text NOT NULL CHECK (commit_sha ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
    base_commit  text CHECK (base_commit ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
    full_extract boolean NOT NULL,
    extractor    text NOT NULL CHECK (length(extractor) BETWEEN 1 AND 100),
    -- Running totals, checked against the per-ingest limits as parts arrive.
    parts        integer NOT NULL DEFAULT 0 CHECK (parts BETWEEN 0 AND 1000),
    files        integer NOT NULL DEFAULT 0 CHECK (files >= 0),
    nodes        integer NOT NULL DEFAULT 0 CHECK (nodes >= 0),
    edges        integer NOT NULL DEFAULT 0 CHECK (edges >= 0),
    bytes        bigint  NOT NULL DEFAULT 0 CHECK (bytes BETWEEN 0 AND 2147483648),
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL DEFAULT now() + interval '1 hour',
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_ingest_uploads_expires_idx ON code_ingest_uploads (expires_at);

CREATE TABLE code_ingest_parts (
    upload_id    uuid NOT NULL REFERENCES code_ingest_uploads (id) ON DELETE CASCADE,
    n            integer NOT NULL CHECK (n >= 1),
    -- Copied from the upload for RLS.
    principal_id uuid NOT NULL,
    scope_id     uuid NOT NULL,
    payload      bytea NOT NULL,
    PRIMARY KEY (upload_id, n)
);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['code_ingest_uploads', 'code_ingest_parts'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY operator_all ON %I TO codeboard_operator USING (true) WITH CHECK (true)', t);
        -- Only the uploader, and only while it can still write the scope.
        EXECUTE format('CREATE POLICY app_all ON %I TO codeboard_app
            USING (principal_id = cb_principal()
                   AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))
            WITH CHECK (principal_id = cb_principal()
                   AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2))', t);
    END LOOP;
END;
$$;
-- +goose StatementEnd

GRANT SELECT, INSERT, DELETE ON code_ingest_uploads, code_ingest_parts TO codeboard_app;
GRANT UPDATE (parts, files, nodes, edges, bytes) ON code_ingest_uploads TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON code_ingest_uploads, code_ingest_parts TO codeboard_operator;

-- Removes expired uploads of every principal (serve runs it hourly with the
-- agent sweep). It deletes only rows past their expiry, whatever the caller.
-- +goose StatementBegin
CREATE FUNCTION cb_purge_ingest_uploads() RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    DELETE FROM public.code_ingest_uploads WHERE expires_at < now();
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_purge_ingest_uploads() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_purge_ingest_uploads() TO codeboard_app, codeboard_operator;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00018_ingest_uploads cannot be reversed'; END $$;
-- +goose StatementEnd
