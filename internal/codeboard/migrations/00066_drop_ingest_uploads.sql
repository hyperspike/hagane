-- +goose Up
-- Staged ingest uploads go (docs/design/s5-graph.md, §1.2). Codeboard's
-- client sent a large extraction as parts, staged here; Hagane builds
-- every graph itself and writes it in-process, so nothing stages any
-- more. cb_purge_repo no longer deletes from them.
DROP FUNCTION cb_purge_ingest_uploads();
DROP TABLE code_ingest_parts;
DROP TABLE code_ingest_uploads;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_purge_repo(rid uuid) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE org uuid; old_text bytea[];
BEGIN
    IF rid IS NULL OR NOT rid = ANY (public.cb_admin_repos()) THEN
        RAISE EXCEPTION 'purging a repo needs admin on it' USING ERRCODE = 'insufficient_privilege';
    END IF;
    SELECT r.org_id INTO org FROM public.code_repos r WHERE r.id = rid FOR UPDATE;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    IF org = public.cb_reference_org() THEN
        RAISE EXCEPTION 'the reference tier''s repos are not purged' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('cb.purge_repo', rid::text, true);
    -- Embedding jobs name the graph in their payload.
    DELETE FROM public.jobs j WHERE j.kind = 'embed_code'
        AND (j.payload->>'graph_id')::uuid IN (SELECT g.id FROM public.code_graphs g WHERE g.repo_id = rid);
    DELETE FROM public.code_finding_changes WHERE repo_id = rid;
    DELETE FROM public.code_finding_uploads WHERE repo_id = rid;
    DELETE FROM public.code_findings WHERE repo_id = rid;
    DELETE FROM public.code_finding_style WHERE repo_id = rid;
    DELETE FROM public.code_node_embeddings WHERE repo_id = rid;
    -- Code search's text (00062) and issues' embeddings (00063). A blob
    -- stays while another repo's file still has it.
    WITH gone AS (DELETE FROM public.code_text_files f WHERE f.repo_id = rid RETURNING f.sha256)
    SELECT coalesce(array_agg(DISTINCT gone.sha256), '{}') INTO old_text FROM gone;
    DELETE FROM public.code_text_refs WHERE repo_id = rid;
    -- A build of another repo may take one up as it goes, as in
    -- cb_code_text_drop: then it stays, for that repo's next drop.
    BEGIN
        DELETE FROM public.code_text_blobs b WHERE b.sha256 = ANY (old_text)
            AND NOT EXISTS (SELECT 1 FROM public.code_text_files f WHERE f.sha256 = b.sha256);
    EXCEPTION WHEN foreign_key_violation THEN
        NULL;
    END;
    DELETE FROM public.issue_embeddings WHERE repo_id = rid;
    DELETE FROM public.code_graph_changes WHERE repo_id = rid;
    DELETE FROM public.code_graph_commits WHERE repo_id = rid;
    -- Nodes, edges, external references, layouts and reports go with
    -- their graphs.
    DELETE FROM public.code_graphs WHERE repo_id = rid;
    DELETE FROM public.code_blobs WHERE repo_id = rid;
    DELETE FROM public.code_repos WHERE id = rid;
    PERFORM set_config('cb.purge_repo', '', true);
    RETURN true;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- Intentionally irreversible.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00066_drop_ingest_uploads cannot be reversed'; END $$;
-- +goose StatementEnd
