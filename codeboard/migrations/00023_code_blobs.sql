-- +goose Up
-- Stored source (docs/decisions/source-on-server.md, step 3).
--
-- In scopes whose effective mode is full, clients upload the files they
-- extract, redacted, one row per distinct content per scope. A file node's
-- attrs.blob names its content by hex SHA-256. Blobs are derived data:
-- the graph worker deletes those no graph of their scope references after
-- a grace day, and lowering a scope's mode purges them at once. They are
-- never copied into append-only tables.

CREATE TABLE code_blobs (
    scope_id   uuid NOT NULL,
    org_id     uuid NOT NULL,
    sha256     bytea NOT NULL,
    content    bytea NOT NULL CHECK (octet_length(content) <= 1048576),
    created_by uuid NOT NULL REFERENCES principals (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (scope_id, sha256),
    -- Content-addressed by the database itself: nobody can store content
    -- under another file's address, whatever a client sends.
    CHECK (sha256 = sha256(content)),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX code_blobs_created_idx ON code_blobs (created_at);

-- Which blobs graphs reference, for the clean-up below.
CREATE INDEX code_nodes_blob_idx ON code_nodes ((attrs->>'blob')) WHERE kind = 'file' AND attrs ? 'blob';

ALTER TABLE code_blobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_blobs FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON code_blobs TO codeboard_operator USING (true) WITH CHECK (true);
-- Source does not inherit: reading needs a role on the scope itself
-- (rank 1-3), not the inherited reading (rank 0) that graph rows allow.
CREATE POLICY app_select ON code_blobs FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 1));
CREATE POLICY app_insert ON code_blobs FOR INSERT TO codeboard_app
    WITH CHECK (created_by = cb_principal()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
GRANT SELECT, INSERT ON code_blobs TO codeboard_app;
GRANT SELECT, INSERT, DELETE ON code_blobs TO codeboard_operator;

-- A scope's effective source mode, as internal/sourcepolicy computes it:
-- the nearest setting up the tree (else dep_default), capped by the
-- organization root's ceiling and by dep_max. The deployment's values come
-- from the caller (they are configuration, not data). SECURITY DEFINER so
-- it sees every setting whatever RLS shows the caller.
-- +goose StatementBegin
CREATE FUNCTION cb_source_mode(target uuid, dep_default text, dep_max text) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    WITH chain AS (
        SELECT c.distance, s.depth, ss.mode, ss.ceiling
        FROM public.scope_closure c
        JOIN public.scopes s ON s.id = c.ancestor_id
        LEFT JOIN public.scope_source_settings ss ON ss.scope_id = c.ancestor_id
        WHERE c.descendant_id = target),
    picked AS (
        SELECT coalesce((SELECT mode FROM chain WHERE mode IS NOT NULL ORDER BY distance LIMIT 1), dep_default) AS setting,
               (SELECT ceiling FROM chain WHERE depth = 0) AS ceiling)
    SELECT (ARRAY['off', 'index', 'full'])[least(
               array_position(ARRAY['off', 'index', 'full'], setting),
               coalesce(array_position(ARRAY['off', 'index', 'full'], ceiling), 3),
               coalesce(array_position(ARRAY['off', 'index', 'full'], dep_max), 1))]
    FROM picked
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_source_mode(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_source_mode(uuid, text, text) TO codeboard_operator;

-- Purges the blobs of changed and every scope below it whose effective
-- mode is no longer full, in the transaction that changed a setting. The
-- caller must maintain changed itself; it need not see the scopes below.
-- +goose StatementBegin
CREATE FUNCTION cb_purge_scope_blobs(changed uuid, dep_default text, dep_max text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.scope_access a
                   WHERE a.principal_id = public.cb_principal() AND a.scope_id = changed AND a.rank >= 3) THEN
        RAISE EXCEPTION 'purging source needs maintainer on the scope'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    DELETE FROM public.code_blobs b
    WHERE b.scope_id IN (SELECT c.descendant_id FROM public.scope_closure c WHERE c.ancestor_id = changed)
      AND public.cb_source_mode(b.scope_id, dep_default, dep_max) <> 'full';
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_purge_scope_blobs(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_purge_scope_blobs(uuid, text, text) TO codeboard_app;

-- Deletes at most max_rows blobs older than grace that no file node of a
-- graph in their scope references (the graph worker, hourly). The grace
-- lets a client upload blobs before the ingest that references them.
-- +goose StatementBegin
CREATE FUNCTION cb_gc_code_blobs(grace interval, max_rows integer) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    DELETE FROM public.code_blobs b
    WHERE (b.scope_id, b.sha256) IN (
        SELECT x.scope_id, x.sha256 FROM public.code_blobs x
        WHERE x.created_at < now() - grace
          AND NOT EXISTS (SELECT 1 FROM public.code_nodes nd JOIN public.code_graphs g ON g.id = nd.graph_id
                          WHERE g.scope_id = x.scope_id AND nd.kind = 'file' AND nd.attrs ? 'blob'
                            AND nd.attrs->>'blob' = encode(x.sha256, 'hex'))
        LIMIT greatest(max_rows, 0));
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_gc_code_blobs(interval, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_gc_code_blobs(interval, integer) TO codeboard_graph, codeboard_operator;
