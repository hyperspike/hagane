-- +goose Up
-- Lexical search over stored source (graph_grep;
-- docs/decisions/source-on-server.md, step 5).
--
-- The search is a SECURITY DEFINER function that checks access itself: a
-- role on the graph's own scope (rank 1-3, never inherited), exactly as
-- code_blobs' RLS policy reads. The caller checks the scope's source mode
-- first. It scans the graph's files without an index: a trigram index
-- (which only a function like this could use under forced RLS, 00013) was
-- measured on argo-cd (18.7 MB) and gave no gain, at 8.7 MB of index and
-- slower uploads; a scan reads ~19 MB in about 35 ms.

-- Stored files are UTF-8 (sourcestore checks), and so is the database.
-- +goose StatementBegin
CREATE FUNCTION cb_blob_text(content bytea) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE SET search_path = pg_catalog, pg_temp AS $$
    SELECT convert_from(content, 'UTF8')
$$;
-- +goose StatementEnd

-- Files of graph g whose text matches pattern (a literal, or a POSIX
-- regular expression when is_regex), optionally under path_prefix, at
-- most max_files, by path. Only the versions the graph's file nodes name.
-- +goose StatementBegin
CREATE FUNCTION cb_grep_graph_source(g uuid, pattern text, is_regex boolean, case_sensitive boolean,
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
        WHERE b.scope_id = $1 AND public.cb_blob_text(b.content) %s $2
          AND n.graph_id = $3 AND n.kind = 'file' AND n.attrs ? 'blob'
          AND ($4 = '' OR starts_with(n.file_path, $4))
        ORDER BY n.file_path
        LIMIT greatest($5, 0)$q$, op)
    USING sc, lit, g, path_prefix, max_files;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_grep_graph_source(uuid, text, boolean, boolean, text, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_grep_graph_source(uuid, text, boolean, boolean, text, integer) TO codeboard_app;
