-- +goose Up
-- Removing a deleted repo's graphs (docs/design/s5-graph.md, §3.2). When
-- Hagane purges a repo, or moves it to another org, everything the graph
-- database holds for it goes: its graphs with their nodes, edges and
-- embeddings, the ingest history, staged uploads, findings, source blobs,
-- settings and queued embedding jobs. An org's purge takes its private
-- modules. Dropping a graph (DropGraphs) keeps the history; a purge
-- doesn't, so the history's append-only guards let a purge through.
--
-- The guards check a transaction-local setting the purge function sets.
-- They guard against mistakes: no runtime role has DELETE on the history
-- tables, so only these SECURITY DEFINER functions reach the trigger.

-- +goose StatementBegin
CREATE FUNCTION cb_code_graph_commits_guard() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('cb.purge_repo', true) = OLD.repo_id::text THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'table % is append-only (% rejected)', TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;

CREATE OR REPLACE FUNCTION cb_code_graph_changes_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('cb.purge_repo', true) = OLD.repo_id::text THEN
        RETURN OLD;
    END IF;
    IF TG_OP = 'DELETE' AND EXISTS (
        SELECT 1 FROM public.code_graph_commits c, public.code_change_log_settings s
        WHERE c.id = OLD.commit_id AND c.ingested_at < now() - make_interval(days => s.retention_days)) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'table % is append-only (% rejected; only change rows past retention may be deleted)', TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_code_graph_commits_guard() FROM PUBLIC;
DROP TRIGGER code_graph_commits_append_only ON code_graph_commits;
CREATE TRIGGER code_graph_commits_append_only BEFORE UPDATE OR DELETE ON code_graph_commits
    FOR EACH ROW EXECUTE FUNCTION cb_code_graph_commits_guard();

-- Purges repo rid, which the caller administers, and says whether the
-- graph database held it. A reference-tier repo is never purged this way.
-- +goose StatementBegin
CREATE FUNCTION cb_purge_repo(rid uuid) RETURNS boolean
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
    DELETE FROM public.code_ingest_uploads WHERE repo_id = rid; -- and their parts
    DELETE FROM public.code_ingest_parts WHERE repo_id = rid;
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

-- Purges what the graph database holds for org oid, which the caller
-- administers: its private modules. Its repos are purged one by one.
CREATE FUNCTION cb_purge_org(oid uuid) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    IF oid IS NULL OR NOT oid = ANY (public.cb_admin_orgs()) THEN
        RAISE EXCEPTION 'purging an org needs admin on it' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF oid = public.cb_reference_org() THEN
        RAISE EXCEPTION 'the reference tier is not purged' USING ERRCODE = 'insufficient_privilege';
    END IF;
    DELETE FROM public.org_private_modules WHERE org_id = oid;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;

-- The repos the graph database holds outside the reference tier, after
-- after, at most lim: for Hagane to find the ones it no longer has. Ids
-- only, which say nothing a repo's own rows don't.
CREATE FUNCTION cb_tenant_repos(after uuid, lim integer) RETURNS TABLE (id uuid, org_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT r.id, r.org_id FROM public.code_repos r
    WHERE r.org_id IS DISTINCT FROM public.cb_reference_org() AND r.id > coalesce(after, '00000000-0000-0000-0000-000000000000')
    ORDER BY r.id LIMIT greatest(lim, 0)
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_purge_repo(uuid), cb_purge_org(uuid), cb_tenant_repos(uuid, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_purge_repo(uuid), cb_purge_org(uuid), cb_tenant_repos(uuid, integer) TO codeboard_app;

-- +goose Down
DROP FUNCTION cb_tenant_repos(uuid, integer);
DROP FUNCTION cb_purge_org(uuid);
DROP FUNCTION cb_purge_repo(uuid);
DROP TRIGGER code_graph_commits_append_only ON code_graph_commits;
CREATE TRIGGER code_graph_commits_append_only BEFORE UPDATE OR DELETE ON code_graph_commits
    FOR EACH ROW EXECUTE FUNCTION cb_reject_mutation();
DROP FUNCTION cb_code_graph_commits_guard();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_code_graph_changes_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF TG_OP = 'DELETE' AND EXISTS (
        SELECT 1 FROM public.code_graph_commits c, public.code_change_log_settings s
        WHERE c.id = OLD.commit_id AND c.ingested_at < now() - make_interval(days => s.retention_days)) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'table % is append-only (% rejected; only change rows past retention may be deleted)', TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
-- +goose StatementEnd
