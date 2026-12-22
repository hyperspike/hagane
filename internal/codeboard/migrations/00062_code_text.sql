-- +goose Up
-- The text of each Hagane branch graph's files, for code search across
-- repos (Hagane's docs/design/search.md, P3). A build writes it from the
-- tree it extracted, so it is the graph's commit. Contents are stored once
-- however many branches and repos hold them, and a trigram index finds
-- the files a literal or a regular expression could match without
-- reading the rest. One search then covers every repo the caller can
-- read, where graph_grep reads one graph (cb_grep_graph_source: within a
-- repo a scan is fast, and a trigram index there changed nothing).
--
-- Only the functions below read or write these tables: the app role has
-- no grant on them. Reads are limited to cb_read_repos(), writes to
-- cb_write_repos(), as the graph's are.

CREATE TABLE code_text_blobs (
    sha256  bytea PRIMARY KEY,
    content text NOT NULL CHECK (octet_length(content) <= 1048576),
    CHECK (sha256 = sha256(convert_to(content, 'UTF8')))
);
CREATE INDEX code_text_blobs_trgm ON code_text_blobs USING gin (content gin_trgm_ops);

-- A branch's indexed text, at a commit.
CREATE TABLE code_text_refs (
    repo_id    uuid NOT NULL,
    ref        text NOT NULL,
    commit     text NOT NULL,
    indexed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repo_id, ref)
);

CREATE TABLE code_text_files (
    repo_id uuid NOT NULL,
    ref     text NOT NULL,
    path    text NOT NULL,
    sha256  bytea NOT NULL REFERENCES code_text_blobs (sha256),
    PRIMARY KEY (repo_id, ref, path),
    FOREIGN KEY (repo_id, ref) REFERENCES code_text_refs (repo_id, ref) ON DELETE CASCADE
);
CREATE INDEX code_text_files_blob ON code_text_files (sha256);

-- As code_blobs (00023): forced, with only the operator's policy, which
-- the functions below run under as their owner.
ALTER TABLE code_text_blobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_text_blobs FORCE ROW LEVEL SECURITY;
ALTER TABLE code_text_refs ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_text_refs FORCE ROW LEVEL SECURITY;
ALTER TABLE code_text_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_text_files FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON code_text_blobs TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY operator_all ON code_text_refs TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY operator_all ON code_text_files TO codeboard_operator USING (true) WITH CHECK (true);
GRANT SELECT, INSERT, UPDATE, DELETE ON code_text_blobs, code_text_refs, code_text_files TO codeboard_operator;

-- Starts replacing a branch's text: its files go, and the blobs no other
-- file holds. The files follow in batches (cb_code_text_add), in the same
-- transaction.
-- +goose StatementBegin
CREATE FUNCTION cb_code_text_begin(repo uuid, ref_ text, commit_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    old bytea[];
BEGIN
    IF NOT public.cb_can_write(repo) THEN
        RAISE EXCEPTION 'indexing a graph''s text needs write access to its repo' USING ERRCODE = 'insufficient_privilege';
    END IF;
    WITH gone AS (DELETE FROM public.code_text_files f WHERE f.repo_id = repo AND f.ref = ref_ RETURNING f.sha256)
    SELECT coalesce(array_agg(DISTINCT gone.sha256), '{}') INTO old FROM gone;
    -- A build of another branch may be taking one of these blobs up as
    -- they go: then they stay, for the next build to drop.
    BEGIN
        DELETE FROM public.code_text_blobs b WHERE b.sha256 = ANY (old)
            AND NOT EXISTS (SELECT 1 FROM public.code_text_files f WHERE f.sha256 = b.sha256);
    EXCEPTION WHEN foreign_key_violation THEN
        NULL;
    END;
    INSERT INTO public.code_text_refs (repo_id, ref, commit, indexed_at) VALUES (repo, ref_, commit_, now())
    ON CONFLICT (repo_id, ref) DO UPDATE SET commit = EXCLUDED.commit, indexed_at = EXCLUDED.indexed_at;
END;
$$;
-- +goose StatementEnd

-- A batch of a branch's files, after cb_code_text_begin.
-- +goose StatementBegin
CREATE FUNCTION cb_code_text_add(repo uuid, ref_ text, paths text[], contents text[]) RETURNS integer
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    n integer;
BEGIN
    IF NOT public.cb_can_write(repo) THEN
        RAISE EXCEPTION 'indexing a graph''s text needs write access to its repo' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF cardinality(paths) IS DISTINCT FROM cardinality(contents) THEN
        RAISE EXCEPTION 'paths and contents differ in length' USING ERRCODE = 'invalid_parameter_value';
    END IF;
    -- DO UPDATE ... WHERE false, not DO NOTHING: it locks a blob already
    -- there without rewriting it (or its index entries), so another
    -- branch's clean-up can't drop it under this one.
    INSERT INTO public.code_text_blobs (sha256, content)
    SELECT DISTINCT sha256(convert_to(c, 'UTF8')), c FROM unnest(contents) c
    ON CONFLICT (sha256) DO UPDATE SET content = EXCLUDED.content WHERE false;
    INSERT INTO public.code_text_files (repo_id, ref, path, sha256)
    SELECT repo, ref_, p, sha256(convert_to(c, 'UTF8')) FROM unnest(paths, contents) AS t(p, c)
    ON CONFLICT (repo_id, ref, path) DO UPDATE SET sha256 = EXCLUDED.sha256;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd

-- Drops a branch's text, with its graph.
-- +goose StatementBegin
CREATE FUNCTION cb_code_text_drop(repo uuid, ref_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    old bytea[];
BEGIN
    IF NOT public.cb_can_write(repo) THEN
        RAISE EXCEPTION 'dropping a graph''s text needs write access to its repo' USING ERRCODE = 'insufficient_privilege';
    END IF;
    WITH gone AS (DELETE FROM public.code_text_files f WHERE f.repo_id = repo AND f.ref = ref_ RETURNING f.sha256)
    SELECT coalesce(array_agg(DISTINCT gone.sha256), '{}') INTO old FROM gone;
    DELETE FROM public.code_text_refs r WHERE r.repo_id = repo AND r.ref = ref_;
    -- A build of another branch may be taking one of these blobs up as
    -- they go: then they stay, for the next build to drop.
    BEGIN
        DELETE FROM public.code_text_blobs b WHERE b.sha256 = ANY (old)
            AND NOT EXISTS (SELECT 1 FROM public.code_text_files f WHERE f.sha256 = b.sha256);
    EXCEPTION WHEN foreign_key_violation THEN
        NULL;
    END;
END;
$$;
-- +goose StatementEnd

-- Which of the branches named (repos[i] at refs[i]) have their text
-- indexed, and at which commit; only those the caller can read.
-- +goose StatementBegin
CREATE FUNCTION cb_code_text_refs(repos uuid[], refs text[]) RETURNS TABLE (repo_id uuid, ref text, commit text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT r.repo_id, r.ref, r.commit
    FROM unnest(repos, refs) AS t(repo, ref)
    JOIN public.code_text_refs r ON r.repo_id = t.repo AND r.ref = t.ref
    WHERE t.repo = ANY (public.cb_read_repos())
$$;
-- +goose StatementEnd

-- The files of the branches named (repos[i] at refs[i], in that order)
-- whose text matches pattern: a literal, or with is_regex a POSIX regular
-- expression, under path_prefix; at most max_files. Only branches the
-- caller can read are searched. The trigram index narrows the blobs to
-- those that could match, unless the pattern has no three characters in
-- a row to look for; then it reads them all, under the caller's timeout.
-- +goose StatementBegin
CREATE FUNCTION cb_code_text_search(repos uuid[], refs text[], pattern text, is_regex boolean, case_sensitive boolean,
    path_prefix text, max_files integer)
RETURNS TABLE (ord integer, repo_id uuid, ref text, commit text, file_path text, content text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    lit text;
    op text;
    readable uuid[] := public.cb_read_repos();
BEGIN
    -- One of four fixed operators; the values are bound, never formatted
    -- in.
    IF is_regex THEN
        -- Newline-sensitive (n): ^, $ and . work within a line, as the
        -- caller matches each line. Options the pattern opens with get
        -- n added to them.
        lit := CASE WHEN pattern ~ '^\(\?[a-zA-Z]+\)' THEN '(?n' || substr(pattern, 3) ELSE '(?n)' || pattern END;
        op := CASE WHEN case_sensitive THEN '~' ELSE '~*' END;
    ELSE
        lit := '%' || replace(replace(replace(pattern, '\', '\\'), '%', '\%'), '_', '\_') || '%';
        op := CASE WHEN case_sensitive THEN 'LIKE' ELSE 'ILIKE' END;
    END IF;
    RETURN QUERY EXECUTE format($q$
        WITH want AS (
            SELECT t.ord::integer AS ord, t.repo, t.ref FROM unnest($1::uuid[], $2::text[]) WITH ORDINALITY AS t(repo, ref, ord)
            WHERE t.repo = ANY ($6)),
        hit AS (SELECT b.sha256, b.content FROM public.code_text_blobs b WHERE b.content %s $3)
        SELECT w.ord, f.repo_id, f.ref, r.commit, f.path, hit.content
        FROM hit
        JOIN public.code_text_files f ON f.sha256 = hit.sha256
        JOIN want w ON w.repo = f.repo_id AND w.ref = f.ref
        JOIN public.code_text_refs r ON r.repo_id = f.repo_id AND r.ref = f.ref
        WHERE ($4 = '' OR starts_with(f.path, $4))
        ORDER BY w.ord, f.path
        LIMIT greatest($5, 0)$q$, op)
    USING repos, refs, lit, path_prefix, max_files, readable;
END;
$$;
-- +goose StatementEnd

REVOKE EXECUTE ON FUNCTION cb_code_text_begin(uuid, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_code_text_add(uuid, text, text[], text[]) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_code_text_drop(uuid, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_code_text_refs(uuid[], text[]) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_code_text_search(uuid[], text[], text, boolean, boolean, text, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_code_text_begin(uuid, text, text) TO codeboard_app;
GRANT EXECUTE ON FUNCTION cb_code_text_add(uuid, text, text[], text[]) TO codeboard_app;
GRANT EXECUTE ON FUNCTION cb_code_text_drop(uuid, text) TO codeboard_app;
GRANT EXECUTE ON FUNCTION cb_code_text_refs(uuid[], text[]) TO codeboard_app;
GRANT EXECUTE ON FUNCTION cb_code_text_search(uuid[], text[], text, boolean, boolean, text, integer) TO codeboard_app;

-- +goose Down
DROP FUNCTION cb_code_text_search(uuid[], text[], text, boolean, boolean, text, integer);
DROP FUNCTION cb_code_text_refs(uuid[], text[]);
DROP FUNCTION cb_code_text_drop(uuid, text);
DROP FUNCTION cb_code_text_add(uuid, text, text[], text[]);
DROP FUNCTION cb_code_text_begin(uuid, text, text);
DROP TABLE code_text_files;
DROP TABLE code_text_refs;
DROP TABLE code_text_blobs;
