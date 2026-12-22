-- +goose Up
-- The graph keyed by Hagane's repos (docs/design/s5-graph.md, G3).
--
-- Hagane decides who may read, write and administer which repos, and
-- each transaction carries its answer: app.read_repos, app.write_repos
-- and app.admin_repos, and for org settings app.read_orgs and
-- app.admin_orgs, each a uuid[] literal set with set_config(..., true)
-- beside app.principal_id. The connection is the trust boundary, as it
-- was for app.principal_id: only Hagane connects as codeboard_app.
--
-- A tenant repo's code_repos.id is its Hagane repo id; every graph row's
-- repo_id (formerly scope_id) is its repo's. The reference tier keeps its
-- organization: its repos are its packages.
--
-- Memories, scopes, principals, agents, signals, todos, the portal, the
-- OAuth server, source settings, the git mirror and the audit log go:
-- Hagane has its own principals, agents, tasks and audit, and always
-- holds the source. There is no data migration: graphs are rebuilt from
-- the repos, and the reference worker refetches.

-- The caller's sets. Each is empty without a principal. A wider grant
-- includes the narrower ones: an admin repo is writable and readable.
-- +goose StatementBegin
CREATE FUNCTION cb_uuid_set(setting text) RETURNS uuid[]
LANGUAGE sql STABLE PARALLEL SAFE
SET search_path = pg_catalog, public, pg_temp
AS $$
    SELECT CASE WHEN public.cb_principal() IS NULL THEN '{}'::uuid[]
                ELSE coalesce(NULLIF(current_setting(setting, true), '')::uuid[], '{}'::uuid[]) END
$$;
-- +goose StatementEnd
CREATE FUNCTION cb_admin_repos() RETURNS uuid[] LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path = pg_catalog, public, pg_temp
    AS $$ SELECT public.cb_uuid_set('app.admin_repos') $$;
CREATE FUNCTION cb_write_repos() RETURNS uuid[] LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path = pg_catalog, public, pg_temp
    AS $$ SELECT public.cb_uuid_set('app.write_repos') || public.cb_admin_repos() $$;
CREATE FUNCTION cb_read_repos() RETURNS uuid[] LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path = pg_catalog, public, pg_temp
    AS $$ SELECT public.cb_uuid_set('app.read_repos') || public.cb_write_repos() $$;
CREATE FUNCTION cb_admin_orgs() RETURNS uuid[] LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path = pg_catalog, public, pg_temp
    AS $$ SELECT public.cb_uuid_set('app.admin_orgs') $$;
CREATE FUNCTION cb_read_orgs() RETURNS uuid[] LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path = pg_catalog, public, pg_temp
    AS $$ SELECT public.cb_uuid_set('app.read_orgs') || public.cb_admin_orgs() $$;
CREATE FUNCTION cb_can_read(repo uuid) RETURNS boolean LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path = pg_catalog, public, pg_temp
    AS $$ SELECT repo = ANY (public.cb_read_repos()) $$;
CREATE FUNCTION cb_can_write(repo uuid) RETURNS boolean LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path = pg_catalog, public, pg_temp
    AS $$ SELECT repo = ANY (public.cb_write_repos()) $$;
CREATE FUNCTION cb_can_admin(repo uuid) RETURNS boolean LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path = pg_catalog, public, pg_temp
    AS $$ SELECT repo = ANY (public.cb_admin_repos()) $$;

-- Every policy on the tables that stay is re-created below.
DROP POLICY app_select ON advisories;
DROP POLICY operator_all ON advisories;
DROP POLICY reference_all ON advisories;
DROP POLICY app_select ON advisory_affected;
DROP POLICY operator_all ON advisory_affected;
DROP POLICY reference_all ON advisory_affected;
DROP POLICY app_select ON advisory_sources;
DROP POLICY operator_all ON advisory_sources;
DROP POLICY reference_all ON advisory_sources;
DROP POLICY app_insert ON code_blobs;
DROP POLICY app_select ON code_blobs;
DROP POLICY app_select_reference ON code_blobs;
DROP POLICY operator_all ON code_blobs;
DROP POLICY reference_own ON code_blobs;
DROP POLICY app_select_reference ON code_callback_summaries;
DROP POLICY graph_select ON code_callback_summaries;
DROP POLICY operator_all ON code_callback_summaries;
DROP POLICY reference_own ON code_callback_summaries;
DROP POLICY app_select ON code_edge_vias;
DROP POLICY graph_all ON code_edge_vias;
DROP POLICY operator_all ON code_edge_vias;
DROP POLICY app_delete ON code_edges;
DROP POLICY app_insert ON code_edges;
DROP POLICY app_select ON code_edges;
DROP POLICY app_select_reference ON code_edges;
DROP POLICY app_update ON code_edges;
DROP POLICY graph_delete ON code_edges;
DROP POLICY graph_delete_through ON code_edges;
DROP POLICY graph_insert ON code_edges;
DROP POLICY graph_insert_through ON code_edges;
DROP POLICY graph_select ON code_edges;
DROP POLICY operator_all ON code_edges;
DROP POLICY reference_own ON code_edges;
DROP POLICY graph_select ON code_edges_reference;
DROP POLICY operator_all ON code_edges_reference;
DROP POLICY graph_select ON code_edges_tenant;
DROP POLICY operator_all ON code_edges_tenant;
DROP POLICY app_delete ON code_external_refs;
DROP POLICY app_insert ON code_external_refs;
DROP POLICY app_select ON code_external_refs;
DROP POLICY app_select_reference ON code_external_refs;
DROP POLICY graph_select ON code_external_refs;
DROP POLICY operator_all ON code_external_refs;
DROP POLICY reference_own ON code_external_refs;
DROP POLICY app_delete ON code_finding_changes;
DROP POLICY app_insert ON code_finding_changes;
DROP POLICY app_select ON code_finding_changes;
DROP POLICY operator_all ON code_finding_changes;
DROP POLICY app_delete ON code_finding_uploads;
DROP POLICY app_insert ON code_finding_uploads;
DROP POLICY app_select ON code_finding_uploads;
DROP POLICY operator_all ON code_finding_uploads;
DROP POLICY app_delete ON code_findings;
DROP POLICY app_insert ON code_findings;
DROP POLICY app_select ON code_findings;
DROP POLICY operator_all ON code_findings;
DROP POLICY app_insert ON code_graph_changes;
DROP POLICY app_select ON code_graph_changes;
DROP POLICY operator_all ON code_graph_changes;
DROP POLICY reference_own ON code_graph_changes;
DROP POLICY app_insert ON code_graph_commits;
DROP POLICY app_select ON code_graph_commits;
DROP POLICY app_select_reference ON code_graph_commits;
DROP POLICY operator_all ON code_graph_commits;
DROP POLICY reference_own ON code_graph_commits;
DROP POLICY app_select ON code_graph_layouts;
DROP POLICY app_select_reference ON code_graph_layouts;
DROP POLICY graph_all ON code_graph_layouts;
DROP POLICY app_select ON code_graph_reports;
DROP POLICY app_select_reference ON code_graph_reports;
DROP POLICY graph_all ON code_graph_reports;
DROP POLICY app_insert ON code_graphs;
DROP POLICY app_select ON code_graphs;
DROP POLICY app_select_reference ON code_graphs;
DROP POLICY app_update ON code_graphs;
DROP POLICY graph_select ON code_graphs;
DROP POLICY graph_update ON code_graphs;
DROP POLICY operator_all ON code_graphs;
DROP POLICY reference_own ON code_graphs;
DROP POLICY worker_select ON code_graphs;
DROP POLICY app_all ON code_ingest_parts;
DROP POLICY operator_all ON code_ingest_parts;
DROP POLICY app_all ON code_ingest_uploads;
DROP POLICY operator_all ON code_ingest_uploads;
DROP POLICY app_select ON code_node_embeddings;
DROP POLICY app_select_reference ON code_node_embeddings;
DROP POLICY graph_select ON code_node_embeddings;
DROP POLICY worker_all ON code_node_embeddings;
DROP POLICY app_delete ON code_nodes;
DROP POLICY app_insert ON code_nodes;
DROP POLICY app_select ON code_nodes;
DROP POLICY app_select_reference ON code_nodes;
DROP POLICY app_update ON code_nodes;
DROP POLICY graph_select ON code_nodes;
DROP POLICY graph_update ON code_nodes;
DROP POLICY operator_all ON code_nodes;
DROP POLICY reference_own ON code_nodes;
DROP POLICY worker_select ON code_nodes;
DROP POLICY graph_select ON code_nodes_reference;
DROP POLICY operator_all ON code_nodes_reference;
DROP POLICY graph_select ON code_nodes_tenant;
DROP POLICY operator_all ON code_nodes_tenant;
DROP POLICY app_insert ON code_repos;
DROP POLICY app_select ON code_repos;
DROP POLICY app_select_reference ON code_repos;
DROP POLICY app_update ON code_repos;
DROP POLICY operator_all ON code_repos;
DROP POLICY reference_own ON code_repos;
DROP POLICY app_insert ON jobs;
DROP POLICY app_insert_code ON jobs;
DROP POLICY app_select ON jobs;
DROP POLICY app_select_code ON jobs;
DROP POLICY mirror_all ON jobs;
DROP POLICY operator_all ON jobs;
DROP POLICY reference_insert_code ON jobs;
DROP POLICY reference_select_code ON jobs;
DROP POLICY worker_all ON jobs;
DROP POLICY app_delete ON org_private_modules;
DROP POLICY app_insert ON org_private_modules;
DROP POLICY app_select ON org_private_modules;
DROP POLICY app_update ON org_private_modules;
DROP POLICY operator_all ON org_private_modules;
DROP POLICY reference_select ON org_private_modules;
DROP POLICY app_select ON reference_fetches;
DROP POLICY operator_all ON reference_fetches;
DROP POLICY reference_all ON reference_fetches;
DROP POLICY app_select ON reference_maven_boms;
DROP POLICY operator_all ON reference_maven_boms;
DROP POLICY reference_all ON reference_maven_boms;
DROP POLICY app_insert ON reference_requests;
DROP POLICY operator_all ON reference_requests;
DROP POLICY reference_all ON reference_requests;
DROP POLICY operator_all ON reference_sumdb_state;
DROP POLICY reference_all ON reference_sumdb_state;
DROP POLICY operator_all ON reference_tier;
DROP POLICY reference_select ON reference_tier;
DROP POLICY app_delete ON scope_finding_style;
DROP POLICY app_insert ON scope_finding_style;
DROP POLICY app_select ON scope_finding_style;
DROP POLICY operator_all ON scope_finding_style;

-- The dropped features' functions (with their triggers) and tables (with
-- the foreign keys into them).
DROP FUNCTION cb_agent(), cb_agent_by_credential(bytea), cb_agent_sessions_guard(), cb_agent_stats(),
    cb_agents_guard(), cb_auth_method(), cb_claim_member_handle(uuid, text),
    cb_disable_doc_imports_below_full(uuid, text, text), cb_memories_before_update(), cb_mirror_after_event(),
    cb_mirror_enqueue(memory_events), cb_mirror_exportable(text), cb_my_orgs(), cb_org(),
    cb_org_members_after_write(), cb_org_members_before_change(), cb_org_ok(uuid), cb_org_settings_after_insert(),
    cb_portal_deliveries(bigint, bigint, integer), cb_principals_handle_guard(), cb_private_modules_on_root(),
    cb_promotion_finalize_source(uuid, uuid), cb_promotion_requests_before_update(),
    cb_purge_scope_blobs(uuid, text, text), cb_refresh_scope_access(uuid), cb_reject_reference_membership(),
    cb_role_rank(text), cb_scope_members_after_write(), cb_scope_members_before_change(),
    cb_scope_members_before_insert(), cb_scopes_after_insert(), cb_scopes_after_insert_access(),
    cb_scopes_before_write(), cb_signal_deliveries_guard(), cb_signal_fan_out(uuid), cb_source_ceiling_on_root(),
    cb_source_mode(uuid, text, text), cb_sweep_agents(interval), cb_sync_idp_grants(uuid, text, text[]),
    cb_todos_guard() CASCADE;
DROP TABLE agent_presence, agent_sessions, agents, approvals, audit_events, conflict_candidates, idempotency_keys,
    idp_group_mappings, memory_doc_links, memory_embeddings, memory_events, memory_revisions, memories,
    mirror_settings, mirror_state, oauth_auth_requests, oauth_clients, oauth_codes, oauth_pending_logins,
    oauth_refresh_tokens, org_members, org_settings, personal_access_tokens, portal_login_states, portal_sessions,
    principal_identities, promotion_requests, released_handles, revision_overrides, scope_access, scope_closure,
    scope_doc_imports, scope_members, scope_source_settings, signal_deliveries, signals, todo_checks, todos,
    scopes, principals CASCADE;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM codeboard_mirror;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM codeboard_mirror;

-- Graphs are rebuilt, so they and the reference worker's state empty out;
-- the tier, advisories, embedding models and the projections' rows stay.
-- pgGraph logs a truncate of the tables it projects for the graph worker to
-- fold. With none of their rows to fold (a new database), the log would
-- only hold the reference projection's prune back until the tier next
-- changes, so the truncate goes unlogged.
-- +goose StatementBegin
DO $$
DECLARE
    quiet boolean := NOT EXISTS (SELECT 1 FROM code_nodes) AND NOT EXISTS (SELECT 1 FROM code_edges);
    r record;
BEGIN
    IF quiet THEN
        FOR r IN SELECT t.tgrelid::regclass AS rel, t.tgname FROM pg_trigger t
                 JOIN pg_proc p ON p.oid = t.tgfoid JOIN pg_namespace n ON n.oid = p.pronamespace
                 WHERE n.nspname = 'graph' AND p.proname LIKE '\_sync\_%\_truncate' LOOP
            EXECUTE format('ALTER TABLE %s DISABLE TRIGGER %I', r.rel, r.tgname);
        END LOOP;
    END IF;
    ALTER TABLE code_graph_commits DISABLE TRIGGER code_graph_commits_no_truncate;
    ALTER TABLE code_graph_changes DISABLE TRIGGER code_graph_changes_no_truncate;
    TRUNCATE code_repos, code_graphs, code_graph_commits, code_graph_changes, code_nodes, code_edges, code_edge_vias,
        code_external_refs, code_callback_summaries, code_node_embeddings, code_graph_layouts, code_graph_reports,
        code_blobs, code_ingest_uploads, code_ingest_parts, code_findings, code_finding_uploads,
        code_finding_changes, reference_fetches, reference_requests, reference_maven_boms, reference_sumdb_state, jobs;
    ALTER TABLE code_graph_commits ENABLE TRIGGER code_graph_commits_no_truncate;
    ALTER TABLE code_graph_changes ENABLE TRIGGER code_graph_changes_no_truncate;
    IF quiet THEN
        FOR r IN SELECT t.tgrelid::regclass AS rel, t.tgname FROM pg_trigger t
                 JOIN pg_proc p ON p.oid = t.tgfoid JOIN pg_namespace n ON n.oid = p.pronamespace
                 WHERE n.nspname = 'graph' AND p.proname LIKE '\_sync\_%\_truncate' LOOP
            EXECUTE format('ALTER TABLE %s ENABLE TRIGGER %I', r.rel, r.tgname);
        END LOOP;
    END IF;
END $$;
-- +goose StatementEnd

-- A graph's repo_id was its code_repos row; the repo id now is that row's
-- id, and the scope column goes.
ALTER TABLE code_graphs DROP CONSTRAINT code_graphs_repo_id_scope_id_fkey;
ALTER TABLE code_graphs DROP COLUMN repo_id;
ALTER TABLE code_graphs RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_graphs ADD CONSTRAINT code_graphs_repo_id_ref_key UNIQUE (repo_id, ref);
ALTER TABLE code_graphs RENAME CONSTRAINT code_graphs_id_scope_id_key TO code_graphs_id_repo_id_key;
ALTER TABLE code_repos DROP COLUMN scope_id;

ALTER TABLE code_blobs RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_callback_summaries RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_edge_vias RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_edges RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_external_refs RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_finding_changes RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_finding_uploads RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_findings RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_graph_changes RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_graph_commits RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_graph_layouts RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_graph_reports RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_ingest_parts RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_ingest_uploads RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_node_embeddings RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_nodes RENAME COLUMN scope_id TO repo_id;

-- Findings are a repo's: the repo name beside its id goes. (A staged
-- upload keeps the name, to create the repo's row when it finalizes.)
ALTER TABLE code_findings DROP COLUMN repo;
ALTER TABLE code_finding_uploads DROP COLUMN repo;
CREATE UNIQUE INDEX code_findings_key_idx ON code_findings (repo_id, ref, tool, fingerprint);
CREATE INDEX code_findings_path_idx ON code_findings (repo_id, ref, path);
CREATE INDEX code_finding_uploads_branch_idx ON code_finding_uploads (repo_id, ref, tool, id);

-- Style findings are a repo's opt-in, set by its admins.
ALTER TABLE scope_finding_style RENAME TO code_finding_style;
ALTER TABLE code_finding_style RENAME COLUMN scope_id TO repo_id;
ALTER TABLE code_finding_style RENAME CONSTRAINT scope_finding_style_pkey TO code_finding_style_pkey;

-- Private modules are an org's (Hagane's org id); open question 2 of the
-- design decides whether they become an enterprise's.

-- The policies, against the caller's repos.
CREATE POLICY app_select ON advisories FOR SELECT TO codeboard_app
    USING (public.cb_principal() IS NOT NULL);
CREATE POLICY operator_all ON advisories FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_all ON advisories FOR ALL TO codeboard_reference
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_select ON advisory_affected FOR SELECT TO codeboard_app
    USING (public.cb_principal() IS NOT NULL);
CREATE POLICY operator_all ON advisory_affected FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_all ON advisory_affected FOR ALL TO codeboard_reference
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_select ON advisory_sources FOR SELECT TO codeboard_app
    USING (public.cb_principal() IS NOT NULL);
CREATE POLICY operator_all ON advisory_sources FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_all ON advisory_sources FOR ALL TO codeboard_reference
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_insert ON code_blobs FOR INSERT TO codeboard_app
    WITH CHECK ((created_by = public.cb_principal()) AND (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])));
CREATE POLICY app_select ON code_blobs FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_blobs FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY operator_all ON code_blobs FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_own ON code_blobs FOR ALL TO codeboard_reference
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))
    WITH CHECK (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org));
CREATE POLICY app_select_reference ON code_callback_summaries FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY graph_select ON code_callback_summaries FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY operator_all ON code_callback_summaries FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_own ON code_callback_summaries FOR ALL TO codeboard_reference
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))
    WITH CHECK (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org));
CREATE POLICY app_select ON code_edge_vias FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY graph_all ON code_edge_vias FOR ALL TO codeboard_graph
    USING (true)
    WITH CHECK (true);
CREATE POLICY operator_all ON code_edge_vias FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_delete ON code_edges FOR DELETE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY app_insert ON code_edges FOR INSERT TO codeboard_app
    WITH CHECK ((repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])) AND (kind <> 'semantically_similar_to'::text) AND (origin_path <> '.codeboard/through'::text));
CREATE POLICY app_select ON code_edges FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_edges FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY app_update ON code_edges FOR UPDATE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]))
    WITH CHECK (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY graph_delete ON code_edges FOR DELETE TO codeboard_graph
    USING (kind = 'semantically_similar_to'::text);
CREATE POLICY graph_delete_through ON code_edges FOR DELETE TO codeboard_graph
    USING (origin_path = '.codeboard/through'::text);
CREATE POLICY graph_insert ON code_edges FOR INSERT TO codeboard_graph
    WITH CHECK ((kind = 'semantically_similar_to'::text) AND (provenance = 'inferred'::text));
CREATE POLICY graph_insert_through ON code_edges FOR INSERT TO codeboard_graph
    WITH CHECK ((kind = 'calls'::text) AND (provenance = 'inferred'::text) AND (origin_path = '.codeboard/through'::text));
CREATE POLICY graph_select ON code_edges FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY operator_all ON code_edges FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_own ON code_edges FOR ALL TO codeboard_reference
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))
    WITH CHECK (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org));
CREATE POLICY graph_select ON code_edges_reference FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY operator_all ON code_edges_reference FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY graph_select ON code_edges_tenant FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY operator_all ON code_edges_tenant FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_delete ON code_external_refs FOR DELETE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY app_insert ON code_external_refs FOR INSERT TO codeboard_app
    WITH CHECK (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY app_select ON code_external_refs FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_external_refs FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY graph_select ON code_external_refs FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY operator_all ON code_external_refs FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_own ON code_external_refs FOR ALL TO codeboard_reference
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))
    WITH CHECK (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org));
CREATE POLICY app_delete ON code_finding_changes FOR DELETE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY app_insert ON code_finding_changes FOR INSERT TO codeboard_app
    WITH CHECK ((repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])) AND (upload_id IN ( SELECT u.id FROM code_finding_uploads u WHERE ((u.repo_id = code_finding_changes.repo_id) AND (u.uploaded_by = public.cb_principal())))));
CREATE POLICY app_select ON code_finding_changes FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY operator_all ON code_finding_changes FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_delete ON code_finding_uploads FOR DELETE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY app_insert ON code_finding_uploads FOR INSERT TO codeboard_app
    WITH CHECK ((uploaded_by = public.cb_principal()) AND (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])));
CREATE POLICY app_select ON code_finding_uploads FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY operator_all ON code_finding_uploads FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_delete ON code_findings FOR DELETE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY app_insert ON code_findings FOR INSERT TO codeboard_app
    WITH CHECK ((uploaded_by = public.cb_principal()) AND (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])));
CREATE POLICY app_select ON code_findings FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY operator_all ON code_findings FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_insert ON code_graph_changes FOR INSERT TO codeboard_app
    WITH CHECK ((repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])) AND (EXISTS ( SELECT 1 FROM code_graph_commits c WHERE ((c.id = code_graph_changes.commit_id) AND (c.ingested_by = public.cb_principal()) AND (c.ingested_at = now())))));
CREATE POLICY app_select ON code_graph_changes FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY operator_all ON code_graph_changes FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_own ON code_graph_changes FOR ALL TO codeboard_reference
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))
    WITH CHECK (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org));
CREATE POLICY app_insert ON code_graph_commits FOR INSERT TO codeboard_app
    WITH CHECK ((ingested_by = public.cb_principal()) AND (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])));
CREATE POLICY app_select ON code_graph_commits FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_graph_commits FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY operator_all ON code_graph_commits FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_own ON code_graph_commits FOR ALL TO codeboard_reference
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))
    WITH CHECK (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org));
CREATE POLICY app_select ON code_graph_layouts FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_graph_layouts FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY graph_all ON code_graph_layouts FOR ALL TO codeboard_graph
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_select ON code_graph_reports FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_graph_reports FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY graph_all ON code_graph_reports FOR ALL TO codeboard_graph
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_insert ON code_graphs FOR INSERT TO codeboard_app
    WITH CHECK ((created_by = public.cb_principal()) AND (head_commit IS NULL) AND (state_version = 1) AND (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])));
CREATE POLICY app_select ON code_graphs FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_graphs FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY app_update ON code_graphs FOR UPDATE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]))
    WITH CHECK (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY graph_select ON code_graphs FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY graph_update ON code_graphs FOR UPDATE TO codeboard_graph
    USING (true)
    WITH CHECK (true);
CREATE POLICY operator_all ON code_graphs FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_own ON code_graphs FOR ALL TO codeboard_reference
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))
    WITH CHECK (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org));
CREATE POLICY worker_select ON code_graphs FOR SELECT TO codeboard_worker
    USING (true);
CREATE POLICY app_all ON code_ingest_parts FOR ALL TO codeboard_app
    USING ((principal_id = public.cb_principal()) AND (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])))
    WITH CHECK ((principal_id = public.cb_principal()) AND (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])));
CREATE POLICY operator_all ON code_ingest_parts FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_all ON code_ingest_uploads FOR ALL TO codeboard_app
    USING ((principal_id = public.cb_principal()) AND (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])))
    WITH CHECK ((principal_id = public.cb_principal()) AND (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])));
CREATE POLICY operator_all ON code_ingest_uploads FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_select ON code_node_embeddings FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_node_embeddings FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY graph_select ON code_node_embeddings FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY worker_all ON code_node_embeddings FOR ALL TO codeboard_worker
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_delete ON code_nodes FOR DELETE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY app_insert ON code_nodes FOR INSERT TO codeboard_app
    WITH CHECK (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY app_select ON code_nodes FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_nodes FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY app_update ON code_nodes FOR UPDATE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]))
    WITH CHECK (repo_id = ANY ((SELECT public.cb_write_repos())::uuid[]));
CREATE POLICY graph_select ON code_nodes FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY graph_update ON code_nodes FOR UPDATE TO codeboard_graph
    USING (true)
    WITH CHECK (true);
CREATE POLICY operator_all ON code_nodes FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_own ON code_nodes FOR ALL TO codeboard_reference
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))
    WITH CHECK (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org));
CREATE POLICY worker_select ON code_nodes FOR SELECT TO codeboard_worker
    USING (true);
CREATE POLICY graph_select ON code_nodes_reference FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY operator_all ON code_nodes_reference FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY graph_select ON code_nodes_tenant FOR SELECT TO codeboard_graph
    USING (true);
CREATE POLICY operator_all ON code_nodes_tenant FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_insert ON code_repos FOR INSERT TO codeboard_app
    WITH CHECK ((created_by = public.cb_principal()) AND (name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'::text) AND (id = ANY ((SELECT public.cb_write_repos())::uuid[])));
CREATE POLICY app_select ON code_repos FOR SELECT TO codeboard_app
    USING (id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY app_select_reference ON code_repos FOR SELECT TO codeboard_app
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org WHERE (public.cb_principal() IS NOT NULL)));
CREATE POLICY app_update ON code_repos FOR UPDATE TO codeboard_app
    USING (id = ANY ((SELECT public.cb_admin_repos())::uuid[]))
    WITH CHECK (id = ANY ((SELECT public.cb_admin_repos())::uuid[]));
CREATE POLICY operator_all ON code_repos FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_own ON code_repos FOR ALL TO codeboard_reference
    USING (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))
    WITH CHECK (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org));
CREATE POLICY app_insert_code ON jobs FOR INSERT TO codeboard_app
    WITH CHECK ((kind = 'embed_code'::text) AND (((payload ->> 'graph_id'::text))::uuid IN ( SELECT g.id FROM code_graphs g WHERE (g.repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])))));
CREATE POLICY app_select_code ON jobs FOR SELECT TO codeboard_app
    USING ((kind = 'embed_code'::text) AND (((payload ->> 'graph_id'::text))::uuid IN ( SELECT g.id FROM code_graphs g WHERE (g.repo_id = ANY ((SELECT public.cb_read_repos())::uuid[])))));
CREATE POLICY operator_all ON jobs FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_insert_code ON jobs FOR INSERT TO codeboard_reference
    WITH CHECK ((kind = 'embed_code'::text) AND (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));
CREATE POLICY reference_select_code ON jobs FOR SELECT TO codeboard_reference
    USING ((kind = 'embed_code'::text) AND (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));
CREATE POLICY worker_all ON jobs FOR ALL TO codeboard_worker
    USING (kind = 'embed_code'::text)
    WITH CHECK (kind = 'embed_code'::text);
CREATE POLICY app_delete ON org_private_modules FOR DELETE TO codeboard_app
    USING (org_id = ANY ((SELECT public.cb_admin_orgs())::uuid[]));
CREATE POLICY app_insert ON org_private_modules FOR INSERT TO codeboard_app
    WITH CHECK ((updated_by = public.cb_principal()) AND (org_id = ANY ((SELECT public.cb_admin_orgs())::uuid[])));
CREATE POLICY app_select ON org_private_modules FOR SELECT TO codeboard_app
    USING (org_id = ANY ((SELECT public.cb_read_orgs())::uuid[]));
CREATE POLICY app_update ON org_private_modules FOR UPDATE TO codeboard_app
    USING (org_id = ANY ((SELECT public.cb_admin_orgs())::uuid[]))
    WITH CHECK ((updated_by = public.cb_principal()) AND (org_id = ANY ((SELECT public.cb_admin_orgs())::uuid[])));
CREATE POLICY operator_all ON org_private_modules FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_select ON org_private_modules FOR SELECT TO codeboard_reference
    USING (true);
CREATE POLICY app_select ON reference_fetches FOR SELECT TO codeboard_app
    USING (public.cb_principal() IS NOT NULL);
CREATE POLICY operator_all ON reference_fetches FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_all ON reference_fetches FOR ALL TO codeboard_reference
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_select ON reference_maven_boms FOR SELECT TO codeboard_app
    USING (public.cb_principal() IS NOT NULL);
CREATE POLICY operator_all ON reference_maven_boms FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_all ON reference_maven_boms FOR ALL TO codeboard_reference
    USING (true)
    WITH CHECK (true);
CREATE POLICY app_insert ON reference_requests FOR INSERT TO codeboard_app
    WITH CHECK (public.cb_principal() IS NOT NULL);
CREATE POLICY operator_all ON reference_requests FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_all ON reference_requests FOR ALL TO codeboard_reference
    USING (true)
    WITH CHECK (true);
CREATE POLICY operator_all ON reference_sumdb_state FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_all ON reference_sumdb_state FOR ALL TO codeboard_reference
    USING (true)
    WITH CHECK (true);
CREATE POLICY operator_all ON reference_tier FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);
CREATE POLICY reference_select ON reference_tier FOR SELECT TO codeboard_reference
    USING (true);
CREATE POLICY app_delete ON code_finding_style FOR DELETE TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_admin_repos())::uuid[]));
CREATE POLICY app_insert ON code_finding_style FOR INSERT TO codeboard_app
    WITH CHECK ((enabled_by = public.cb_principal()) AND (repo_id = ANY ((SELECT public.cb_admin_repos())::uuid[])));
CREATE POLICY app_select ON code_finding_style FOR SELECT TO codeboard_app
    USING (repo_id = ANY ((SELECT public.cb_read_repos())::uuid[]));
CREATE POLICY operator_all ON code_finding_style FOR ALL TO codeboard_operator
    USING (true)
    WITH CHECK (true);

-- The functions that checked a scope check the caller's repos.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_graph_readable(graph uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
    SELECT public.cb_principal() IS NOT NULL AND EXISTS (
        SELECT 1 FROM public.code_graphs g
        WHERE g.id = graph
          AND (g.repo_id = ANY (public.cb_read_repos()) OR g.org_id = public.cb_reference_org()))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_drop_code_graph_layout(graph uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE n bigint;
BEGIN
    DELETE FROM public.code_graph_layouts l
    USING public.code_graphs g
    WHERE l.graph_id = graph AND g.id = l.graph_id AND g.head_commit IS NULL
      AND g.repo_id = ANY (public.cb_write_repos());
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_drop_code_graph_report(graph uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE n bigint;
BEGIN
    DELETE FROM public.code_graph_reports r
    USING public.code_graphs g
    WHERE r.graph_id = graph AND g.id = r.graph_id AND g.head_commit IS NULL
      AND g.repo_id = ANY (public.cb_write_repos());
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_gc_code_blobs(grace interval, max_rows integer) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE n bigint;
BEGIN
    DELETE FROM public.code_blobs b
    WHERE (b.repo_id, b.sha256) IN (
        SELECT x.repo_id, x.sha256 FROM public.code_blobs x
        WHERE x.created_at < now() - grace
          AND NOT EXISTS (SELECT 1 FROM public.code_nodes nd JOIN public.code_graphs g ON g.id = nd.graph_id
                          WHERE g.repo_id = x.repo_id AND nd.kind = 'file' AND nd.attrs ? 'blob'
                            AND nd.attrs->>'blob' = encode(x.sha256, 'hex'))
        LIMIT greatest(max_rows, 0));
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_grep_graph_source(g uuid, pattern text, is_regex boolean, case_sensitive boolean,
    path_prefix text, max_files integer) RETURNS TABLE(file_path text, content text)
LANGUAGE plpgsql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE
    repo uuid;
    lit text;
    op text;
BEGIN
    SELECT cg.repo_id INTO repo FROM public.code_graphs cg WHERE cg.id = g;
    IF repo IS NULL OR NOT repo = ANY (public.cb_read_repos()) THEN
        RAISE EXCEPTION 'searching stored source needs read access to the graph''s repo'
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
        WHERE b.repo_id = $1
          AND (CASE WHEN position('\x00'::bytea IN b.content) = 0 THEN public.cb_blob_text(b.content) END) %s $2
          AND n.graph_id = $3 AND n.kind = 'file' AND n.attrs ? 'blob'
          AND ($4 = '' OR starts_with(n.file_path, $4))
        ORDER BY n.file_path
        LIMIT greatest($5, 0)$q$, op)
    USING repo, lit, g, path_prefix, max_files;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_code_node_embeddings_node() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
BEGIN
    -- The row the foreign key would have locked: a node deleted in a
    -- concurrent transaction waits for this one, or makes it fail here.
    PERFORM 1 FROM public.code_nodes n
    WHERE n.id = NEW.node_id AND n.graph_id = NEW.graph_id AND n.repo_id = NEW.repo_id
    FOR KEY SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'code_node_embeddings: no node % in graph %', NEW.node_id, NEW.graph_id
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- The tier's organization is an id of its own, with no tenant repos.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_tier_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.code_repos r WHERE r.org_id = NEW.org_id) THEN
        RAISE EXCEPTION 'the reference tier organization must have no repositories'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- A row's org is its repo's. The keys that tied org_id to the scope went
-- with scopes; without them a writer on a repo could label its rows with
-- the reference tier's org, which every principal reads and every graph
-- resolves into (cb_code_partition_check routes by org_id alone). Uploads
-- and style settings precede the repo's row and carry no org a policy
-- reads: an upload's org is checked when the graph is written from it.
ALTER TABLE code_repos ADD CONSTRAINT code_repos_id_org_id_key UNIQUE (id, org_id);
ALTER TABLE code_blobs ADD CONSTRAINT code_blobs_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_callback_summaries ADD CONSTRAINT code_callback_summaries_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_edge_vias ADD CONSTRAINT code_edge_vias_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_edges ADD CONSTRAINT code_edges_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_external_refs ADD CONSTRAINT code_external_refs_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_finding_changes ADD CONSTRAINT code_finding_changes_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_finding_uploads ADD CONSTRAINT code_finding_uploads_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_findings ADD CONSTRAINT code_findings_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_graph_changes ADD CONSTRAINT code_graph_changes_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_graph_commits ADD CONSTRAINT code_graph_commits_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_graph_layouts ADD CONSTRAINT code_graph_layouts_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_graph_reports ADD CONSTRAINT code_graph_reports_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_graphs ADD CONSTRAINT code_graphs_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_node_embeddings ADD CONSTRAINT code_node_embeddings_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);
ALTER TABLE code_nodes ADD CONSTRAINT code_nodes_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES code_repos (id, org_id);

-- A repo is in an org its caller reads, and never in the reference tier's:
-- that org's repos are the reference worker's alone.
ALTER POLICY app_insert ON code_repos WITH CHECK (created_by = cb_principal()
    AND name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'
    AND id = ANY ((SELECT public.cb_write_repos())::uuid[])
    AND org_id = ANY ((SELECT public.cb_read_orgs())::uuid[])
    AND org_id IS DISTINCT FROM public.cb_reference_org());
ALTER POLICY app_update ON code_repos WITH CHECK (id = ANY ((SELECT public.cb_admin_repos())::uuid[])
    AND org_id = ANY ((SELECT public.cb_read_orgs())::uuid[])
    AND org_id IS DISTINCT FROM public.cb_reference_org());

-- +goose Down
-- Intentionally irreversible.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00061_hagane_repos cannot be reversed'; END $$;
-- +goose StatementEnd
