-- +goose Up
-- The public reference tier (docs/decisions/reference-graphs.md, build order
-- step 3): graphs of public dependency versions, stored once per deployment
-- in one organization that every authenticated principal reads and only
-- codeboard_reference writes.
--
-- The organization is ordinary scopes; reference_tier marks it. The operator
-- marks an organization with no members (`codeboard reference init`), and
-- from then on nobody can become a member of any of its scopes, so the only
-- writer is the reference role and the only readers are the policies below.

-- +goose StatementBegin
DO $$
BEGIN
    CREATE ROLE codeboard_reference NOLOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
BEGIN
    GRANT USAGE ON SCHEMA public TO codeboard_reference;
EXCEPTION WHEN insufficient_privilege THEN
    RAISE NOTICE 'not the owner of schema public; grant USAGE to codeboard_reference manually';
END;
$$;
-- +goose StatementEnd

-- At most one row: the reference organization and the service principal
-- the reference worker writes as (created_by, ingested_by).
CREATE TABLE reference_tier (
    org_id       uuid PRIMARY KEY REFERENCES scopes (id),
    principal_id uuid NOT NULL REFERENCES principals (id),
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX reference_tier_singleton_idx ON reference_tier ((true));
CREATE TRIGGER reference_tier_append_only BEFORE UPDATE OR DELETE ON reference_tier
    FOR EACH ROW EXECUTE FUNCTION cb_reject_mutation();
CREATE TRIGGER reference_tier_no_truncate BEFORE TRUNCATE ON reference_tier
    FOR EACH STATEMENT EXECUTE FUNCTION cb_reject_mutation();
ALTER TABLE reference_tier ENABLE ROW LEVEL SECURITY;
ALTER TABLE reference_tier FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON reference_tier TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY reference_select ON reference_tier FOR SELECT TO codeboard_reference USING (true);
GRANT SELECT, INSERT ON reference_tier TO codeboard_operator;
GRANT SELECT ON reference_tier TO codeboard_reference;

-- The reference organization, or NULL. SECURITY DEFINER so policies can
-- use it without granting the table to every role.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_org() RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT org_id FROM public.reference_tier LIMIT 1
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reference_org() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_org() TO codeboard_app, codeboard_reference, codeboard_graph, codeboard_operator;

-- Marking: a root scope whose organization has no members, no group
-- mappings and no memories, so marking can never publish a tenant's data.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_tier_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.scopes s WHERE s.id = NEW.org_id AND s.parent_id IS NULL) THEN
        RAISE EXCEPTION 'the reference tier must be an organization' USING ERRCODE = 'check_violation';
    END IF;
    IF EXISTS (SELECT 1 FROM public.scope_members m JOIN public.scopes s ON s.id = m.scope_id WHERE s.org_id = NEW.org_id)
       OR EXISTS (SELECT 1 FROM public.idp_group_mappings g WHERE g.org_id = NEW.org_id)
       OR EXISTS (SELECT 1 FROM public.memories m WHERE m.org_id = NEW.org_id)
       OR EXISTS (SELECT 1 FROM public.code_repos r WHERE r.org_id = NEW.org_id) THEN
        RAISE EXCEPTION 'the reference tier organization must have no members, group mappings, memories or repositories'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reference_tier_check() FROM PUBLIC;
CREATE TRIGGER reference_tier_check BEFORE INSERT ON reference_tier
    FOR EACH ROW EXECUTE FUNCTION cb_reference_tier_check();

-- Nobody becomes a member of a reference scope, directly or through an
-- identity provider group.
-- +goose StatementBegin
CREATE FUNCTION cb_reject_reference_membership() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.scopes s JOIN public.reference_tier t ON t.org_id = s.org_id WHERE s.id = NEW.scope_id) THEN
        RAISE EXCEPTION 'scopes of the reference tier have no members' USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reject_reference_membership() FROM PUBLIC;
CREATE TRIGGER scope_members_not_reference BEFORE INSERT OR UPDATE OF scope_id ON scope_members
    FOR EACH ROW EXECUTE FUNCTION cb_reject_reference_membership();
CREATE TRIGGER idp_group_mappings_not_reference BEFORE INSERT OR UPDATE OF scope_id ON idp_group_mappings
    FOR EACH ROW EXECUTE FUNCTION cb_reject_reference_membership();

-- A dependency version's graph is the repository "<ecosystem>:<name>"
-- (go:github.com/spf13/cobra) at ref = the version. Tenants' repository
-- names keep their pattern: the app's insert policy below still requires it.
ALTER TABLE code_repos DROP CONSTRAINT code_repos_name_check;
ALTER TABLE code_repos ADD CONSTRAINT code_repos_name_check CHECK (
    name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'
    OR (name ~ '^[a-z][a-z0-9]{0,15}:[!-~]+$' AND length(name) <= 530));
DROP POLICY app_insert ON code_repos;
CREATE POLICY app_insert ON code_repos FOR INSERT TO codeboard_app
    WITH CHECK (created_by = cb_principal()
                AND name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));

-- Reads: every authenticated principal sees the reference tier's graphs and
-- their source. An unset principal sees nothing. The uncorrelated subquery
-- runs once per statement: a SECURITY DEFINER call is never inlined, and
-- pgGraph's traversals check these policies on every row they touch.
-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['code_repos', 'code_graphs', 'code_graph_commits', 'code_nodes', 'code_edges',
                             'code_blobs', 'code_external_refs', 'code_node_embeddings', 'code_graph_layouts'] LOOP
        EXECUTE format('CREATE POLICY app_select_reference ON %I FOR SELECT TO codeboard_app
            USING (org_id = (SELECT cb_reference_org() WHERE cb_principal() IS NOT NULL))', t);
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- Writes: the reference role, inside the reference organization only.
-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['code_repos', 'code_graphs', 'code_graph_commits', 'code_nodes', 'code_edges',
                             'code_blobs', 'code_external_refs'] LOOP
        EXECUTE format('CREATE POLICY reference_own ON %I TO codeboard_reference
            USING (org_id = (SELECT cb_reference_org())) WITH CHECK (org_id = (SELECT cb_reference_org()))', t);
    END LOOP;
END;
$$;
-- +goose StatementEnd
GRANT SELECT (id, org_id, parent_id, depth, path) ON scopes TO codeboard_reference;
CREATE POLICY reference_select ON scopes FOR SELECT TO codeboard_reference USING (org_id = (SELECT cb_reference_org()));
GRANT SELECT, INSERT ON code_repos, code_graph_commits TO codeboard_reference;
GRANT SELECT, INSERT ON code_graphs TO codeboard_reference;
GRANT UPDATE (head_commit, extractor, state_version, analytics_due, updated_at) ON code_graphs TO codeboard_reference;
GRANT SELECT, INSERT, DELETE ON code_nodes, code_edges, code_blobs TO codeboard_reference;
GRANT UPDATE (kind, name, qualified_name, file_path, language, start_line, end_line, signature, summary, attrs, updated_at)
    ON code_nodes TO codeboard_reference;
GRANT UPDATE (provenance, confidence, origin_path, line) ON code_edges TO codeboard_reference;
GRANT INSERT (org_id, scope_id, graph_id, src, kind, ecosystem, package, version, target_key, origin_path, line)
    ON code_external_refs TO codeboard_reference;
GRANT DELETE ON code_external_refs TO codeboard_reference;

-- Resolution: the reference role reads which dependency versions tenants'
-- code uses (the dependency and target, never the using node, its graph or
-- file) and points each use at a node of the reference tier.
GRANT SELECT (id, org_id, ecosystem, package, version, target_key, resolved_node, resolved_provenance, resolved_at)
    ON code_external_refs TO codeboard_reference;
GRANT UPDATE (resolved_node, resolved_provenance, resolved_at) ON code_external_refs TO codeboard_reference;
CREATE POLICY reference_resolve_select ON code_external_refs FOR SELECT TO codeboard_reference USING (true);
CREATE POLICY reference_resolve_update ON code_external_refs FOR UPDATE TO codeboard_reference USING (true) WITH CHECK (true);

-- A resolution points into the reference tier, never at a tenant's node.
-- (Private dependencies resolve within their organization; that path is
-- not built.)
-- +goose StatementBegin
CREATE FUNCTION cb_code_external_refs_resolved_public() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    -- Deleting a resolved node sets resolved_node NULL (ON DELETE SET
    -- NULL): the use is unresolved again.
    IF NEW.resolved_node IS NULL THEN
        NEW.resolved_provenance := NULL;
        NEW.resolved_at := NULL;
        RETURN NEW;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM public.code_nodes n JOIN public.reference_tier t ON t.org_id = n.org_id
        WHERE n.id = NEW.resolved_node) THEN
        RAISE EXCEPTION 'external references resolve to nodes of the reference tier'
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    IF NEW.resolved_provenance IS NULL THEN
        RAISE EXCEPTION 'a resolved external reference needs a provenance' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_code_external_refs_resolved_public() FROM PUBLIC;
CREATE TRIGGER code_external_refs_resolved_public BEFORE INSERT OR UPDATE OF resolved_node, resolved_provenance
    ON code_external_refs FOR EACH ROW EXECUTE FUNCTION cb_code_external_refs_resolved_public();

-- The runtime check (internal/postgres/schema.go) reads goose's versions.
GRANT SELECT (version_id, is_applied) ON goose_db_version TO codeboard_reference;
