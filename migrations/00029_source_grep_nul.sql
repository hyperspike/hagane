-- +goose Up
-- graph_grep skips stored files that hold a NUL byte (docs/decisions/
-- source-on-server.md, step 5).
--
-- Go's utf8.Valid accepts U+0000, so clients and sourcestore stored such
-- files, but PostgreSQL text cannot hold it: cb_blob_text raised 22021 on
-- the first one, and since the search decodes every blob of the scope, one
-- file in any repository of the scope failed every graph_grep there. The
-- client and sourcestore now treat these files as binary; this keeps the
-- ones already stored from breaking the search until the blob clean-up
-- removes them. The CASE guarantees the check runs before the decode,
-- which an AND of the two would not.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_grep_graph_source(g uuid, pattern text, is_regex boolean, case_sensitive boolean,
                                                path_prefix text, max_files integer)
RETURNS TABLE (file_path text, content text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    sc uuid;
    lit text;
    op text;
BEGIN
    SELECT cg.scope_id INTO sc FROM public.code_graphs cg WHERE cg.id = g;
    IF sc IS NULL OR NOT EXISTS (SELECT 1 FROM public.scope_access a
                                 WHERE a.principal_id = public.cb_principal() AND a.scope_id = sc AND a.rank >= 1) THEN
        RAISE EXCEPTION 'searching stored source needs a role on the graph''s scope'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    -- One of four fixed operators; the values are bound, never formatted
    -- in.
    IF is_regex THEN
        lit := pattern;
        op := CASE WHEN case_sensitive THEN '~' ELSE '~*' END;
    ELSE
        lit := '%' || replace(replace(replace(pattern, '\', '\\'), '%', '\%'), '_', '\_') || '%';
        op := CASE WHEN case_sensitive THEN 'LIKE' ELSE 'ILIKE' END;
    END IF;
    RETURN QUERY EXECUTE format($q$
        SELECT n.file_path, public.cb_blob_text(b.content)
        FROM public.code_blobs b
        JOIN public.code_nodes n ON n.attrs->>'blob' = encode(b.sha256, 'hex')
        WHERE b.scope_id = $1
          AND (CASE WHEN position('\x00'::bytea IN b.content) = 0 THEN public.cb_blob_text(b.content) END) %s $2
          AND n.graph_id = $3 AND n.kind = 'file' AND n.attrs ? 'blob'
          AND ($4 = '' OR starts_with(n.file_path, $4))
        ORDER BY n.file_path
        LIMIT greatest($5, 0)$q$, op)
    USING sc, lit, g, path_prefix, max_files;
END;
$$;
-- +goose StatementEnd
