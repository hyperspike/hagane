-- The code graph database's schema, as of 2026-12-30: scopes, principals
-- and organizations, row-level security on every tenant-owned table, code
-- graphs and their projections for pgGraph, embeddings, the reference tier,
-- source text and grep, agents, signals and todos.
-- See docs/decisions/rls.md and docs/decisions/trust-rules.md.
--
-- This migration and 00002 replace the 72 that built the schema
-- (00001-00072), which were squashed before Hagane was published. This one
-- was generated with pg_dump from a database those migrations built, and
-- checked against it. The old migrations, and the comments that explained
-- them, are in the git history at the tag migrations-before-squash; comments
-- in the code that cite a migration by a number mean those.
--
-- Group roles (NOLOGIN). Deployments create login roles that are members:
--   codeboard_app          serve: subject to RLS, never owns tables
--   codeboard_worker       embedding worker: reads only what it embeds
--   codeboard_operator     migrations and the operator CLI (table owner)
--   codeboard_mirror       the export worker
--   codeboard_graph        graph analytics and graph.maintenance()
--   codeboard_reference    the reference tier's writer
--   codeboard_graph_reader owns the graph reader functions (BYPASSRLS)
-- Roles are cluster-wide, so creation tolerates concurrent migrations of
-- other databases in the same cluster (tests do that).

-- +goose Up
-- +goose StatementBegin
DO $$
DECLARE r text;
BEGIN
    FOREACH r IN ARRAY ARRAY['codeboard_app', 'codeboard_worker', 'codeboard_operator', 'codeboard_mirror',
                             'codeboard_graph', 'codeboard_reference'] LOOP
        BEGIN
            EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE', r);
        EXCEPTION WHEN duplicate_object OR unique_violation THEN
            NULL;
        END;
    END LOOP;
    -- The migrating role owns the tables and acts as operator. A superuser
    -- bypasses RLS anyway; a non-superuser owner needs this membership.
    BEGIN
        EXECUTE format('GRANT codeboard_operator TO %I', current_user);
    EXCEPTION WHEN insufficient_privilege OR invalid_grant_operation OR duplicate_object THEN
        RAISE NOTICE 'could not grant codeboard_operator to %; grant it manually', current_user;
    END;
END;
$$;

-- The graph reader functions bypass RLS, so their owner is BYPASSRLS and
-- nothing else; only a superuser can create it. When an administrator
-- created it, it must have exactly these attributes.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'codeboard_graph_reader') THEN
        BEGIN
            CREATE ROLE codeboard_graph_reader NOLOGIN NOSUPERUSER BYPASSRLS NOCREATEDB NOCREATEROLE;
        EXCEPTION
            WHEN duplicate_object OR unique_violation THEN NULL;
            WHEN insufficient_privilege THEN
                RAISE EXCEPTION 'creating codeboard_graph_reader (NOLOGIN BYPASSRLS) needs a superuser'
                    USING HINT = 'Have a superuser run: CREATE ROLE codeboard_graph_reader NOLOGIN BYPASSRLS; GRANT codeboard_graph_reader TO '
                                 || quote_ident(current_user) || '; then migrate again (docs/operations/deploy.md).';
        END;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'codeboard_graph_reader'
               AND (rolcanlogin OR rolsuper OR NOT rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) THEN
        RAISE EXCEPTION 'codeboard_graph_reader must be NOLOGIN NOSUPERUSER BYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION';
    END IF;
END;
$$;

SET LOCAL standard_conforming_strings = on;
SET LOCAL check_function_bodies = false;
SET LOCAL xmloption = content;
SET LOCAL client_min_messages = warning;
SET LOCAL row_security = off;

CREATE EXTENSION IF NOT EXISTS graph WITH SCHEMA public;

CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;

CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;

CREATE FUNCTION public.cb_admin_orgs() RETURNS uuid[]
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT public.cb_uuid_set('app.admin_orgs') $$;

CREATE FUNCTION public.cb_admin_repos() RETURNS uuid[]
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT public.cb_uuid_set('app.admin_repos') $$;

CREATE FUNCTION public.cb_blob_text(content bytea) RETURNS text
    LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'pg_temp'
    AS $$
    SELECT convert_from(content, 'UTF8')
$$;

CREATE FUNCTION public.cb_can_admin(repo uuid) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT repo = ANY (public.cb_admin_repos()) $$;

CREATE FUNCTION public.cb_can_read(repo uuid) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT repo = ANY (public.cb_read_repos()) $$;

CREATE FUNCTION public.cb_can_write(repo uuid) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT repo = ANY (public.cb_write_repos()) $$;

CREATE FUNCTION public.cb_code_edge_vias_check() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_edges e WHERE e.id = NEW.edge_id AND e.graph_id = NEW.graph_id
                   AND e.origin_path = '.codeboard/through') THEN
        RAISE EXCEPTION 'vias describe through edges of graph %', NEW.graph_id USING ERRCODE = 'foreign_key_violation';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM public.code_nodes n JOIN public.reference_tier t ON t.org_id = n.org_id
                   WHERE n.id = NEW.via_node) THEN
        RAISE EXCEPTION 'a via is a node of the reference tier' USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION public.cb_code_edges_same_graph() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE
    expected integer := CASE WHEN NEW.src = NEW.dst THEN 1 ELSE 2 END;
BEGIN
    IF (SELECT count(*) FROM public.code_nodes n
        WHERE n.id IN (NEW.src, NEW.dst) AND n.graph_id = NEW.graph_id) <> expected THEN
        RAISE EXCEPTION 'code edge endpoints must belong to graph %', NEW.graph_id
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION public.cb_code_external_refs_resolved_public() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
    IF NEW.resolved_node IS NULL THEN
        NEW.resolved_provenance := NULL;
        NEW.resolved_at := NULL;
        IF TG_OP = 'UPDATE' AND OLD.resolved_node IS NOT NULL THEN
            NEW.resolve_attempted_at := NULL;
        END IF;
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

CREATE FUNCTION public.cb_code_external_refs_same_graph() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_nodes n WHERE n.id = NEW.src AND n.graph_id = NEW.graph_id) THEN
        RAISE EXCEPTION 'external reference source must belong to graph %', NEW.graph_id
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    IF NEW.bound_node IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM public.code_nodes n WHERE n.id = NEW.bound_node AND n.graph_id = NEW.graph_id) THEN
        RAISE EXCEPTION 'a bound function must belong to graph %', NEW.graph_id
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION public.cb_code_graph_changes_guard() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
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

CREATE FUNCTION public.cb_code_graph_commits_guard() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('cb.purge_repo', true) = OLD.repo_id::text THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'table % is append-only (% rejected)', TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;

CREATE FUNCTION public.cb_code_node_embeddings_cascade() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
    DELETE FROM public.code_node_embeddings WHERE node_id = OLD.id;
    RETURN OLD;
END
$$;

CREATE FUNCTION public.cb_code_node_embeddings_node() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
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

CREATE FUNCTION public.cb_code_partition_check() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
    IF (NEW.org_id IS NOT DISTINCT FROM public.cb_reference_org()) IS DISTINCT FROM NEW.reference THEN
        RAISE EXCEPTION '%: reference = % for organization %', TG_TABLE_NAME, NEW.reference, NEW.org_id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;

CREATE FUNCTION public.cb_code_text_add(repo uuid, ref_ text, paths text[], contents text[]) RETURNS integer
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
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

CREATE FUNCTION public.cb_code_text_begin(repo uuid, ref_ text, commit_ text) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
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

CREATE FUNCTION public.cb_code_text_drop(repo uuid, ref_ text) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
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

CREATE FUNCTION public.cb_code_text_refs(repos uuid[], refs text[]) RETURNS TABLE(repo_id uuid, ref text, commit text)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT r.repo_id, r.ref, r.commit
    FROM unnest(repos, refs) AS t(repo, ref)
    JOIN public.code_text_refs r ON r.repo_id = t.repo AND r.ref = t.ref
    WHERE t.repo = ANY (public.cb_read_repos())
$$;

CREATE FUNCTION public.cb_code_text_search(repos uuid[], refs text[], pattern text, is_regex boolean, case_sensitive boolean, path_prefix text, max_files integer) RETURNS TABLE(ord integer, repo_id uuid, ref text, commit text, file_path text, content text)
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $_$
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
$_$;

CREATE FUNCTION public.cb_dependency_licences(ecosystems text[], packages text[], versions text[]) RETURNS TABLE(ecosystem text, package text, version text, licence text)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT f.ecosystem, f.package, f.version, f.licence
    FROM unnest(ecosystems, packages, versions) AS w(ecosystem, package, version)
    JOIN public.reference_fetches f ON f.ecosystem = w.ecosystem AND f.package = w.package AND f.version = w.version
    WHERE f.status = 'ok' AND f.licence IS NOT NULL
$$;

CREATE FUNCTION public.cb_drop_code_graph_layout(graph uuid) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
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

CREATE FUNCTION public.cb_drop_code_graph_report(graph uuid) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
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

CREATE FUNCTION public.cb_embedding_models_before_update() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF NEW.name <> OLD.name OR NEW.dimensions <> OLD.dimensions THEN
        RAISE EXCEPTION 'embedding model name and dimensions cannot change; register a new model'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION public.cb_gc_code_blobs(grace interval, max_rows integer) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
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

CREATE FUNCTION public.cb_graph_readable(graph uuid) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT public.cb_principal() IS NOT NULL AND EXISTS (
        SELECT 1 FROM public.code_graphs g
        WHERE g.id = graph
          AND (g.repo_id = ANY (public.cb_read_repos()) OR g.org_id = public.cb_reference_org()))
$$;

ALTER FUNCTION public.cb_graph_readable(graph uuid) OWNER TO codeboard_graph_reader;

CREATE FUNCTION public.cb_graph_shortest_path(graph uuid, src uuid, dst uuid, max_depth integer, edge_types text[]) RETURNS TABLE(node_id uuid, edge_label text, step integer)
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    SET "graph.tenant_setting" TO 'app.graph_tenant'
    SET "graph.enforce_tenant_scope" TO 'on'
    SET "graph.enabled" TO 'on'
    SET "graph.query_freshness" TO 'off'
    SET "graph.query_memory_mb" TO '256'
    AS $$
DECLARE nodes oid;
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
    -- The graph holding this graph's tier, and its partition of code_nodes
    -- (00055, 00056). A backend has one graph loaded: selecting the other
    -- reloads it, so dependency reads use connections of their own
    -- (codegraph.Service.DependencyPool).
    IF EXISTS (SELECT 1 FROM public.code_graphs g WHERE g.id = graph AND g.org_id IS NOT DISTINCT FROM public.cb_reference_org()) THEN
        PERFORM graph.select_graph('reference');
        nodes := 'public.code_nodes_reference'::regclass::oid;
    ELSE
        PERFORM graph.select_graph('default');
        nodes := 'public.code_nodes_tenant'::regclass::oid;
    END IF;
    -- The last built projection, unless the transaction asks for pending
    -- changes to be applied first (codeboard.graph_freshness).
    IF current_setting('codeboard.graph_freshness', true) = 'apply_pending_sync' THEN
        PERFORM set_config('graph.query_freshness', 'apply_pending_sync', true);
    END IF;
    IF edge_types IS NULL THEN
        BEGIN
            RETURN QUERY
                WITH p AS (
                    SELECT sp.node_id::uuid AS node_id, coalesce(sp.edge_label, '') AS edge_label, sp.step::integer AS step
                    FROM graph.shortest_path(nodes, src::text, nodes, dst::text,
                                             max_depth, false) sp)
                SELECT p.node_id, p.edge_label, p.step FROM p
                WHERE NOT EXISTS (SELECT 1 FROM p q LEFT JOIN public.code_nodes n ON n.id = q.node_id AND n.graph_id = graph
                                  WHERE n.id IS NULL)
                ORDER BY p.step;
        EXCEPTION WHEN no_data_found THEN
            -- A node added since the projection was built (cb_graph_stale says so):
            -- it reaches nothing yet.
            RETURN;
        END;
    ELSE
        BEGIN
            RETURN QUERY
                WITH p AS (
                    SELECT sp.node_id::uuid AS node_id, coalesce(sp.edge_label, '') AS edge_label, sp.step::integer AS step
                    FROM graph.shortest_path(nodes, src::text, nodes, dst::text,
                                             max_depth, false, edge_types) sp)
                SELECT p.node_id, p.edge_label, p.step FROM p
                WHERE NOT EXISTS (SELECT 1 FROM p q LEFT JOIN public.code_nodes n ON n.id = q.node_id AND n.graph_id = graph
                                  WHERE n.id IS NULL)
                ORDER BY p.step;
        EXCEPTION WHEN no_data_found THEN
            -- A node added since the projection was built (cb_graph_stale says so):
            -- it reaches nothing yet.
            RETURN;
        END;
    END IF;
END
$$;

ALTER FUNCTION public.cb_graph_shortest_path(graph uuid, src uuid, dst uuid, max_depth integer, edge_types text[]) OWNER TO codeboard_graph_reader;

CREATE FUNCTION public.cb_graph_stale(graph uuid) RETURNS boolean
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE watermark bigint; tier boolean;
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF current_setting('codeboard.graph_freshness', true) = 'apply_pending_sync' THEN
        RETURN false;
    END IF;
    SELECT g.org_id IS NOT DISTINCT FROM public.cb_reference_org() INTO tier FROM public.code_graphs g WHERE g.id = graph;
    SELECT p.sync_watermark INTO watermark FROM public.code_graph_projections p
    WHERE p.graph_name = CASE WHEN tier THEN 'reference' ELSE 'default' END;
    RETURN EXISTS (
        SELECT 1 FROM graph._sync_log l
        WHERE l.id > coalesce(watermark, 0)
          AND (l.table_name IN ('public.code_edges_tenant', 'public.code_edges_reference') OR l.op <> 'U')
          AND coalesce(l.new_row->>'graph_id', l.old_row->>'graph_id') = graph::text);
END
$$;

ALTER FUNCTION public.cb_graph_stale(graph uuid) OWNER TO codeboard_graph_reader;

CREATE FUNCTION public.cb_graph_traverse(graph uuid, seed uuid, max_depth integer, edge_types text[], direction text, max_rows integer) RETURNS TABLE(node_id uuid, depth integer, capped boolean)
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    SET "graph.tenant_setting" TO 'app.graph_tenant'
    SET "graph.enforce_tenant_scope" TO 'on'
    SET "graph.enabled" TO 'on'
    SET "graph.query_freshness" TO 'off'
    AS $$
DECLARE nodes oid;
BEGIN
    IF NOT public.cb_graph_readable(graph) THEN
        RAISE EXCEPTION 'code graph not found' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM set_config('app.graph_tenant', graph::text, true);
    -- The graph holding this graph's tier, and its partition of code_nodes
    -- (00055, 00056). A backend has one graph loaded: selecting the other
    -- reloads it, so dependency reads use connections of their own
    -- (codegraph.Service.DependencyPool).
    IF EXISTS (SELECT 1 FROM public.code_graphs g WHERE g.id = graph AND g.org_id IS NOT DISTINCT FROM public.cb_reference_org()) THEN
        PERFORM graph.select_graph('reference');
        nodes := 'public.code_nodes_reference'::regclass::oid;
    ELSE
        PERFORM graph.select_graph('default');
        nodes := 'public.code_nodes_tenant'::regclass::oid;
    END IF;
    -- The last built projection, unless the transaction asks for pending
    -- changes to be applied first (codeboard.graph_freshness).
    IF current_setting('codeboard.graph_freshness', true) = 'apply_pending_sync' THEN
        PERFORM set_config('graph.query_freshness', 'apply_pending_sync', true);
    END IF;
    BEGIN
        RETURN QUERY
            SELECT t.node_id::uuid, t.depth, t.capped
            FROM graph.traverse(nodes, seed::text, max_depth, edge_types, direction,
                                NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text,
                                true, false, max_rows, 0::integer, 100000::integer, 100000::integer) t
            JOIN public.code_nodes n ON n.id = t.node_id::uuid AND n.graph_id = graph
            ORDER BY t.depth;
    EXCEPTION WHEN no_data_found THEN
        -- A node added since the projection was built (cb_graph_stale says so):
        -- it reaches nothing yet.
        RETURN;
    END;
END
$$;

ALTER FUNCTION public.cb_graph_traverse(graph uuid, seed uuid, max_depth integer, edge_types text[], direction text, max_rows integer) OWNER TO codeboard_graph_reader;

CREATE FUNCTION public.cb_grep_graph_source(g uuid, pattern text, is_regex boolean, case_sensitive boolean, path_prefix text, max_files integer) RETURNS TABLE(file_path text, content text)
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $_$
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
$_$;

CREATE FUNCTION public.cb_guard_graph_schema_ddl() RETURNS event_trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'pg_temp'
    AS $$
DECLARE r record;
BEGIN
    IF (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user) THEN
        RETURN;
    END IF;
    FOR r IN SELECT * FROM pg_catalog.pg_event_trigger_ddl_commands() LOOP
        IF r.schema_name = 'graph' THEN
            RAISE EXCEPTION '% in schema graph is reserved for the pgGraph extension (attempted by %)',
                r.command_tag, current_user USING ERRCODE = 'insufficient_privilege';
        END IF;
    END LOOP;
END;
$$;

CREATE FUNCTION public.cb_is_operator() RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ SELECT pg_has_role(current_user, 'codeboard_operator', 'USAGE') $$;

CREATE FUNCTION public.cb_planning_repos() RETURNS uuid[]
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT public.cb_uuid_set('app.planning_repos') || public.cb_write_repos() $$;

CREATE FUNCTION public.cb_principal() RETURNS uuid
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ SELECT NULLIF(NULLIF(current_setting('app.principal_id', true), '')::uuid,
                 '00000000-0000-0000-0000-000000000000'::uuid) $$;

CREATE FUNCTION public.cb_prune_code_graph_changes(max_rows integer) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE n bigint;
BEGIN
    DELETE FROM public.code_graph_changes ch
    WHERE (ch.commit_id, ch.seq) IN (
        SELECT x.commit_id, x.seq FROM public.code_graph_changes x
        JOIN public.code_graph_commits c ON c.id = x.commit_id
        CROSS JOIN public.code_change_log_settings s
        WHERE c.ingested_at < now() - make_interval(days => s.retention_days)
        LIMIT greatest(max_rows, 0));
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;

CREATE FUNCTION public.cb_purge_org(oid uuid) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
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

CREATE FUNCTION public.cb_purge_repo(rid uuid) RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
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

CREATE FUNCTION public.cb_read_orgs() RETURNS uuid[]
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT public.cb_uuid_set('app.read_orgs') || public.cb_admin_orgs() $$;

CREATE FUNCTION public.cb_read_projects() RETURNS uuid[]
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT public.cb_uuid_set('app.read_projects') $$;

CREATE FUNCTION public.cb_read_repos() RETURNS uuid[]
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT public.cb_uuid_set('app.read_repos') || public.cb_write_repos() $$;

CREATE FUNCTION public.cb_reference_bom_fill() RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $_$
DECLARE n bigint;
BEGIN
    WITH imports AS (
        SELECT d.graph_id, s.key AS manifest, d.attrs->>'name' AS bom, d.attrs->'declared'->>s.key AS bom_version,
               CASE WHEN strpos(s.key, '/') = 0 THEN '' ELSE regexp_replace(s.key, '/[^/]*$', '') END AS dir
        FROM public.code_nodes d, jsonb_each_text(CASE WHEN jsonb_typeof(d.attrs->'scope') = 'object'
                                                      THEN d.attrs->'scope' ELSE '{}'::jsonb END) s
        WHERE d.kind = 'dependency' AND d.attrs->>'ecosystem' = 'maven' AND s.value IN ('import', 'parent')
          AND coalesce(d.attrs->'declared'->>s.key, '') <> ''
          AND d.graph_id IN (SELECT x.graph_id FROM public.code_external_refs x WHERE x.ecosystem = 'maven' AND x.version = '')),
    pick AS (
        SELECT DISTINCT ON (x.id) x.id, e.version
        FROM public.code_external_refs x
        JOIN imports i ON i.graph_id = x.graph_id AND (i.dir = '' OR starts_with(x.origin_path, i.dir || '/'))
        JOIN public.reference_maven_boms e ON e.bom = i.bom AND e.bom_version = i.bom_version AND e.artifact = x.package
        WHERE x.ecosystem = 'maven' AND x.version = ''
        ORDER BY x.id, length(i.dir) DESC, i.manifest, i.bom)
    UPDATE public.code_external_refs x SET version = p.version FROM pick p WHERE x.id = p.id;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$_$;

CREATE FUNCTION public.cb_reference_fetching() RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT EXISTS (SELECT 1 FROM public.code_repos WHERE fetch_dependencies)
$$;

CREATE FUNCTION public.cb_reference_mark(eco text, pkg text, ver text, attempted boolean) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE n bigint;
BEGIN
    IF attempted THEN
        UPDATE public.code_external_refs SET resolve_attempted_at = now()
        WHERE ecosystem = eco AND package = pkg AND version = ver AND resolved_node IS NULL AND resolve_attempted_at IS NULL;
    ELSE
        UPDATE public.code_external_refs SET resolve_attempted_at = NULL
        WHERE ecosystem = eco AND package = pkg AND version = ver AND resolved_node IS NULL AND resolve_attempted_at IS NOT NULL;
    END IF;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;

CREATE FUNCTION public.cb_reference_missed(eco text) RETURNS TABLE(package text, version text)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT DISTINCT x.package, x.version FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NOT NULL
    ORDER BY 1, 2
$$;

CREATE FUNCTION public.cb_reference_missed_targets(eco text, pkg text, ver text) RETURNS SETOF text
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT DISTINCT x.target_key FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.resolved_node IS NULL
    ORDER BY 1
$$;

CREATE FUNCTION public.cb_reference_needed(eco text, pkg text, ver text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT EXISTS (
            SELECT 1 FROM public.code_external_refs x
            WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver
              AND x.org_id IS DISTINCT FROM public.cb_reference_org())
        OR EXISTS (
            SELECT 1 FROM public.code_nodes n
            WHERE n.kind = 'dependency' AND n.name = pkg AND n.attrs->>'ecosystem' = eco
              AND n.org_id IS DISTINCT FROM public.cb_reference_org()
              AND (ver IN (SELECT d.value FROM jsonb_each_text(CASE WHEN jsonb_typeof(n.attrs->'declared') = 'object'
                                                              THEN n.attrs->'declared' ELSE '{}'::jsonb END) d)
                   OR (jsonb_typeof(n.attrs->'locked') = 'array' AND n.attrs->'locked' ? ver)))
        OR EXISTS (
            SELECT 1 FROM public.reference_requests q
            WHERE q.ecosystem = eco AND q.package = pkg AND q.version = ver)
$$;

CREATE FUNCTION public.cb_reference_org() RETURNS uuid
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT org_id FROM public.reference_tier LIMIT 1
$$;

CREATE FUNCTION public.cb_reference_prune(idle interval, lim integer) RETURNS TABLE(ecosystem text, package text, version text)
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE
    tier uuid := public.cb_reference_org();
    g record;
    eco text;
    pkg text;
    reached uuid[];
BEGIN
    IF tier IS NULL OR idle IS NULL OR idle < interval '0' OR coalesce(lim, 0) <= 0 THEN
        RETURN;
    END IF;
    reached := public.cb_reference_reached();

    FOR g IN
        SELECT bg.id, bg.repo_id, br.name, bg.ref
        FROM public.code_graphs bg JOIN public.code_repos br ON br.id = bg.repo_id
        WHERE br.org_id = tier AND bg.updated_at < now() - idle
          AND NOT bg.id = ANY (reached)
        ORDER BY bg.updated_at
        FOR UPDATE OF bg SKIP LOCKED
    LOOP
        eco := split_part(g.name, ':', 1);
        pkg := substr(g.name, length(eco) + 2);
        CONTINUE WHEN pkg = '';
        CONTINUE WHEN public.cb_reference_needed(eco, pkg, g.ref);

        PERFORM set_config('cb.purge_repo', g.repo_id::text, true);
        DELETE FROM public.jobs j WHERE j.kind = 'embed_code' AND (j.payload->>'graph_id')::uuid = g.id;
        DELETE FROM public.code_graph_changes c WHERE c.graph_id = g.id;
        DELETE FROM public.code_graph_commits c WHERE c.graph_id = g.id;
        DELETE FROM public.code_graphs x WHERE x.id = g.id;
        DELETE FROM public.reference_fetches f WHERE f.ecosystem = eco AND f.package = pkg AND f.version = g.ref;
        IF NOT EXISTS (SELECT 1 FROM public.code_graphs x WHERE x.repo_id = g.repo_id) THEN
            DELETE FROM public.code_blobs b WHERE b.repo_id = g.repo_id;
            BEGIN
                DELETE FROM public.code_repos r WHERE r.id = g.repo_id;
            EXCEPTION WHEN foreign_key_violation THEN
                NULL; -- something else still names the repo: it stays, empty
            END;
        END IF;
        PERFORM set_config('cb.purge_repo', '', true);

        ecosystem := eco;
        package := pkg;
        version := g.ref;
        RETURN NEXT;
        lim := lim - 1;
        EXIT WHEN lim <= 0;
    END LOOP;
END;
$$;

CREATE FUNCTION public.cb_reference_reached() RETURNS uuid[]
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    WITH RECURSIVE r(graph_id) AS (
        SELECT DISTINCT rn.graph_id
        FROM public.code_external_refs x JOIN public.code_nodes rn ON rn.id = x.resolved_node
        WHERE x.org_id IS DISTINCT FROM public.cb_reference_org() AND rn.org_id = public.cb_reference_org()
        UNION
        SELECT rn.graph_id
        FROM r
        JOIN public.code_external_refs y ON y.graph_id = r.graph_id
        JOIN public.code_nodes rn ON rn.id = y.resolved_node
        WHERE rn.org_id = public.cb_reference_org()
    )
    SELECT coalesce(array_agg(r.graph_id), '{}') FROM r
$$;

CREATE FUNCTION public.cb_reference_repoint(graph_id uuid, eco text, pkg text, ver text, targets text[], nodes uuid[]) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE n bigint; to_pkg text; to_ver text;
BEGIN
    SELECT substr(r.name, length(eco) + 2), g.ref INTO to_pkg, to_ver
    FROM public.code_graphs g JOIN public.code_repos r ON r.id = g.repo_id
    JOIN public.reference_tier t ON t.org_id = g.org_id
    WHERE g.id = graph_id AND starts_with(r.name, eco || ':');
    IF to_pkg IS NULL THEN
        RAISE EXCEPTION 'uses move to graphs of the reference tier' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF cardinality(targets) <> cardinality(nodes) THEN
        RAISE EXCEPTION 'targets and nodes differ in length' USING ERRCODE = 'invalid_parameter_value';
    END IF;
    WITH m AS (
        SELECT u.target, u.node FROM unnest(targets, nodes) AS u(target, node)
        JOIN public.code_nodes nd ON nd.id = u.node AND nd.graph_id = cb_reference_repoint.graph_id),
    moved AS (
        UPDATE public.code_external_refs x
        SET package = to_pkg, version = to_ver, resolved_node = m.node, resolved_provenance = 'inferred',
            resolved_at = now(), resolve_attempted_at = NULL
        FROM m
        WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.target_key = m.target
          AND x.resolved_node IS NULL
          AND EXISTS (SELECT 1 FROM public.code_external_refs s
                      WHERE s.graph_id = x.graph_id AND s.ecosystem = eco AND s.package = to_pkg AND s.version = to_ver)
          AND NOT EXISTS (SELECT 1 FROM public.code_external_refs d
                          WHERE d.graph_id = x.graph_id AND d.src = x.src AND d.kind = x.kind AND d.ecosystem = eco
                            AND d.package = to_pkg AND d.target_key = x.target_key
                            AND d.bound_node IS NOT DISTINCT FROM x.bound_node)
        RETURNING x.graph_id),
    due AS (
        UPDATE public.code_graphs g SET analytics_due = true
        FROM (SELECT DISTINCT r.graph_id FROM moved r) d
        WHERE g.id = d.graph_id
        RETURNING g.id)
    SELECT count(*) INTO n FROM moved;
    RETURN n;
END;
$$;

CREATE FUNCTION public.cb_reference_resolvable(eco text) RETURNS TABLE(package text, version text, uses bigint)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT x.package, x.version, count(*)
    FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
      AND x.org_id IS DISTINCT FROM public.cb_reference_org()
      AND EXISTS (SELECT 1 FROM public.code_repos br
                  JOIN public.code_graphs bg ON bg.repo_id = br.id AND bg.ref = x.version AND bg.head_commit IS NOT NULL
                  WHERE br.org_id = public.cb_reference_org() AND br.name = eco || ':' || x.package)
    GROUP BY x.package, x.version
    ORDER BY x.package, x.version
$$;

CREATE FUNCTION public.cb_reference_resolvable_go() RETURNS TABLE(package text, version text, dirs text[], uses bigint)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT x.package, x.version,
           array_agg(DISTINCT split_part(x.target_key, '::', 1) ORDER BY split_part(x.target_key, '::', 1)),
           count(*)
    FROM public.code_external_refs x
    WHERE x.ecosystem = 'go' AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
      AND x.org_id IS DISTINCT FROM public.cb_reference_org()
      AND EXISTS (SELECT 1 FROM public.code_repos br
                  JOIN public.code_graphs bg ON bg.repo_id = br.id AND bg.ref = x.version AND bg.head_commit IS NOT NULL
                  WHERE br.org_id = public.cb_reference_org() AND br.name = 'go:' || x.package)
    GROUP BY x.package, x.version
    ORDER BY x.package, x.version
$$;

CREATE FUNCTION public.cb_reference_resolve(graph_id uuid, eco text, pkg text, ver text) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE n bigint;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_graphs g JOIN public.reference_tier t ON t.org_id = g.org_id
                   WHERE g.id = graph_id) THEN
        RAISE EXCEPTION 'uses resolve to graphs of the reference tier' USING ERRCODE = 'insufficient_privilege';
    END IF;
    WITH resolved AS (
        UPDATE public.code_external_refs x
        SET resolved_node = nd.id, resolved_provenance = 'extracted', resolved_at = now()
        FROM public.code_nodes nd
        WHERE nd.graph_id = cb_reference_resolve.graph_id AND nd.key = split_part(x.target_key, '#', 1)
          AND x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.resolved_node IS NULL
        RETURNING x.graph_id, x.kind, x.bound_node, x.resolved_node),
    due AS (
        UPDATE public.code_graphs g SET analytics_due = true
        FROM (SELECT DISTINCT r.graph_id FROM resolved r WHERE public.cb_resolved_changes_through(r.graph_id, r.kind, r.bound_node, r.resolved_node)) d
        WHERE g.id = d.graph_id AND NOT g.analytics_due
        RETURNING g.id)
    SELECT count(*) INTO n FROM resolved;
    RETURN n;
END;
$$;

CREATE FUNCTION public.cb_reference_resolve_map(graph_id uuid, eco text, pkg text, ver text, targets text[], nodes uuid[]) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE n bigint;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_graphs g JOIN public.reference_tier t ON t.org_id = g.org_id
                   WHERE g.id = graph_id) THEN
        RAISE EXCEPTION 'uses resolve to graphs of the reference tier' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF cardinality(targets) <> cardinality(nodes) THEN
        RAISE EXCEPTION 'targets and nodes differ in length' USING ERRCODE = 'invalid_parameter_value';
    END IF;
    WITH m AS (
        SELECT u.target, u.node FROM unnest(targets, nodes) AS u(target, node)
        JOIN public.code_nodes nd ON nd.id = u.node AND nd.graph_id = cb_reference_resolve_map.graph_id),
    resolved AS (
        UPDATE public.code_external_refs x
        SET resolved_node = m.node, resolved_provenance = 'extracted', resolved_at = now()
        FROM m
        WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.target_key = m.target
          AND x.resolved_node IS NULL
        RETURNING x.graph_id, x.kind, x.bound_node, x.resolved_node),
    due AS (
        UPDATE public.code_graphs g SET analytics_due = true
        FROM (SELECT DISTINCT r.graph_id FROM resolved r WHERE public.cb_resolved_changes_through(r.graph_id, r.kind, r.bound_node, r.resolved_node)) d
        WHERE g.id = d.graph_id AND NOT g.analytics_due
        RETURNING g.id)
    SELECT count(*) INTO n FROM resolved;
    RETURN n;
END;
$$;

CREATE FUNCTION public.cb_reference_siblings(eco text, pkg text, ver text) RETURNS TABLE(package text, version text)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT DISTINCT o.package, o.version FROM public.code_external_refs o
    WHERE o.ecosystem = eco AND o.version <> '' AND o.package <> pkg
      AND o.graph_id IN (SELECT x.graph_id FROM public.code_external_refs x
                         WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.resolved_node IS NULL)
    ORDER BY 1, 2
$$;

CREATE FUNCTION public.cb_reference_stale(extractor text, lim integer) RETURNS TABLE(repo text, ref text)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    WITH reached AS MATERIALIZED (SELECT public.cb_reference_reached() AS ids)
    SELECT r.name, g.ref
    FROM public.code_graphs g
    JOIN public.code_repos r ON r.id = g.repo_id
    CROSS JOIN reached
    WHERE g.org_id = public.cb_reference_org() AND g.head_commit IS NOT NULL
      AND g.extractor IS DISTINCT FROM cb_reference_stale.extractor
      AND position(':' in r.name) > 0
      -- Not while no repository fetches dependencies (migration 00047).
      AND public.cb_reference_fetching()
      AND (g.id = ANY (reached.ids)
           OR public.cb_reference_needed(split_part(r.name, ':', 1), substr(r.name, position(':' in r.name) + 1), g.ref))
    ORDER BY r.name, g.ref
    LIMIT greatest(coalesce(lim, 0), 0)
$$;

CREATE FUNCTION public.cb_reference_targets(eco text, pkg text, ver text) RETURNS SETOF text
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT DISTINCT x.target_key FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
    ORDER BY 1
$$;

CREATE FUNCTION public.cb_reference_tier_check() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.code_repos r WHERE r.org_id = NEW.org_id) THEN
        RAISE EXCEPTION 'the reference tier organization must have no repositories'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION public.cb_reference_touch(graph_id uuid) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE n bigint;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.code_graphs g JOIN public.reference_tier t ON t.org_id = g.org_id
                   WHERE g.id = graph_id) THEN
        RAISE EXCEPTION 'only graphs of the reference tier touch their users' USING ERRCODE = 'insufficient_privilege';
    END IF;
    UPDATE public.code_graphs g SET analytics_due = true
    WHERE NOT g.analytics_due AND g.id IN (
        SELECT DISTINCT x.graph_id FROM public.code_external_refs x
        JOIN public.code_nodes nd ON nd.id = x.resolved_node
        WHERE nd.graph_id = cb_reference_touch.graph_id);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;

CREATE FUNCTION public.cb_reference_wanted(eco text) RETURNS TABLE(package text, version text, uses bigint)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT x.package, x.version, count(*)
    FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
      AND x.org_id IS DISTINCT FROM public.cb_reference_org()
      AND x.graph_id IN (SELECT g.id FROM public.code_graphs g JOIN public.code_repos r ON r.id = g.repo_id
                         WHERE r.fetch_dependencies)
    GROUP BY x.package, x.version
    ORDER BY x.package, x.version
$$;

CREATE FUNCTION public.cb_reference_wanted_boms() RETURNS TABLE(bom text, version text)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT DISTINCT d.attrs->>'name', d.attrs->'declared'->>s.key
    FROM public.code_nodes d, jsonb_each_text(CASE WHEN jsonb_typeof(d.attrs->'scope') = 'object'
                                                  THEN d.attrs->'scope' ELSE '{}'::jsonb END) s
    WHERE d.kind = 'dependency' AND d.attrs->>'ecosystem' = 'maven' AND s.value IN ('import', 'parent')
      AND coalesce(d.attrs->'declared'->>s.key, '') <> '' AND length(d.attrs->'declared'->>s.key) <= 128
      AND length(d.attrs->>'name') <= 512
      AND (d.org_id = public.cb_reference_org()
           OR d.graph_id IN (SELECT g.id FROM public.code_graphs g JOIN public.code_repos r ON r.id = g.repo_id
                             WHERE r.fetch_dependencies))
    ORDER BY 1, 2
$$;

CREATE FUNCTION public.cb_reference_wanted_go() RETURNS TABLE(package text, version text, dirs text[], uses bigint)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT x.package, x.version,
           array_agg(DISTINCT split_part(x.target_key, '::', 1) ORDER BY split_part(x.target_key, '::', 1)),
           count(*)
    FROM public.code_external_refs x
    WHERE x.ecosystem = 'go' AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
      AND x.org_id IS DISTINCT FROM public.cb_reference_org()
      AND x.graph_id IN (SELECT g.id FROM public.code_graphs g JOIN public.code_repos r ON r.id = g.repo_id
                         WHERE r.fetch_dependencies)
    GROUP BY x.package, x.version
    ORDER BY x.package, x.version
$$;

CREATE FUNCTION public.cb_reference_wanted_go_via() RETURNS TABLE(package text, version text, dirs text[])
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    WITH RECURSIVE
    fetching AS (
        SELECT g.id FROM public.code_graphs g JOIN public.code_repos r ON r.id = g.repo_id
        WHERE r.fetch_dependencies
    ),
    sel AS (
        SELECT DISTINCT n.graph_id, n.name AS module, d.value AS version
        FROM public.code_nodes n
        CROSS JOIN LATERAL jsonb_each_text(CASE WHEN jsonb_typeof(n.attrs->'declared') = 'object'
                                                THEN n.attrs->'declared' ELSE '{}'::jsonb END) d
        WHERE n.kind = 'dependency' AND n.attrs->>'ecosystem' = 'go' AND d.value <> ''
          AND n.org_id IS DISTINCT FROM public.cb_reference_org()
          AND n.graph_id IN (SELECT id FROM fetching)
    ),
    reached(tenant, graph) AS (
        SELECT DISTINCT x.graph_id, rn.graph_id
        FROM public.code_external_refs x JOIN public.code_nodes rn ON rn.id = x.resolved_node
        WHERE x.ecosystem = 'go' AND x.org_id IS DISTINCT FROM public.cb_reference_org()
          AND x.graph_id IN (SELECT id FROM fetching)
        UNION
        SELECT r.tenant, bg.id
        FROM reached r
        JOIN public.code_external_refs y ON y.graph_id = r.graph AND y.ecosystem = 'go'
        JOIN sel s ON s.graph_id = r.tenant AND s.module = y.package
        JOIN public.code_repos br ON br.org_id = public.cb_reference_org() AND br.name = 'go:' || y.package
        JOIN public.code_graphs bg ON bg.repo_id = br.id AND bg.ref = s.version AND bg.head_commit IS NOT NULL
    ),
    wanted AS (
        SELECT DISTINCT y.package, s.version, split_part(y.target_key, '::', 1) AS dir,
               CASE WHEN split_part(y.target_key, '::', 1) = '.' THEN y.package
                    ELSE y.package || '/' || split_part(y.target_key, '::', 1) END AS import_path
        FROM reached r
        JOIN public.code_external_refs y ON y.graph_id = r.graph AND y.ecosystem = 'go' AND y.target_key LIKE '%::%'
        JOIN sel s ON s.graph_id = r.tenant AND s.module = y.package
    )
    SELECT w.package, w.version, array_agg(w.dir ORDER BY w.dir)
    FROM wanted w
    WHERE NOT EXISTS (
            SELECT 1 FROM public.code_repos br
            JOIN public.code_graphs bg ON bg.repo_id = br.id AND bg.ref = w.version AND bg.head_commit IS NOT NULL
            JOIN public.code_nodes pn ON pn.graph_id = bg.id AND pn.kind = 'package' AND pn.qualified_name = w.import_path
            WHERE br.org_id = public.cb_reference_org() AND br.name = 'go:' || w.package)
      AND NOT EXISTS (
            SELECT 1 FROM public.reference_fetches f
            WHERE f.ecosystem = 'go' AND f.package = w.package AND f.version = w.version AND w.import_path = ANY(f.missing))
    GROUP BY w.package, w.version
    ORDER BY w.package, w.version
$$;

CREATE FUNCTION public.cb_reference_wanted_via(eco text) RETURNS TABLE(package text, version text)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $_$
    WITH RECURSIVE
    fetching AS (
        SELECT g.id FROM public.code_graphs g JOIN public.code_repos r ON r.id = g.repo_id
        WHERE r.fetch_dependencies
    ),
    sel AS (
        SELECT DISTINCT n.graph_id, n.name AS package, v.version
        FROM public.code_nodes n
        CROSS JOIN LATERAL (
            SELECT l AS version
            FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(n.attrs->'locked') = 'array'
                                                THEN n.attrs->'locked' ELSE '[]'::jsonb END) l
            UNION
            SELECT d.value
            FROM jsonb_each_text(CASE WHEN jsonb_typeof(n.attrs->'declared') = 'object'
                                      THEN n.attrs->'declared' ELSE '{}'::jsonb END) d
            WHERE NOT (n.attrs ? 'locked') AND d.value !~ '[][~^<>=*(), |$]') v
        WHERE n.kind = 'dependency' AND n.attrs->>'ecosystem' = eco AND v.version <> ''
          AND n.org_id IS DISTINCT FROM public.cb_reference_org()
          AND n.graph_id IN (SELECT id FROM fetching)
    ),
    reached(tenant, graph) AS (
        SELECT DISTINCT x.graph_id, rn.graph_id
        FROM public.code_external_refs x JOIN public.code_nodes rn ON rn.id = x.resolved_node
        WHERE x.ecosystem = eco AND x.org_id IS DISTINCT FROM public.cb_reference_org()
          AND x.graph_id IN (SELECT id FROM fetching)
        UNION
        SELECT r.tenant, bg.id
        FROM reached r
        JOIN public.code_external_refs y ON y.graph_id = r.graph AND y.ecosystem = eco
        JOIN sel s ON s.graph_id = r.tenant AND s.package = y.package
        JOIN public.code_repos br ON br.org_id = public.cb_reference_org() AND br.name = eco || ':' || y.package
        JOIN public.code_graphs bg ON bg.repo_id = br.id AND bg.ref = s.version AND bg.head_commit IS NOT NULL
    )
    SELECT DISTINCT y.package, s.version
    FROM reached r
    JOIN public.code_external_refs y ON y.graph_id = r.graph AND y.ecosystem = eco
    JOIN sel s ON s.graph_id = r.tenant AND s.package = y.package
    WHERE NOT EXISTS (
        SELECT 1 FROM public.code_repos br
        JOIN public.code_graphs bg ON bg.repo_id = br.id AND bg.ref = s.version AND bg.head_commit IS NOT NULL
        WHERE br.org_id = public.cb_reference_org() AND br.name = eco || ':' || y.package)
    ORDER BY 1, 2
$_$;

CREATE FUNCTION public.cb_reject_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'table % is append-only (% rejected)', TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;

CREATE FUNCTION public.cb_resolved_changes_through(graph_id uuid, kind text, bound_node uuid, resolved_node uuid) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT (kind = 'binds' AND bound_node IS NOT NULL)
        OR (kind = 'calls'
            AND EXISTS (SELECT 1 FROM public.code_callback_summaries s WHERE s.func_node = resolved_node)
            AND EXISTS (SELECT 1 FROM public.code_external_refs b
                        WHERE b.graph_id = cb_resolved_changes_through.graph_id AND b.kind = 'binds' AND b.bound_node IS NOT NULL))
$$;

CREATE FUNCTION public.cb_restore_graphs() RETURNS TABLE(repo_id uuid, ref text, head_commit text)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
  SELECT g.repo_id, g.ref, coalesce(g.head_commit, '') FROM code_graphs g ORDER BY 1, 2
$$;

CREATE FUNCTION public.cb_restore_point(name_ text, OUT lsn text, OUT timeline integer, OUT wal_file text, OUT created_at timestamptz)
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $_$
DECLARE
  v pg_lsn;
BEGIN
  IF name_ IS NULL OR name_ !~ '^[A-Za-z0-9._:-]{1,63}$' THEN
    RAISE EXCEPTION 'a restore point''s name is 1 to 63 of [A-Za-z0-9._:-]' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  v := pg_create_restore_point(name_);
  lsn := v::text;
  wal_file := pg_walfile_name(v);
  timeline := ('x' || substr(wal_file, 1, 8))::bit(32)::int;
  created_at := clock_timestamp();
END $_$;

CREATE FUNCTION public.cb_tenant_repos(after uuid, lim integer) RETURNS TABLE(id uuid, org_id uuid)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT r.id, r.org_id FROM public.code_repos r
    WHERE r.org_id IS DISTINCT FROM public.cb_reference_org() AND r.id > coalesce(after, '00000000-0000-0000-0000-000000000000')
    ORDER BY r.id LIMIT greatest(lim, 0)
$$;

CREATE FUNCTION public.cb_uuid_set(setting text) RETURNS uuid[]
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
    SELECT CASE WHEN public.cb_principal() IS NULL THEN '{}'::uuid[]
                ELSE coalesce(NULLIF(current_setting(setting, true), '')::uuid[], '{}'::uuid[]) END
$$;

CREATE FUNCTION public.cb_wal_archive(OUT archiving boolean, OUT last_archived_wal text, OUT last_archived_at timestamptz, OUT archive_failed bigint, OUT current_wal_file text, OUT now_ timestamptz)
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
  archiving := current_setting('archive_mode') <> 'off';
  SELECT a.last_archived_wal, a.last_archived_time, a.failed_count
    INTO last_archived_wal, last_archived_at, archive_failed FROM pg_stat_archiver a;
  current_wal_file := CASE WHEN pg_is_in_recovery() THEN NULL ELSE pg_walfile_name(pg_current_wal_lsn()) END;
  now_ := clock_timestamp();
END $$;

CREATE FUNCTION public.cb_write_repos() RETURNS uuid[]
    LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$ SELECT public.cb_uuid_set('app.write_repos') || public.cb_admin_repos() $$;

SET LOCAL default_tablespace = '';

SET LOCAL default_table_access_method = heap;

CREATE TABLE public.advisories (
    id text NOT NULL,
    modified timestamptz NOT NULL,
    published timestamptz,
    withdrawn timestamptz,
    aliases text[] DEFAULT '{}'::text[] NOT NULL,
    summary text DEFAULT ''::text NOT NULL,
    details text DEFAULT ''::text NOT NULL,
    severity jsonb DEFAULT '[]'::jsonb NOT NULL,
    database_severity text DEFAULT ''::text NOT NULL,
    raw jsonb NOT NULL,
    imported_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT advisories_aliases_check CHECK ((cardinality(aliases) <= 50)),
    CONSTRAINT advisories_database_severity_check CHECK ((length(database_severity) <= 32)),
    CONSTRAINT advisories_details_check CHECK ((length(details) <= 20000)),
    CONSTRAINT advisories_id_check CHECK ((id ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$'::text)),
    CONSTRAINT advisories_raw_check CHECK ((octet_length((raw)::text) <= 4194304)),
    CONSTRAINT advisories_severity_check CHECK ((jsonb_typeof(severity) = 'array'::text)),
    CONSTRAINT advisories_summary_check CHECK ((length(summary) <= 2000))
);

ALTER TABLE ONLY public.advisories FORCE ROW LEVEL SECURITY;

CREATE TABLE public.advisory_affected (
    advisory_id text NOT NULL,
    ord integer NOT NULL,
    ecosystem text NOT NULL,
    package text NOT NULL,
    ranges jsonb DEFAULT '[]'::jsonb NOT NULL,
    versions text[] DEFAULT '{}'::text[] NOT NULL,
    symbols text[] DEFAULT '{}'::text[] NOT NULL,
    CONSTRAINT advisory_affected_ecosystem_check CHECK ((ecosystem = ANY (ARRAY['go'::text, 'cargo'::text, 'npm'::text, 'pypi'::text, 'maven'::text, 'nuget'::text]))),
    CONSTRAINT advisory_affected_ord_check CHECK ((ord >= 0)),
    CONSTRAINT advisory_affected_package_check CHECK (((length(package) >= 1) AND (length(package) <= 1024))),
    CONSTRAINT advisory_affected_ranges_check CHECK ((jsonb_typeof(ranges) = 'array'::text)),
    CONSTRAINT advisory_affected_symbols_check CHECK ((cardinality(symbols) <= 500))
);

ALTER TABLE ONLY public.advisory_affected FORCE ROW LEVEL SECURITY;

CREATE TABLE public.advisory_sources (
    ecosystem text NOT NULL,
    etag text,
    checked_at timestamptz,
    imported_at timestamptz,
    records integer DEFAULT 0 NOT NULL,
    skipped integer DEFAULT 0 NOT NULL,
    last_error text,
    CONSTRAINT advisory_sources_ecosystem_check CHECK ((ecosystem = ANY (ARRAY['go'::text, 'cargo'::text, 'npm'::text, 'pypi'::text, 'maven'::text, 'nuget'::text]))),
    CONSTRAINT advisory_sources_etag_check CHECK ((length(etag) <= 256)),
    CONSTRAINT advisory_sources_last_error_check CHECK ((length(last_error) <= 2000))
);

ALTER TABLE ONLY public.advisory_sources FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_blobs (
    repo_id uuid CONSTRAINT code_blobs_scope_id_not_null NOT NULL,
    org_id uuid NOT NULL,
    sha256 bytea NOT NULL,
    content bytea NOT NULL,
    created_by uuid NOT NULL,
    created_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT code_blobs_check CHECK ((sha256 = sha256(content))),
    CONSTRAINT code_blobs_content_check CHECK ((octet_length(content) <= 1048576))
);

ALTER TABLE ONLY public.code_blobs FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_callback_summaries (
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_callback_summaries_scope_id_not_null NOT NULL,
    graph_id uuid NOT NULL,
    func_node uuid NOT NULL,
    slot_node uuid NOT NULL
);

ALTER TABLE ONLY public.code_callback_summaries FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_change_log_settings (
    id boolean DEFAULT true NOT NULL,
    retention_days integer DEFAULT 180 NOT NULL,
    CONSTRAINT code_change_log_settings_id_check CHECK (id),
    CONSTRAINT code_change_log_settings_retention_days_check CHECK (((retention_days >= 1) AND (retention_days <= 36500)))
);

CREATE TABLE public.code_edge_vias (
    edge_id uuid NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_edge_vias_scope_id_not_null NOT NULL,
    graph_id uuid NOT NULL,
    via_node uuid NOT NULL,
    edge_reference boolean DEFAULT false NOT NULL
);

ALTER TABLE ONLY public.code_edge_vias FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_edges (
    id uuid DEFAULT gen_random_uuid() CONSTRAINT code_edges_id_not_null1 NOT NULL,
    org_id uuid CONSTRAINT code_edges_org_id_not_null1 NOT NULL,
    repo_id uuid CONSTRAINT code_edges_scope_id_not_null1 NOT NULL,
    graph_id uuid CONSTRAINT code_edges_graph_id_not_null1 NOT NULL,
    src uuid CONSTRAINT code_edges_src_not_null1 NOT NULL,
    dst uuid CONSTRAINT code_edges_dst_not_null1 NOT NULL,
    kind text CONSTRAINT code_edges_kind_not_null1 NOT NULL,
    provenance text CONSTRAINT code_edges_provenance_not_null1 NOT NULL,
    confidence smallint CONSTRAINT code_edges_confidence_not_null1 NOT NULL,
    origin_path text CONSTRAINT code_edges_origin_path_not_null1 NOT NULL,
    line integer,
    reference boolean DEFAULT false NOT NULL,
    CONSTRAINT code_edges_confidence_check CHECK (((confidence >= 0) AND (confidence <= 100))),
    CONSTRAINT code_edges_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_edges_line_check CHECK ((line >= 1)),
    CONSTRAINT code_edges_origin_path_check CHECK (((length(origin_path) >= 1) AND (length(origin_path) <= 4096))),
    CONSTRAINT code_edges_provenance_check CHECK ((provenance = ANY (ARRAY['extracted'::text, 'inferred'::text, 'ambiguous'::text])))
)
PARTITION BY LIST (reference);

ALTER TABLE ONLY public.code_edges FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_edges_reference (
    id uuid DEFAULT gen_random_uuid() CONSTRAINT code_edges_id_not_null1 NOT NULL,
    org_id uuid CONSTRAINT code_edges_org_id_not_null1 NOT NULL,
    repo_id uuid CONSTRAINT code_edges_scope_id_not_null1 NOT NULL,
    graph_id uuid CONSTRAINT code_edges_graph_id_not_null1 NOT NULL,
    src uuid CONSTRAINT code_edges_src_not_null1 NOT NULL,
    dst uuid CONSTRAINT code_edges_dst_not_null1 NOT NULL,
    kind text CONSTRAINT code_edges_kind_not_null1 NOT NULL,
    provenance text CONSTRAINT code_edges_provenance_not_null1 NOT NULL,
    confidence smallint CONSTRAINT code_edges_confidence_not_null1 NOT NULL,
    origin_path text CONSTRAINT code_edges_origin_path_not_null1 NOT NULL,
    line integer,
    reference boolean DEFAULT false CONSTRAINT code_edges_reference_not_null NOT NULL,
    CONSTRAINT code_edges_confidence_check CHECK (((confidence >= 0) AND (confidence <= 100))),
    CONSTRAINT code_edges_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_edges_line_check CHECK ((line >= 1)),
    CONSTRAINT code_edges_origin_path_check CHECK (((length(origin_path) >= 1) AND (length(origin_path) <= 4096))),
    CONSTRAINT code_edges_provenance_check CHECK ((provenance = ANY (ARRAY['extracted'::text, 'inferred'::text, 'ambiguous'::text])))
);

ALTER TABLE ONLY public.code_edges_reference FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_edges_tenant (
    id uuid DEFAULT gen_random_uuid() CONSTRAINT code_edges_id_not_null1 NOT NULL,
    org_id uuid CONSTRAINT code_edges_org_id_not_null1 NOT NULL,
    repo_id uuid CONSTRAINT code_edges_scope_id_not_null1 NOT NULL,
    graph_id uuid CONSTRAINT code_edges_graph_id_not_null1 NOT NULL,
    src uuid CONSTRAINT code_edges_src_not_null1 NOT NULL,
    dst uuid CONSTRAINT code_edges_dst_not_null1 NOT NULL,
    kind text CONSTRAINT code_edges_kind_not_null1 NOT NULL,
    provenance text CONSTRAINT code_edges_provenance_not_null1 NOT NULL,
    confidence smallint CONSTRAINT code_edges_confidence_not_null1 NOT NULL,
    origin_path text CONSTRAINT code_edges_origin_path_not_null1 NOT NULL,
    line integer,
    reference boolean DEFAULT false CONSTRAINT code_edges_reference_not_null NOT NULL,
    CONSTRAINT code_edges_confidence_check CHECK (((confidence >= 0) AND (confidence <= 100))),
    CONSTRAINT code_edges_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_edges_line_check CHECK ((line >= 1)),
    CONSTRAINT code_edges_origin_path_check CHECK (((length(origin_path) >= 1) AND (length(origin_path) <= 4096))),
    CONSTRAINT code_edges_provenance_check CHECK ((provenance = ANY (ARRAY['extracted'::text, 'inferred'::text, 'ambiguous'::text])))
);

ALTER TABLE ONLY public.code_edges_tenant FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_external_refs (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_external_refs_scope_id_not_null NOT NULL,
    graph_id uuid NOT NULL,
    src uuid NOT NULL,
    kind text NOT NULL,
    ecosystem text NOT NULL,
    package text NOT NULL,
    version text DEFAULT ''::text NOT NULL,
    target_key text NOT NULL,
    origin_path text NOT NULL,
    line integer,
    resolved_node uuid,
    resolved_provenance text,
    resolved_at timestamptz,
    resolve_attempted_at timestamptz,
    bound_node uuid,
    src_reference boolean DEFAULT false NOT NULL,
    CONSTRAINT code_external_refs_ecosystem_check CHECK ((ecosystem ~ '^[a-z][a-z0-9]{0,15}$'::text)),
    CONSTRAINT code_external_refs_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_external_refs_line_check CHECK ((line >= 1)),
    CONSTRAINT code_external_refs_origin_path_check CHECK (((length(origin_path) >= 1) AND (length(origin_path) <= 4096))),
    CONSTRAINT code_external_refs_package_check CHECK (((length(package) >= 1) AND (length(package) <= 512))),
    CONSTRAINT code_external_refs_resolved_provenance_check CHECK ((resolved_provenance = ANY (ARRAY['extracted'::text, 'inferred'::text]))),
    CONSTRAINT code_external_refs_target_key_check CHECK (((length(target_key) >= 1) AND (length(target_key) <= 2048))),
    CONSTRAINT code_external_refs_version_check CHECK ((length(version) <= 128))
);

ALTER TABLE ONLY public.code_external_refs FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_finding_changes (
    upload_id bigint NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_finding_changes_scope_id_not_null NOT NULL,
    change text NOT NULL,
    fingerprint text NOT NULL,
    rule_id text NOT NULL,
    severity text NOT NULL,
    category text NOT NULL,
    path text NOT NULL,
    start_line integer DEFAULT 0 NOT NULL,
    node_key text,
    message text DEFAULT ''::text NOT NULL,
    suppressed boolean DEFAULT false NOT NULL,
    CONSTRAINT code_finding_changes_category_check CHECK ((category = ANY (ARRAY['security'::text, 'correctness'::text, 'style'::text]))),
    CONSTRAINT code_finding_changes_change_check CHECK ((change = ANY (ARRAY['introduced'::text, 'fixed'::text]))),
    CONSTRAINT code_finding_changes_fingerprint_check CHECK ((fingerprint ~ '^[0-9a-f]{32}$'::text)),
    CONSTRAINT code_finding_changes_message_check CHECK ((length(message) <= 1000)),
    CONSTRAINT code_finding_changes_node_key_check CHECK ((length(node_key) <= 4096)),
    CONSTRAINT code_finding_changes_path_check CHECK (((length(path) >= 1) AND (length(path) <= 1024))),
    CONSTRAINT code_finding_changes_rule_id_check CHECK ((((length(rule_id) >= 1) AND (length(rule_id) <= 200)) AND (rule_id !~ '[[:cntrl:]]'::text))),
    CONSTRAINT code_finding_changes_severity_check CHECK ((severity = ANY (ARRAY['error'::text, 'warning'::text, 'note'::text]))),
    CONSTRAINT code_finding_changes_start_line_check CHECK ((start_line >= 0))
);

ALTER TABLE ONLY public.code_finding_changes FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_finding_style (
    repo_id uuid CONSTRAINT scope_finding_style_scope_id_not_null NOT NULL,
    org_id uuid CONSTRAINT scope_finding_style_org_id_not_null NOT NULL,
    enabled_by uuid,
    enabled_at timestamptz DEFAULT now() CONSTRAINT scope_finding_style_enabled_at_not_null NOT NULL
);

ALTER TABLE ONLY public.code_finding_style FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_finding_uploads (
    id bigint NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_finding_uploads_scope_id_not_null NOT NULL,
    ref text NOT NULL,
    tool text NOT NULL,
    commit_sha text NOT NULL,
    findings integer NOT NULL,
    introduced integer NOT NULL,
    fixed integer NOT NULL,
    baseline boolean NOT NULL,
    uploaded_by uuid NOT NULL,
    uploaded_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT code_finding_uploads_commit_sha_check CHECK ((commit_sha ~ '^[0-9a-f]{7,64}$'::text)),
    CONSTRAINT code_finding_uploads_findings_check CHECK ((findings >= 0)),
    CONSTRAINT code_finding_uploads_fixed_check CHECK ((fixed >= 0)),
    CONSTRAINT code_finding_uploads_introduced_check CHECK ((introduced >= 0)),
    CONSTRAINT code_finding_uploads_ref_check CHECK (((length(ref) >= 1) AND (length(ref) <= 512))),
    CONSTRAINT code_finding_uploads_tool_check CHECK ((((length(tool) >= 1) AND (length(tool) <= 100)) AND (tool !~ '[[:cntrl:]|]'::text)))
);

ALTER TABLE ONLY public.code_finding_uploads FORCE ROW LEVEL SECURITY;

ALTER TABLE public.code_finding_uploads ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME public.code_finding_uploads_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE public.code_findings (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_findings_scope_id_not_null NOT NULL,
    ref text NOT NULL,
    found_commit text NOT NULL,
    tool text NOT NULL,
    tool_version text DEFAULT ''::text NOT NULL,
    rule_id text NOT NULL,
    severity text NOT NULL,
    category text NOT NULL,
    path text NOT NULL,
    start_line integer DEFAULT 0 NOT NULL,
    end_line integer DEFAULT 0 NOT NULL,
    node_key text,
    message text DEFAULT ''::text NOT NULL,
    fingerprint text NOT NULL,
    suppressed boolean DEFAULT false NOT NULL,
    uploaded_by uuid NOT NULL,
    uploaded_at timestamptz DEFAULT now() NOT NULL,
    first_seen_commit text,
    CONSTRAINT code_findings_category_check CHECK ((category = ANY (ARRAY['security'::text, 'correctness'::text, 'style'::text]))),
    CONSTRAINT code_findings_check CHECK (((end_line >= start_line) OR (end_line = 0))),
    CONSTRAINT code_findings_fingerprint_check CHECK ((fingerprint ~ '^[0-9a-f]{32}$'::text)),
    CONSTRAINT code_findings_first_seen_commit_check CHECK ((first_seen_commit ~ '^[0-9a-f]{7,64}$'::text)),
    CONSTRAINT code_findings_found_commit_check CHECK ((found_commit ~ '^[0-9a-f]{7,64}$'::text)),
    CONSTRAINT code_findings_message_check CHECK ((length(message) <= 1000)),
    CONSTRAINT code_findings_node_key_check CHECK ((length(node_key) <= 4096)),
    CONSTRAINT code_findings_path_check CHECK (((length(path) >= 1) AND (length(path) <= 1024))),
    CONSTRAINT code_findings_ref_check CHECK (((length(ref) >= 1) AND (length(ref) <= 512))),
    CONSTRAINT code_findings_rule_id_check CHECK ((((length(rule_id) >= 1) AND (length(rule_id) <= 200)) AND (rule_id !~ '[[:cntrl:]]'::text))),
    CONSTRAINT code_findings_severity_check CHECK ((severity = ANY (ARRAY['error'::text, 'warning'::text, 'note'::text]))),
    CONSTRAINT code_findings_start_line_check CHECK ((start_line >= 0)),
    CONSTRAINT code_findings_tool_check CHECK ((((length(tool) >= 1) AND (length(tool) <= 100)) AND (tool !~ '[[:cntrl:]|]'::text))),
    CONSTRAINT code_findings_tool_version_check CHECK ((length(tool_version) <= 100))
);

ALTER TABLE ONLY public.code_findings FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_graph_changes (
    commit_id uuid NOT NULL,
    seq integer NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_graph_changes_scope_id_not_null NOT NULL,
    graph_id uuid NOT NULL,
    change text NOT NULL,
    item text NOT NULL,
    kind text NOT NULL,
    key text NOT NULL,
    dst_key text,
    file_path text NOT NULL,
    provenance text,
    line integer,
    fields text[],
    CONSTRAINT code_graph_changes_change_check CHECK ((change = ANY (ARRAY['added'::text, 'removed'::text, 'changed'::text]))),
    CONSTRAINT code_graph_changes_check CHECK (((item = 'edge'::text) = ((dst_key IS NOT NULL) AND (provenance IS NOT NULL)))),
    CONSTRAINT code_graph_changes_check1 CHECK (((item = 'node'::text) OR (change <> 'changed'::text))),
    CONSTRAINT code_graph_changes_check2 CHECK (((change = 'changed'::text) = (fields IS NOT NULL))),
    CONSTRAINT code_graph_changes_dst_key_check CHECK (((length(dst_key) >= 1) AND (length(dst_key) <= 2048))),
    CONSTRAINT code_graph_changes_fields_check CHECK ((cardinality(fields) <= 4)),
    CONSTRAINT code_graph_changes_file_path_check CHECK (((length(file_path) >= 1) AND (length(file_path) <= 4096))),
    CONSTRAINT code_graph_changes_item_check CHECK ((item = ANY (ARRAY['node'::text, 'edge'::text]))),
    CONSTRAINT code_graph_changes_key_check CHECK (((length(key) >= 1) AND (length(key) <= 2048))),
    CONSTRAINT code_graph_changes_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_graph_changes_line_check CHECK ((line >= 1)),
    CONSTRAINT code_graph_changes_provenance_check CHECK ((provenance = ANY (ARRAY['extracted'::text, 'inferred'::text, 'ambiguous'::text]))),
    CONSTRAINT code_graph_changes_seq_check CHECK ((seq >= 0))
);

ALTER TABLE ONLY public.code_graph_changes FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_graph_commits (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_graph_commits_scope_id_not_null NOT NULL,
    graph_id uuid NOT NULL,
    commit_sha text NOT NULL,
    base_commit text,
    full_extract boolean NOT NULL,
    files_changed integer NOT NULL,
    files_removed integer NOT NULL,
    nodes_written integer NOT NULL,
    edges_written integer NOT NULL,
    extractor text NOT NULL,
    attribution jsonb DEFAULT '{}'::jsonb NOT NULL,
    ingested_by uuid NOT NULL,
    ingested_at timestamptz DEFAULT now() NOT NULL,
    state_version bigint,
    nodes_added integer,
    nodes_removed integer,
    nodes_changed integer,
    edges_added integer,
    edges_removed integer,
    changes_truncated boolean DEFAULT false NOT NULL,
    CONSTRAINT code_graph_commits_attribution_check CHECK (((jsonb_typeof(attribution) = 'object'::text) AND (octet_length((attribution)::text) <= 16384))),
    CONSTRAINT code_graph_commits_base_commit_check CHECK ((base_commit ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'::text)),
    CONSTRAINT code_graph_commits_commit_sha_check CHECK ((commit_sha ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'::text)),
    CONSTRAINT code_graph_commits_edges_added_check CHECK ((edges_added >= 0)),
    CONSTRAINT code_graph_commits_edges_removed_check CHECK ((edges_removed >= 0)),
    CONSTRAINT code_graph_commits_edges_written_check CHECK ((edges_written >= 0)),
    CONSTRAINT code_graph_commits_extractor_check CHECK (((length(extractor) >= 1) AND (length(extractor) <= 100))),
    CONSTRAINT code_graph_commits_files_changed_check CHECK ((files_changed >= 0)),
    CONSTRAINT code_graph_commits_files_removed_check CHECK ((files_removed >= 0)),
    CONSTRAINT code_graph_commits_nodes_added_check CHECK ((nodes_added >= 0)),
    CONSTRAINT code_graph_commits_nodes_changed_check CHECK ((nodes_changed >= 0)),
    CONSTRAINT code_graph_commits_nodes_removed_check CHECK ((nodes_removed >= 0)),
    CONSTRAINT code_graph_commits_nodes_written_check CHECK ((nodes_written >= 0)),
    CONSTRAINT code_graph_commits_state_version_check CHECK ((state_version >= 2))
);

ALTER TABLE ONLY public.code_graph_commits FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_graph_extractions (
    graph_id uuid NOT NULL,
    repo_id uuid NOT NULL,
    org_id uuid NOT NULL,
    commit_id text NOT NULL,
    extractor text NOT NULL,
    files jsonb NOT NULL,
    updated_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT code_graph_extractions_commit_id_check CHECK (((length(commit_id) >= 1) AND (length(commit_id) <= 128))),
    CONSTRAINT code_graph_extractions_extractor_check CHECK (((length(extractor) >= 1) AND (length(extractor) <= 100))),
    CONSTRAINT code_graph_extractions_files_check CHECK ((jsonb_typeof(files) = 'object'::text))
);

ALTER TABLE ONLY public.code_graph_extractions FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_graph_layouts (
    graph_id uuid NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_graph_layouts_scope_id_not_null NOT NULL,
    node_ids uuid[] NOT NULL,
    xs real[] NOT NULL,
    ys real[] NOT NULL,
    updated_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT code_graph_layouts_check CHECK (((cardinality(xs) = cardinality(node_ids)) AND (cardinality(ys) = cardinality(node_ids)))),
    CONSTRAINT code_graph_layouts_node_ids_check CHECK (((array_ndims(node_ids) IS NULL) OR (array_ndims(node_ids) = 1))),
    CONSTRAINT code_graph_layouts_node_ids_check1 CHECK ((cardinality(node_ids) <= 5000000))
);

ALTER TABLE ONLY public.code_graph_layouts FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_graph_projections (
    graph_name text NOT NULL,
    sync_watermark bigint DEFAULT 0 NOT NULL,
    maintained_at timestamptz,
    CONSTRAINT code_graph_projections_graph_name_check CHECK ((graph_name = ANY (ARRAY['default'::text, 'reference'::text])))
);

CREATE TABLE public.code_graph_reports (
    graph_id uuid NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_graph_reports_scope_id_not_null NOT NULL,
    format integer NOT NULL,
    state_version bigint NOT NULL,
    similarity_at timestamptz,
    report jsonb NOT NULL,
    built_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT code_graph_reports_report_check CHECK ((jsonb_typeof(report) = 'object'::text))
);

ALTER TABLE ONLY public.code_graph_reports FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_graphs (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_graphs_scope_id_not_null NOT NULL,
    ref text NOT NULL,
    head_commit text,
    extractor text,
    state_version bigint DEFAULT 1 NOT NULL,
    analytics_due boolean DEFAULT false NOT NULL,
    created_by uuid NOT NULL,
    created_at timestamptz DEFAULT now() NOT NULL,
    updated_at timestamptz DEFAULT now() NOT NULL,
    similarity_at timestamptz,
    CONSTRAINT code_graphs_extractor_check CHECK ((length(extractor) <= 100)),
    CONSTRAINT code_graphs_head_commit_check CHECK ((head_commit ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'::text)),
    CONSTRAINT code_graphs_ref_check CHECK ((((length(ref) >= 1) AND (length(ref) <= 255)) AND (ref !~ '[[:cntrl:]]'::text)))
);

ALTER TABLE ONLY public.code_graphs FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_node_embeddings (
    node_id uuid NOT NULL,
    graph_id uuid NOT NULL,
    org_id uuid NOT NULL,
    repo_id uuid CONSTRAINT code_node_embeddings_scope_id_not_null NOT NULL,
    model text NOT NULL,
    dimensions integer NOT NULL,
    text_hash bytea NOT NULL,
    embedding vector NOT NULL,
    updated_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT code_node_embeddings_check CHECK ((public.vector_dims(embedding) = dimensions)),
    CONSTRAINT code_node_embeddings_text_hash_check CHECK ((octet_length(text_hash) = 32))
);

ALTER TABLE ONLY public.code_node_embeddings FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_nodes (
    id uuid DEFAULT gen_random_uuid() CONSTRAINT code_nodes_id_not_null1 NOT NULL,
    org_id uuid CONSTRAINT code_nodes_org_id_not_null1 NOT NULL,
    repo_id uuid CONSTRAINT code_nodes_scope_id_not_null1 NOT NULL,
    graph_id uuid CONSTRAINT code_nodes_graph_id_not_null1 NOT NULL,
    key text CONSTRAINT code_nodes_key_not_null1 NOT NULL,
    kind text CONSTRAINT code_nodes_kind_not_null1 NOT NULL,
    name text CONSTRAINT code_nodes_name_not_null1 NOT NULL,
    qualified_name text,
    file_path text CONSTRAINT code_nodes_file_path_not_null1 NOT NULL,
    language text,
    start_line integer,
    end_line integer,
    signature text,
    summary text,
    attrs jsonb DEFAULT '{}'::jsonb CONSTRAINT code_nodes_attrs_not_null1 NOT NULL,
    community integer,
    degree integer DEFAULT 0 CONSTRAINT code_nodes_degree_not_null1 NOT NULL,
    hub_score real,
    updated_at timestamptz DEFAULT now() CONSTRAINT code_nodes_updated_at_not_null1 NOT NULL,
    reference boolean DEFAULT false NOT NULL,
    CONSTRAINT code_nodes_attrs_check CHECK (((jsonb_typeof(attrs) = 'object'::text) AND (octet_length((attrs)::text) <= 16384))),
    CONSTRAINT code_nodes_check CHECK ((end_line >= start_line)),
    CONSTRAINT code_nodes_degree_check CHECK ((degree >= 0)),
    CONSTRAINT code_nodes_file_path_check CHECK (((length(file_path) >= 1) AND (length(file_path) <= 4096))),
    CONSTRAINT code_nodes_key_check CHECK (((length(key) >= 1) AND (length(key) <= 2048))),
    CONSTRAINT code_nodes_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_nodes_language_check CHECK ((language ~ '^[a-z][a-z0-9_+#-]{0,31}$'::text)),
    CONSTRAINT code_nodes_name_check CHECK (((length(name) >= 1) AND (length(name) <= 1024))),
    CONSTRAINT code_nodes_qualified_name_check CHECK ((length(qualified_name) <= 2048)),
    CONSTRAINT code_nodes_signature_check CHECK ((length(signature) <= 4096)),
    CONSTRAINT code_nodes_start_line_check CHECK ((start_line >= 1)),
    CONSTRAINT code_nodes_summary_check CHECK ((length(summary) <= 16384))
)
PARTITION BY LIST (reference);

ALTER TABLE ONLY public.code_nodes FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_nodes_reference (
    id uuid DEFAULT gen_random_uuid() CONSTRAINT code_nodes_id_not_null1 NOT NULL,
    org_id uuid CONSTRAINT code_nodes_org_id_not_null1 NOT NULL,
    repo_id uuid CONSTRAINT code_nodes_scope_id_not_null1 NOT NULL,
    graph_id uuid CONSTRAINT code_nodes_graph_id_not_null1 NOT NULL,
    key text CONSTRAINT code_nodes_key_not_null1 NOT NULL,
    kind text CONSTRAINT code_nodes_kind_not_null1 NOT NULL,
    name text CONSTRAINT code_nodes_name_not_null1 NOT NULL,
    qualified_name text,
    file_path text CONSTRAINT code_nodes_file_path_not_null1 NOT NULL,
    language text,
    start_line integer,
    end_line integer,
    signature text,
    summary text,
    attrs jsonb DEFAULT '{}'::jsonb CONSTRAINT code_nodes_attrs_not_null1 NOT NULL,
    community integer,
    degree integer DEFAULT 0 CONSTRAINT code_nodes_degree_not_null1 NOT NULL,
    hub_score real,
    updated_at timestamptz DEFAULT now() CONSTRAINT code_nodes_updated_at_not_null1 NOT NULL,
    reference boolean DEFAULT false CONSTRAINT code_nodes_reference_not_null NOT NULL,
    CONSTRAINT code_nodes_attrs_check CHECK (((jsonb_typeof(attrs) = 'object'::text) AND (octet_length((attrs)::text) <= 16384))),
    CONSTRAINT code_nodes_check CHECK ((end_line >= start_line)),
    CONSTRAINT code_nodes_degree_check CHECK ((degree >= 0)),
    CONSTRAINT code_nodes_file_path_check CHECK (((length(file_path) >= 1) AND (length(file_path) <= 4096))),
    CONSTRAINT code_nodes_key_check CHECK (((length(key) >= 1) AND (length(key) <= 2048))),
    CONSTRAINT code_nodes_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_nodes_language_check CHECK ((language ~ '^[a-z][a-z0-9_+#-]{0,31}$'::text)),
    CONSTRAINT code_nodes_name_check CHECK (((length(name) >= 1) AND (length(name) <= 1024))),
    CONSTRAINT code_nodes_qualified_name_check CHECK ((length(qualified_name) <= 2048)),
    CONSTRAINT code_nodes_signature_check CHECK ((length(signature) <= 4096)),
    CONSTRAINT code_nodes_start_line_check CHECK ((start_line >= 1)),
    CONSTRAINT code_nodes_summary_check CHECK ((length(summary) <= 16384))
);

ALTER TABLE ONLY public.code_nodes_reference FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_nodes_tenant (
    id uuid DEFAULT gen_random_uuid() CONSTRAINT code_nodes_id_not_null1 NOT NULL,
    org_id uuid CONSTRAINT code_nodes_org_id_not_null1 NOT NULL,
    repo_id uuid CONSTRAINT code_nodes_scope_id_not_null1 NOT NULL,
    graph_id uuid CONSTRAINT code_nodes_graph_id_not_null1 NOT NULL,
    key text CONSTRAINT code_nodes_key_not_null1 NOT NULL,
    kind text CONSTRAINT code_nodes_kind_not_null1 NOT NULL,
    name text CONSTRAINT code_nodes_name_not_null1 NOT NULL,
    qualified_name text,
    file_path text CONSTRAINT code_nodes_file_path_not_null1 NOT NULL,
    language text,
    start_line integer,
    end_line integer,
    signature text,
    summary text,
    attrs jsonb DEFAULT '{}'::jsonb CONSTRAINT code_nodes_attrs_not_null1 NOT NULL,
    community integer,
    degree integer DEFAULT 0 CONSTRAINT code_nodes_degree_not_null1 NOT NULL,
    hub_score real,
    updated_at timestamptz DEFAULT now() CONSTRAINT code_nodes_updated_at_not_null1 NOT NULL,
    reference boolean DEFAULT false CONSTRAINT code_nodes_reference_not_null NOT NULL,
    CONSTRAINT code_nodes_attrs_check CHECK (((jsonb_typeof(attrs) = 'object'::text) AND (octet_length((attrs)::text) <= 16384))),
    CONSTRAINT code_nodes_check CHECK ((end_line >= start_line)),
    CONSTRAINT code_nodes_degree_check CHECK ((degree >= 0)),
    CONSTRAINT code_nodes_file_path_check CHECK (((length(file_path) >= 1) AND (length(file_path) <= 4096))),
    CONSTRAINT code_nodes_key_check CHECK (((length(key) >= 1) AND (length(key) <= 2048))),
    CONSTRAINT code_nodes_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_nodes_language_check CHECK ((language ~ '^[a-z][a-z0-9_+#-]{0,31}$'::text)),
    CONSTRAINT code_nodes_name_check CHECK (((length(name) >= 1) AND (length(name) <= 1024))),
    CONSTRAINT code_nodes_qualified_name_check CHECK ((length(qualified_name) <= 2048)),
    CONSTRAINT code_nodes_signature_check CHECK ((length(signature) <= 4096)),
    CONSTRAINT code_nodes_start_line_check CHECK ((start_line >= 1)),
    CONSTRAINT code_nodes_summary_check CHECK ((length(summary) <= 16384))
);

ALTER TABLE ONLY public.code_nodes_tenant FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_repos (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    org_id uuid NOT NULL,
    name text NOT NULL,
    created_by uuid NOT NULL,
    created_at timestamptz DEFAULT now() NOT NULL,
    fetch_dependencies boolean DEFAULT false NOT NULL,
    CONSTRAINT code_repos_name_check CHECK (((name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'::text) OR ((name ~ '^[a-z][a-z0-9]{0,15}:[!-~]+$'::text) AND (length(name) <= 530))))
);

ALTER TABLE ONLY public.code_repos FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_text_blobs (
    sha256 bytea NOT NULL,
    content text NOT NULL,
    CONSTRAINT code_text_blobs_check CHECK ((sha256 = sha256(convert_to(content, 'UTF8'::name)))),
    CONSTRAINT code_text_blobs_content_check CHECK ((octet_length(content) <= 1048576))
);

ALTER TABLE ONLY public.code_text_blobs FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_text_files (
    repo_id uuid NOT NULL,
    ref text NOT NULL,
    path text NOT NULL,
    sha256 bytea NOT NULL
);

ALTER TABLE ONLY public.code_text_files FORCE ROW LEVEL SECURITY;

CREATE TABLE public.code_text_refs (
    repo_id uuid NOT NULL,
    ref text NOT NULL,
    commit text NOT NULL,
    indexed_at timestamptz DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.code_text_refs FORCE ROW LEVEL SECURITY;

CREATE TABLE public.embedding_models (
    name text NOT NULL,
    dimensions integer NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    created_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT embedding_models_dimensions_check CHECK (((dimensions >= 1) AND (dimensions <= 2000))),
    CONSTRAINT embedding_models_name_check CHECK ((name ~ '^[a-z0-9][a-z0-9._:/-]{0,99}$'::text))
);

CREATE TABLE public.issue_embedding_cursors (
    model text NOT NULL,
    updated_at timestamptz NOT NULL,
    issue_id uuid NOT NULL
);

ALTER TABLE ONLY public.issue_embedding_cursors FORCE ROW LEVEL SECURITY;

CREATE TABLE public.issue_embeddings (
    issue_id uuid NOT NULL,
    repo_id uuid NOT NULL,
    pull boolean NOT NULL,
    model text NOT NULL,
    dimensions integer NOT NULL,
    text_hash bytea NOT NULL,
    embedding vector NOT NULL,
    updated_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT issue_embeddings_check CHECK ((public.vector_dims(embedding) = dimensions)),
    CONSTRAINT issue_embeddings_text_hash_check CHECK ((octet_length(text_hash) = 32))
);

ALTER TABLE ONLY public.issue_embeddings FORCE ROW LEVEL SECURITY;

CREATE TABLE public.jobs (
    id bigint NOT NULL,
    org_id uuid,
    kind text NOT NULL,
    dedupe_key text,
    payload jsonb NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    max_attempts integer DEFAULT 10 NOT NULL,
    run_after timestamptz DEFAULT now() NOT NULL,
    locked_at timestamptz,
    locked_by text,
    last_error text,
    created_at timestamptz DEFAULT now() NOT NULL,
    updated_at timestamptz DEFAULT now() NOT NULL,
    lease_id uuid,
    CONSTRAINT jobs_kind_check CHECK ((kind = ANY (ARRAY['embed'::text, 'git_mirror'::text, 'embed_code'::text]))),
    CONSTRAINT jobs_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'running'::text, 'succeeded'::text, 'failed'::text, 'dead'::text])))
);

ALTER TABLE ONLY public.jobs FORCE ROW LEVEL SECURITY;

ALTER TABLE public.jobs ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME public.jobs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE public.org_private_modules (
    org_id uuid NOT NULL,
    patterns text NOT NULL,
    updated_by uuid,
    updated_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT org_private_modules_patterns_check CHECK ((((length(patterns) >= 1) AND (length(patterns) <= 4096)) AND (patterns !~ '[[:cntrl:][:space:]]'::text)))
);

ALTER TABLE ONLY public.org_private_modules FORCE ROW LEVEL SECURITY;

CREATE TABLE public.reference_fetches (
    ecosystem text NOT NULL,
    package text NOT NULL,
    version text NOT NULL,
    status text NOT NULL,
    hash text,
    verified text,
    missing text[] DEFAULT '{}'::text[] NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    last_error text,
    next_attempt_at timestamptz,
    updated_at timestamptz DEFAULT now() NOT NULL,
    licence text,
    CONSTRAINT reference_fetches_attempts_check CHECK ((attempts >= 0)),
    CONSTRAINT reference_fetches_ecosystem_check CHECK ((ecosystem ~ '^[a-z][a-z0-9]{0,15}$'::text)),
    CONSTRAINT reference_fetches_hash_check CHECK ((length(hash) <= 200)),
    CONSTRAINT reference_fetches_last_error_check CHECK ((length(last_error) <= 2000)),
    CONSTRAINT reference_fetches_licence_check CHECK ((length(licence) <= 500)),
    CONSTRAINT reference_fetches_package_check CHECK (((length(package) >= 1) AND (length(package) <= 512))),
    CONSTRAINT reference_fetches_status_check CHECK ((status = ANY (ARRAY['ok'::text, 'failed'::text]))),
    CONSTRAINT reference_fetches_verified_check CHECK ((verified = ANY (ARRAY['sumdb'::text, 'proxy'::text, 'index'::text, 'integrity'::text, 'digest'::text, 'checksum'::text, 'sourcelink'::text]))),
    CONSTRAINT reference_fetches_version_check CHECK (((length(version) >= 1) AND (length(version) <= 128)))
);

ALTER TABLE ONLY public.reference_fetches FORCE ROW LEVEL SECURITY;

CREATE TABLE public.reference_maven_boms (
    bom text NOT NULL,
    bom_version text NOT NULL,
    artifact text NOT NULL,
    version text NOT NULL,
    CONSTRAINT reference_maven_boms_artifact_check CHECK (((length(artifact) >= 1) AND (length(artifact) <= 512))),
    CONSTRAINT reference_maven_boms_bom_check CHECK (((length(bom) >= 1) AND (length(bom) <= 512))),
    CONSTRAINT reference_maven_boms_bom_version_check CHECK (((length(bom_version) >= 1) AND (length(bom_version) <= 128))),
    CONSTRAINT reference_maven_boms_version_check CHECK (((length(version) >= 1) AND (length(version) <= 128)))
);

ALTER TABLE ONLY public.reference_maven_boms FORCE ROW LEVEL SECURITY;

CREATE TABLE public.reference_requests (
    ecosystem text NOT NULL,
    package text NOT NULL,
    version text NOT NULL,
    dirs text[] DEFAULT '{}'::text[] NOT NULL,
    requested_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT reference_requests_dirs_check CHECK ((cardinality(dirs) <= 1000)),
    CONSTRAINT reference_requests_ecosystem_check CHECK ((ecosystem ~ '^[a-z][a-z0-9]{0,15}$'::text)),
    CONSTRAINT reference_requests_package_check CHECK (((length(package) >= 1) AND (length(package) <= 512))),
    CONSTRAINT reference_requests_version_check CHECK (((length(version) >= 1) AND (length(version) <= 128)))
);

ALTER TABLE ONLY public.reference_requests FORCE ROW LEVEL SECURITY;

CREATE TABLE public.reference_sumdb_state (
    name text NOT NULL,
    value bytea NOT NULL,
    updated_at timestamptz DEFAULT now() NOT NULL,
    CONSTRAINT reference_sumdb_state_name_check CHECK (((length(name) >= 1) AND (length(name) <= 300))),
    CONSTRAINT reference_sumdb_state_value_check CHECK ((octet_length(value) <= 65536))
);

ALTER TABLE ONLY public.reference_sumdb_state FORCE ROW LEVEL SECURITY;

CREATE TABLE public.reference_tier (
    org_id uuid NOT NULL,
    principal_id uuid NOT NULL,
    created_at timestamptz DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.reference_tier FORCE ROW LEVEL SECURITY;

ALTER TABLE ONLY public.code_edges ATTACH PARTITION public.code_edges_reference FOR VALUES IN (true);

ALTER TABLE ONLY public.code_edges ATTACH PARTITION public.code_edges_tenant FOR VALUES IN (false);

ALTER TABLE ONLY public.code_nodes ATTACH PARTITION public.code_nodes_reference FOR VALUES IN (true);

ALTER TABLE ONLY public.code_nodes ATTACH PARTITION public.code_nodes_tenant FOR VALUES IN (false);

ALTER TABLE ONLY public.advisories
    ADD CONSTRAINT advisories_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.advisory_affected
    ADD CONSTRAINT advisory_affected_pkey PRIMARY KEY (advisory_id, ord);

ALTER TABLE ONLY public.advisory_sources
    ADD CONSTRAINT advisory_sources_pkey PRIMARY KEY (ecosystem);

ALTER TABLE ONLY public.code_blobs
    ADD CONSTRAINT code_blobs_pkey PRIMARY KEY (repo_id, sha256);

ALTER TABLE ONLY public.code_callback_summaries
    ADD CONSTRAINT code_callback_summaries_pkey PRIMARY KEY (func_node, slot_node);

ALTER TABLE ONLY public.code_change_log_settings
    ADD CONSTRAINT code_change_log_settings_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_edge_vias
    ADD CONSTRAINT code_edge_vias_pkey PRIMARY KEY (edge_id);

ALTER TABLE ONLY public.code_edges
    ADD CONSTRAINT code_edges_graph_id_src_dst_kind_key UNIQUE (graph_id, src, dst, kind, reference);

ALTER TABLE ONLY public.code_edges
    ADD CONSTRAINT code_edges_id_reference_key UNIQUE (id, reference);

ALTER TABLE ONLY public.code_edges_reference
    ADD CONSTRAINT code_edges_reference_graph_id_src_dst_kind_reference_key UNIQUE (graph_id, src, dst, kind, reference);

ALTER TABLE ONLY public.code_edges_reference
    ADD CONSTRAINT code_edges_reference_id_reference_key UNIQUE (id, reference);

ALTER TABLE ONLY public.code_edges_reference
    ADD CONSTRAINT code_edges_reference_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_edges_tenant
    ADD CONSTRAINT code_edges_tenant_graph_id_src_dst_kind_reference_key UNIQUE (graph_id, src, dst, kind, reference);

ALTER TABLE ONLY public.code_edges_tenant
    ADD CONSTRAINT code_edges_tenant_id_reference_key UNIQUE (id, reference);

ALTER TABLE ONLY public.code_edges_tenant
    ADD CONSTRAINT code_edges_tenant_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_external_refs
    ADD CONSTRAINT code_external_refs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_finding_changes
    ADD CONSTRAINT code_finding_changes_pkey PRIMARY KEY (upload_id, fingerprint);

ALTER TABLE ONLY public.code_finding_style
    ADD CONSTRAINT code_finding_style_pkey PRIMARY KEY (repo_id);

ALTER TABLE ONLY public.code_finding_uploads
    ADD CONSTRAINT code_finding_uploads_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_findings
    ADD CONSTRAINT code_findings_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_graph_changes
    ADD CONSTRAINT code_graph_changes_pkey PRIMARY KEY (commit_id, seq);

ALTER TABLE ONLY public.code_graph_commits
    ADD CONSTRAINT code_graph_commits_id_graph_key UNIQUE (id, graph_id);

ALTER TABLE ONLY public.code_graph_commits
    ADD CONSTRAINT code_graph_commits_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_graph_extractions
    ADD CONSTRAINT code_graph_extractions_pkey PRIMARY KEY (graph_id);

ALTER TABLE ONLY public.code_graph_layouts
    ADD CONSTRAINT code_graph_layouts_pkey PRIMARY KEY (graph_id);

ALTER TABLE ONLY public.code_graph_projections
    ADD CONSTRAINT code_graph_projections_pkey PRIMARY KEY (graph_name);

ALTER TABLE ONLY public.code_graph_reports
    ADD CONSTRAINT code_graph_reports_pkey PRIMARY KEY (graph_id);

ALTER TABLE ONLY public.code_graphs
    ADD CONSTRAINT code_graphs_id_repo_id_key UNIQUE (id, repo_id);

ALTER TABLE ONLY public.code_graphs
    ADD CONSTRAINT code_graphs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_graphs
    ADD CONSTRAINT code_graphs_repo_id_ref_key UNIQUE (repo_id, ref);

ALTER TABLE ONLY public.code_node_embeddings
    ADD CONSTRAINT code_node_embeddings_pkey PRIMARY KEY (node_id, model);

ALTER TABLE ONLY public.code_nodes
    ADD CONSTRAINT code_nodes_graph_id_key_key UNIQUE (graph_id, key, reference);

ALTER TABLE ONLY public.code_nodes
    ADD CONSTRAINT code_nodes_id_graph_scope_key UNIQUE (id, graph_id, repo_id, reference);

ALTER TABLE ONLY public.code_nodes
    ADD CONSTRAINT code_nodes_id_reference_key UNIQUE (id, reference);

ALTER TABLE ONLY public.code_nodes_reference
    ADD CONSTRAINT code_nodes_reference_graph_id_key_reference_key UNIQUE (graph_id, key, reference);

ALTER TABLE ONLY public.code_nodes_reference
    ADD CONSTRAINT code_nodes_reference_id_graph_id_scope_id_reference_key UNIQUE (id, graph_id, repo_id, reference);

ALTER TABLE ONLY public.code_nodes_reference
    ADD CONSTRAINT code_nodes_reference_id_reference_key UNIQUE (id, reference);

ALTER TABLE ONLY public.code_nodes_reference
    ADD CONSTRAINT code_nodes_reference_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_nodes_tenant
    ADD CONSTRAINT code_nodes_tenant_graph_id_key_reference_key UNIQUE (graph_id, key, reference);

ALTER TABLE ONLY public.code_nodes_tenant
    ADD CONSTRAINT code_nodes_tenant_id_graph_id_scope_id_reference_key UNIQUE (id, graph_id, repo_id, reference);

ALTER TABLE ONLY public.code_nodes_tenant
    ADD CONSTRAINT code_nodes_tenant_id_reference_key UNIQUE (id, reference);

ALTER TABLE ONLY public.code_nodes_tenant
    ADD CONSTRAINT code_nodes_tenant_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_repos
    ADD CONSTRAINT code_repos_id_org_id_key UNIQUE (id, org_id);

ALTER TABLE ONLY public.code_repos
    ADD CONSTRAINT code_repos_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.code_text_blobs
    ADD CONSTRAINT code_text_blobs_pkey PRIMARY KEY (sha256);

ALTER TABLE ONLY public.code_text_files
    ADD CONSTRAINT code_text_files_pkey PRIMARY KEY (repo_id, ref, path);

ALTER TABLE ONLY public.code_text_refs
    ADD CONSTRAINT code_text_refs_pkey PRIMARY KEY (repo_id, ref);

ALTER TABLE ONLY public.embedding_models
    ADD CONSTRAINT embedding_models_name_dimensions_key UNIQUE (name, dimensions);

ALTER TABLE ONLY public.embedding_models
    ADD CONSTRAINT embedding_models_pkey PRIMARY KEY (name);

ALTER TABLE ONLY public.issue_embedding_cursors
    ADD CONSTRAINT issue_embedding_cursors_pkey PRIMARY KEY (model);

ALTER TABLE ONLY public.issue_embeddings
    ADD CONSTRAINT issue_embeddings_pkey PRIMARY KEY (issue_id, model);

ALTER TABLE ONLY public.jobs
    ADD CONSTRAINT jobs_dedupe_key_key UNIQUE (dedupe_key);

ALTER TABLE ONLY public.jobs
    ADD CONSTRAINT jobs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.org_private_modules
    ADD CONSTRAINT org_private_modules_pkey PRIMARY KEY (org_id);

ALTER TABLE ONLY public.reference_fetches
    ADD CONSTRAINT reference_fetches_pkey PRIMARY KEY (ecosystem, package, version);

ALTER TABLE ONLY public.reference_maven_boms
    ADD CONSTRAINT reference_maven_boms_pkey PRIMARY KEY (bom, bom_version, artifact);

ALTER TABLE ONLY public.reference_requests
    ADD CONSTRAINT reference_requests_pkey PRIMARY KEY (ecosystem, package, version);

ALTER TABLE ONLY public.reference_sumdb_state
    ADD CONSTRAINT reference_sumdb_state_pkey PRIMARY KEY (name);

ALTER TABLE ONLY public.reference_tier
    ADD CONSTRAINT reference_tier_pkey PRIMARY KEY (org_id);

CREATE INDEX advisories_aliases_idx ON public.advisories USING gin (aliases);

CREATE INDEX advisory_affected_package_idx ON public.advisory_affected USING btree (ecosystem, package);

CREATE INDEX code_blobs_created_idx ON public.code_blobs USING btree (created_at);

CREATE INDEX code_callback_summaries_graph_idx ON public.code_callback_summaries USING btree (graph_id);

CREATE INDEX code_edge_vias_graph_idx ON public.code_edge_vias USING btree (graph_id);

CREATE INDEX code_edges_dst_idx ON ONLY public.code_edges USING btree (dst);

CREATE INDEX code_edges_graph_origin_idx ON ONLY public.code_edges USING btree (graph_id, origin_path);

CREATE INDEX code_edges_reference_dst_idx ON public.code_edges_reference USING btree (dst);

CREATE INDEX code_edges_reference_graph_id_origin_path_idx ON public.code_edges_reference USING btree (graph_id, origin_path);

CREATE INDEX code_edges_src_idx ON ONLY public.code_edges USING btree (src);

CREATE INDEX code_edges_reference_src_idx ON public.code_edges_reference USING btree (src);

CREATE INDEX code_edges_tenant_dst_idx ON public.code_edges_tenant USING btree (dst);

CREATE INDEX code_edges_tenant_graph_id_origin_path_idx ON public.code_edges_tenant USING btree (graph_id, origin_path);

CREATE INDEX code_edges_tenant_src_idx ON public.code_edges_tenant USING btree (src);

CREATE INDEX code_embeddings_nomic_embed_text_a4134b0e_hnsw ON public.code_node_embeddings USING hnsw (((embedding)::vector(768)) public.vector_cosine_ops) WHERE (model = 'nomic-embed-text'::text);

CREATE INDEX code_external_refs_bound_idx ON public.code_external_refs USING btree (bound_node) WHERE (bound_node IS NOT NULL);

CREATE INDEX code_external_refs_graph_origin_idx ON public.code_external_refs USING btree (graph_id, origin_path);

CREATE UNIQUE INDEX code_external_refs_identity_idx ON public.code_external_refs USING btree (graph_id, src, kind, ecosystem, package, target_key, bound_node) NULLS NOT DISTINCT;

CREATE INDEX code_external_refs_resolved_idx ON public.code_external_refs USING btree (resolved_node) WHERE (resolved_node IS NOT NULL);

CREATE INDEX code_external_refs_src_idx ON public.code_external_refs USING btree (src);

CREATE INDEX code_external_refs_target_idx ON public.code_external_refs USING btree (ecosystem, package, version);

CREATE INDEX code_external_refs_unresolved_idx ON public.code_external_refs USING btree (ecosystem, package, version) WHERE ((resolved_node IS NULL) AND (resolve_attempted_at IS NULL));

CREATE INDEX code_finding_uploads_branch_idx ON public.code_finding_uploads USING btree (repo_id, ref, tool, id);

CREATE UNIQUE INDEX code_findings_key_idx ON public.code_findings USING btree (repo_id, ref, tool, fingerprint);

CREATE INDEX code_findings_path_idx ON public.code_findings USING btree (repo_id, ref, path);

CREATE INDEX code_graph_commits_graph_idx ON public.code_graph_commits USING btree (graph_id, ingested_at DESC);

CREATE INDEX code_graph_commits_version_idx ON public.code_graph_commits USING btree (graph_id, state_version) WHERE (state_version IS NOT NULL);

CREATE INDEX code_graphs_analytics_due_idx ON public.code_graphs USING btree (updated_at) WHERE analytics_due;

CREATE INDEX code_node_embeddings_model_graph_idx ON public.code_node_embeddings USING btree (model, graph_id);

CREATE INDEX code_node_embeddings_updated_idx ON public.code_node_embeddings USING btree (model, graph_id, updated_at);

CREATE INDEX code_nodes_blob_idx ON ONLY public.code_nodes USING btree (((attrs ->> 'blob'::text))) WHERE ((kind = 'file'::text) AND (attrs ? 'blob'::text));

CREATE INDEX code_nodes_dependency_idx ON ONLY public.code_nodes USING btree (name) WHERE (kind = 'dependency'::text);

CREATE INDEX code_nodes_graph_community_idx ON ONLY public.code_nodes USING btree (graph_id, community) WHERE (community IS NOT NULL);

CREATE INDEX code_nodes_graph_file_idx ON ONLY public.code_nodes USING btree (graph_id, file_path);

CREATE INDEX code_nodes_graph_name_idx ON ONLY public.code_nodes USING btree (graph_id, lower(name));

CREATE INDEX code_nodes_reference_expr_idx ON public.code_nodes_reference USING btree (((attrs ->> 'blob'::text))) WHERE ((kind = 'file'::text) AND (attrs ? 'blob'::text));

CREATE INDEX code_nodes_reference_graph_id_community_idx ON public.code_nodes_reference USING btree (graph_id, community) WHERE (community IS NOT NULL);

CREATE INDEX code_nodes_reference_graph_id_file_path_idx ON public.code_nodes_reference USING btree (graph_id, file_path);

CREATE INDEX code_nodes_reference_graph_id_lower_idx ON public.code_nodes_reference USING btree (graph_id, lower(name));

CREATE INDEX code_nodes_reference_name_idx ON public.code_nodes_reference USING btree (name) WHERE (kind = 'dependency'::text);

CREATE INDEX code_nodes_tenant_expr_idx ON public.code_nodes_tenant USING btree (((attrs ->> 'blob'::text))) WHERE ((kind = 'file'::text) AND (attrs ? 'blob'::text));

CREATE INDEX code_nodes_tenant_graph_id_community_idx ON public.code_nodes_tenant USING btree (graph_id, community) WHERE (community IS NOT NULL);

CREATE INDEX code_nodes_tenant_graph_id_file_path_idx ON public.code_nodes_tenant USING btree (graph_id, file_path);

CREATE INDEX code_nodes_tenant_graph_id_lower_idx ON public.code_nodes_tenant USING btree (graph_id, lower(name));

CREATE INDEX code_nodes_tenant_name_idx ON public.code_nodes_tenant USING btree (name) WHERE (kind = 'dependency'::text);

CREATE INDEX code_text_blobs_trgm ON public.code_text_blobs USING gin (content public.gin_trgm_ops);

CREATE INDEX code_text_files_blob ON public.code_text_files USING btree (sha256);

CREATE INDEX issue_embeddings_model_repo_idx ON public.issue_embeddings USING btree (model, repo_id);

CREATE INDEX issue_embeddings_nomic_embed_text_a4134b0e_hnsw ON public.issue_embeddings USING hnsw (((embedding)::vector(768)) public.vector_cosine_ops) WHERE (model = 'nomic-embed-text'::text);

CREATE INDEX jobs_dead_idx ON public.jobs USING btree (kind, updated_at) WHERE (status = 'dead'::text);

CREATE INDEX jobs_ready_idx ON public.jobs USING btree (kind, run_after) WHERE (status = 'pending'::text);

CREATE INDEX jobs_running_idx ON public.jobs USING btree (locked_at) WHERE (status = 'running'::text);

CREATE UNIQUE INDEX reference_tier_singleton_idx ON public.reference_tier USING btree ((true));

ALTER INDEX public.code_edges_dst_idx ATTACH PARTITION public.code_edges_reference_dst_idx;

ALTER INDEX public.code_edges_graph_origin_idx ATTACH PARTITION public.code_edges_reference_graph_id_origin_path_idx;

ALTER INDEX public.code_edges_graph_id_src_dst_kind_key ATTACH PARTITION public.code_edges_reference_graph_id_src_dst_kind_reference_key;

ALTER INDEX public.code_edges_id_reference_key ATTACH PARTITION public.code_edges_reference_id_reference_key;

ALTER INDEX public.code_edges_src_idx ATTACH PARTITION public.code_edges_reference_src_idx;

ALTER INDEX public.code_edges_dst_idx ATTACH PARTITION public.code_edges_tenant_dst_idx;

ALTER INDEX public.code_edges_graph_origin_idx ATTACH PARTITION public.code_edges_tenant_graph_id_origin_path_idx;

ALTER INDEX public.code_edges_graph_id_src_dst_kind_key ATTACH PARTITION public.code_edges_tenant_graph_id_src_dst_kind_reference_key;

ALTER INDEX public.code_edges_id_reference_key ATTACH PARTITION public.code_edges_tenant_id_reference_key;

ALTER INDEX public.code_edges_src_idx ATTACH PARTITION public.code_edges_tenant_src_idx;

ALTER INDEX public.code_nodes_blob_idx ATTACH PARTITION public.code_nodes_reference_expr_idx;

ALTER INDEX public.code_nodes_graph_community_idx ATTACH PARTITION public.code_nodes_reference_graph_id_community_idx;

ALTER INDEX public.code_nodes_graph_file_idx ATTACH PARTITION public.code_nodes_reference_graph_id_file_path_idx;

ALTER INDEX public.code_nodes_graph_id_key_key ATTACH PARTITION public.code_nodes_reference_graph_id_key_reference_key;

ALTER INDEX public.code_nodes_graph_name_idx ATTACH PARTITION public.code_nodes_reference_graph_id_lower_idx;

ALTER INDEX public.code_nodes_id_graph_scope_key ATTACH PARTITION public.code_nodes_reference_id_graph_id_scope_id_reference_key;

ALTER INDEX public.code_nodes_id_reference_key ATTACH PARTITION public.code_nodes_reference_id_reference_key;

ALTER INDEX public.code_nodes_dependency_idx ATTACH PARTITION public.code_nodes_reference_name_idx;

ALTER INDEX public.code_nodes_blob_idx ATTACH PARTITION public.code_nodes_tenant_expr_idx;

ALTER INDEX public.code_nodes_graph_community_idx ATTACH PARTITION public.code_nodes_tenant_graph_id_community_idx;

ALTER INDEX public.code_nodes_graph_file_idx ATTACH PARTITION public.code_nodes_tenant_graph_id_file_path_idx;

ALTER INDEX public.code_nodes_graph_id_key_key ATTACH PARTITION public.code_nodes_tenant_graph_id_key_reference_key;

ALTER INDEX public.code_nodes_graph_name_idx ATTACH PARTITION public.code_nodes_tenant_graph_id_lower_idx;

ALTER INDEX public.code_nodes_id_graph_scope_key ATTACH PARTITION public.code_nodes_tenant_id_graph_id_scope_id_reference_key;

ALTER INDEX public.code_nodes_id_reference_key ATTACH PARTITION public.code_nodes_tenant_id_reference_key;

ALTER INDEX public.code_nodes_dependency_idx ATTACH PARTITION public.code_nodes_tenant_name_idx;

CREATE TRIGGER code_edge_vias_check BEFORE INSERT OR UPDATE ON public.code_edge_vias FOR EACH ROW EXECUTE FUNCTION public.cb_code_edge_vias_check();

CREATE TRIGGER code_edges_partition_check BEFORE INSERT OR UPDATE OF org_id, reference ON public.code_edges FOR EACH ROW EXECUTE FUNCTION public.cb_code_partition_check();

CREATE TRIGGER code_edges_same_graph BEFORE INSERT OR UPDATE OF src, dst, graph_id ON public.code_edges FOR EACH ROW EXECUTE FUNCTION public.cb_code_edges_same_graph();

CREATE TRIGGER code_external_refs_resolved_public BEFORE INSERT OR UPDATE OF resolved_node, resolved_provenance ON public.code_external_refs FOR EACH ROW EXECUTE FUNCTION public.cb_code_external_refs_resolved_public();

CREATE TRIGGER code_external_refs_same_graph BEFORE INSERT OR UPDATE OF src, graph_id, bound_node ON public.code_external_refs FOR EACH ROW EXECUTE FUNCTION public.cb_code_external_refs_same_graph();

CREATE TRIGGER code_finding_changes_append_only BEFORE UPDATE ON public.code_finding_changes FOR EACH ROW EXECUTE FUNCTION public.cb_reject_mutation();

CREATE TRIGGER code_finding_uploads_append_only BEFORE UPDATE ON public.code_finding_uploads FOR EACH ROW EXECUTE FUNCTION public.cb_reject_mutation();

CREATE TRIGGER code_findings_append_only BEFORE UPDATE ON public.code_findings FOR EACH ROW EXECUTE FUNCTION public.cb_reject_mutation();

CREATE TRIGGER code_graph_changes_append_only BEFORE DELETE OR UPDATE ON public.code_graph_changes FOR EACH ROW EXECUTE FUNCTION public.cb_code_graph_changes_guard();

CREATE TRIGGER code_graph_changes_no_truncate BEFORE TRUNCATE ON public.code_graph_changes FOR EACH STATEMENT EXECUTE FUNCTION public.cb_reject_mutation();

CREATE TRIGGER code_graph_commits_append_only BEFORE DELETE OR UPDATE ON public.code_graph_commits FOR EACH ROW EXECUTE FUNCTION public.cb_code_graph_commits_guard();

CREATE TRIGGER code_graph_commits_no_truncate BEFORE TRUNCATE ON public.code_graph_commits FOR EACH STATEMENT EXECUTE FUNCTION public.cb_reject_mutation();

CREATE TRIGGER code_node_embeddings_node BEFORE INSERT OR UPDATE OF node_id, graph_id, repo_id ON public.code_node_embeddings FOR EACH ROW EXECUTE FUNCTION public.cb_code_node_embeddings_node();

CREATE TRIGGER code_nodes_embeddings_cascade AFTER DELETE ON public.code_nodes FOR EACH ROW EXECUTE FUNCTION public.cb_code_node_embeddings_cascade();

CREATE TRIGGER code_nodes_partition_check BEFORE INSERT OR UPDATE OF org_id, reference ON public.code_nodes FOR EACH ROW EXECUTE FUNCTION public.cb_code_partition_check();

CREATE TRIGGER embedding_models_before_update BEFORE UPDATE ON public.embedding_models FOR EACH ROW EXECUTE FUNCTION public.cb_embedding_models_before_update();

CREATE TRIGGER reference_tier_append_only BEFORE DELETE OR UPDATE ON public.reference_tier FOR EACH ROW EXECUTE FUNCTION public.cb_reject_mutation();

CREATE TRIGGER reference_tier_check BEFORE INSERT ON public.reference_tier FOR EACH ROW EXECUTE FUNCTION public.cb_reference_tier_check();

CREATE TRIGGER reference_tier_no_truncate BEFORE TRUNCATE ON public.reference_tier FOR EACH STATEMENT EXECUTE FUNCTION public.cb_reject_mutation();

ALTER TABLE ONLY public.advisory_affected
    ADD CONSTRAINT advisory_affected_advisory_id_fkey FOREIGN KEY (advisory_id) REFERENCES public.advisories(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_blobs
    ADD CONSTRAINT code_blobs_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_callback_summaries
    ADD CONSTRAINT code_callback_summaries_func_node_fkey FOREIGN KEY (func_node) REFERENCES public.code_nodes_reference(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_callback_summaries
    ADD CONSTRAINT code_callback_summaries_graph_id_scope_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_callback_summaries
    ADD CONSTRAINT code_callback_summaries_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_callback_summaries
    ADD CONSTRAINT code_callback_summaries_slot_node_fkey FOREIGN KEY (slot_node) REFERENCES public.code_nodes_reference(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_edge_vias
    ADD CONSTRAINT code_edge_vias_edge_id_fkey FOREIGN KEY (edge_id, edge_reference) REFERENCES public.code_edges(id, reference) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_edge_vias
    ADD CONSTRAINT code_edge_vias_graph_id_scope_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_edge_vias
    ADD CONSTRAINT code_edge_vias_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_edge_vias
    ADD CONSTRAINT code_edge_vias_via_node_fkey FOREIGN KEY (via_node) REFERENCES public.code_nodes_reference(id) ON DELETE CASCADE;

ALTER TABLE public.code_edges
    ADD CONSTRAINT code_edges_graph_id_scope_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_edges_reference
    ADD CONSTRAINT code_edges_reference_dst_fkey FOREIGN KEY (dst) REFERENCES public.code_nodes_reference(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_edges_reference
    ADD CONSTRAINT code_edges_reference_src_fkey FOREIGN KEY (src) REFERENCES public.code_nodes_reference(id) ON DELETE CASCADE;

ALTER TABLE public.code_edges
    ADD CONSTRAINT code_edges_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_edges_tenant
    ADD CONSTRAINT code_edges_tenant_dst_fkey FOREIGN KEY (dst) REFERENCES public.code_nodes_tenant(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_edges_tenant
    ADD CONSTRAINT code_edges_tenant_src_fkey FOREIGN KEY (src) REFERENCES public.code_nodes_tenant(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_external_refs
    ADD CONSTRAINT code_external_refs_bound_node_fkey FOREIGN KEY (bound_node, src_reference) REFERENCES public.code_nodes(id, reference) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_external_refs
    ADD CONSTRAINT code_external_refs_graph_id_scope_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_external_refs
    ADD CONSTRAINT code_external_refs_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_external_refs
    ADD CONSTRAINT code_external_refs_resolved_node_fkey FOREIGN KEY (resolved_node) REFERENCES public.code_nodes_reference(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.code_external_refs
    ADD CONSTRAINT code_external_refs_src_fkey FOREIGN KEY (src, src_reference) REFERENCES public.code_nodes(id, reference) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_finding_changes
    ADD CONSTRAINT code_finding_changes_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_finding_changes
    ADD CONSTRAINT code_finding_changes_upload_id_fkey FOREIGN KEY (upload_id) REFERENCES public.code_finding_uploads(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_finding_uploads
    ADD CONSTRAINT code_finding_uploads_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_findings
    ADD CONSTRAINT code_findings_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_graph_changes
    ADD CONSTRAINT code_graph_changes_commit_id_graph_id_fkey FOREIGN KEY (commit_id, graph_id) REFERENCES public.code_graph_commits(id, graph_id);

ALTER TABLE ONLY public.code_graph_changes
    ADD CONSTRAINT code_graph_changes_graph_id_scope_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id);

ALTER TABLE ONLY public.code_graph_changes
    ADD CONSTRAINT code_graph_changes_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_graph_commits
    ADD CONSTRAINT code_graph_commits_graph_id_scope_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id);

ALTER TABLE ONLY public.code_graph_commits
    ADD CONSTRAINT code_graph_commits_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_graph_extractions
    ADD CONSTRAINT code_graph_extractions_graph_id_repo_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_graph_extractions
    ADD CONSTRAINT code_graph_extractions_repo_id_org_id_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_graph_layouts
    ADD CONSTRAINT code_graph_layouts_graph_id_scope_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_graph_layouts
    ADD CONSTRAINT code_graph_layouts_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_graph_reports
    ADD CONSTRAINT code_graph_reports_graph_id_scope_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_graph_reports
    ADD CONSTRAINT code_graph_reports_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_graphs
    ADD CONSTRAINT code_graphs_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_node_embeddings
    ADD CONSTRAINT code_node_embeddings_model_dimensions_fkey FOREIGN KEY (model, dimensions) REFERENCES public.embedding_models(name, dimensions);

ALTER TABLE ONLY public.code_node_embeddings
    ADD CONSTRAINT code_node_embeddings_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE public.code_nodes
    ADD CONSTRAINT code_nodes_graph_id_scope_id_fkey FOREIGN KEY (graph_id, repo_id) REFERENCES public.code_graphs(id, repo_id) ON DELETE CASCADE;

ALTER TABLE public.code_nodes
    ADD CONSTRAINT code_nodes_repo_org_fkey FOREIGN KEY (repo_id, org_id) REFERENCES public.code_repos(id, org_id);

ALTER TABLE ONLY public.code_text_files
    ADD CONSTRAINT code_text_files_repo_id_ref_fkey FOREIGN KEY (repo_id, ref) REFERENCES public.code_text_refs(repo_id, ref) ON DELETE CASCADE;

ALTER TABLE ONLY public.code_text_files
    ADD CONSTRAINT code_text_files_sha256_fkey FOREIGN KEY (sha256) REFERENCES public.code_text_blobs(sha256);

ALTER TABLE ONLY public.issue_embeddings
    ADD CONSTRAINT issue_embeddings_model_dimensions_fkey FOREIGN KEY (model, dimensions) REFERENCES public.embedding_models(name, dimensions);

ALTER TABLE public.advisories ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.advisory_affected ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.advisory_sources ENABLE ROW LEVEL SECURITY;

CREATE POLICY app_all ON public.code_graph_extractions TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))) WITH CHECK ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_delete ON public.code_edges FOR DELETE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_delete ON public.code_external_refs FOR DELETE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_delete ON public.code_finding_changes FOR DELETE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_delete ON public.code_finding_style FOR DELETE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_admin_repos() AS cb_admin_repos)::uuid[])));

CREATE POLICY app_delete ON public.code_finding_uploads FOR DELETE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_delete ON public.code_findings FOR DELETE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_delete ON public.code_nodes FOR DELETE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_delete ON public.org_private_modules FOR DELETE TO codeboard_app USING ((org_id = ANY (( SELECT public.cb_admin_orgs() AS cb_admin_orgs)::uuid[])));

CREATE POLICY app_insert ON public.code_blobs FOR INSERT TO codeboard_app WITH CHECK (((created_by = public.cb_principal()) AND (repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))));

CREATE POLICY app_insert ON public.code_edges FOR INSERT TO codeboard_app WITH CHECK (((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])) AND (kind <> 'semantically_similar_to'::text) AND (origin_path <> '.codeboard/through'::text)));

CREATE POLICY app_insert ON public.code_external_refs FOR INSERT TO codeboard_app WITH CHECK ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_insert ON public.code_finding_changes FOR INSERT TO codeboard_app WITH CHECK (((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])) AND (upload_id IN ( SELECT u.id
   FROM public.code_finding_uploads u
  WHERE ((u.repo_id = code_finding_changes.repo_id) AND (u.uploaded_by = public.cb_principal()))))));

CREATE POLICY app_insert ON public.code_finding_style FOR INSERT TO codeboard_app WITH CHECK (((enabled_by = public.cb_principal()) AND (repo_id = ANY (( SELECT public.cb_admin_repos() AS cb_admin_repos)::uuid[]))));

CREATE POLICY app_insert ON public.code_finding_uploads FOR INSERT TO codeboard_app WITH CHECK (((uploaded_by = public.cb_principal()) AND (repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))));

CREATE POLICY app_insert ON public.code_findings FOR INSERT TO codeboard_app WITH CHECK (((uploaded_by = public.cb_principal()) AND (repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))));

CREATE POLICY app_insert ON public.code_graph_changes FOR INSERT TO codeboard_app WITH CHECK (((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])) AND (EXISTS ( SELECT 1
   FROM public.code_graph_commits c
  WHERE ((c.id = code_graph_changes.commit_id) AND (c.ingested_by = public.cb_principal()) AND (c.ingested_at = now()))))));

CREATE POLICY app_insert ON public.code_graph_commits FOR INSERT TO codeboard_app WITH CHECK (((ingested_by = public.cb_principal()) AND (repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))));

CREATE POLICY app_insert ON public.code_graphs FOR INSERT TO codeboard_app WITH CHECK (((created_by = public.cb_principal()) AND (head_commit IS NULL) AND (state_version = 1) AND (repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))));

CREATE POLICY app_insert ON public.code_nodes FOR INSERT TO codeboard_app WITH CHECK ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_insert ON public.code_repos FOR INSERT TO codeboard_app WITH CHECK (((created_by = public.cb_principal()) AND (name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'::text) AND (id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])) AND (org_id = ANY (( SELECT public.cb_read_orgs() AS cb_read_orgs)::uuid[])) AND (org_id IS DISTINCT FROM public.cb_reference_org())));

CREATE POLICY app_insert ON public.org_private_modules FOR INSERT TO codeboard_app WITH CHECK (((updated_by = public.cb_principal()) AND (org_id = ANY (( SELECT public.cb_admin_orgs() AS cb_admin_orgs)::uuid[]))));

CREATE POLICY app_insert ON public.reference_requests FOR INSERT TO codeboard_app WITH CHECK ((public.cb_principal() IS NOT NULL));

CREATE POLICY app_insert_code ON public.jobs FOR INSERT TO codeboard_app WITH CHECK (((kind = 'embed_code'::text) AND (((payload ->> 'graph_id'::text))::uuid IN ( SELECT g.id
   FROM public.code_graphs g
  WHERE (g.repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))))));

CREATE POLICY app_select ON public.advisories FOR SELECT TO codeboard_app USING ((public.cb_principal() IS NOT NULL));

CREATE POLICY app_select ON public.advisory_affected FOR SELECT TO codeboard_app USING ((public.cb_principal() IS NOT NULL));

CREATE POLICY app_select ON public.advisory_sources FOR SELECT TO codeboard_app USING ((public.cb_principal() IS NOT NULL));

CREATE POLICY app_select ON public.code_blobs FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_edge_vias FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_edges FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_external_refs FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_finding_changes FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_select ON public.code_finding_style FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_finding_uploads FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_select ON public.code_findings FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_select ON public.code_graph_changes FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_graph_commits FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_graph_layouts FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_graph_reports FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_graphs FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_node_embeddings FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_nodes FOR SELECT TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.code_repos FOR SELECT TO codeboard_app USING ((id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[])));

CREATE POLICY app_select ON public.issue_embeddings FOR SELECT TO codeboard_app USING ((repo_id = ANY (public.cb_read_repos())));

CREATE POLICY app_select ON public.org_private_modules FOR SELECT TO codeboard_app USING ((org_id = ANY (( SELECT public.cb_read_orgs() AS cb_read_orgs)::uuid[])));

CREATE POLICY app_select ON public.reference_fetches FOR SELECT TO codeboard_app USING ((public.cb_principal() IS NOT NULL));

CREATE POLICY app_select ON public.reference_maven_boms FOR SELECT TO codeboard_app USING ((public.cb_principal() IS NOT NULL));

CREATE POLICY app_select_code ON public.jobs FOR SELECT TO codeboard_app USING (((kind = 'embed_code'::text) AND (((payload ->> 'graph_id'::text))::uuid IN ( SELECT g.id
   FROM public.code_graphs g
  WHERE (g.repo_id = ANY (( SELECT public.cb_read_repos() AS cb_read_repos)::uuid[]))))));

CREATE POLICY app_select_planning ON public.code_edges AS RESTRICTIVE FOR SELECT TO codeboard_app USING ((((origin_path <> '.hagane/planning'::text) OR (repo_id = ANY (( SELECT public.cb_planning_repos() AS cb_planning_repos)::uuid[]))) AND ((kind <> ALL (ARRAY['in_project'::text, 'in_iteration'::text])) OR (repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])) OR (EXISTS ( SELECT 1
   FROM public.code_nodes n
  WHERE (n.id = code_edges.dst))))));

CREATE POLICY app_select_planning ON public.code_nodes AS RESTRICTIVE FOR SELECT TO codeboard_app USING (((file_path <> '.hagane/planning'::text) OR ((repo_id = ANY (( SELECT public.cb_planning_repos() AS cb_planning_repos)::uuid[])) AND ((kind <> ALL (ARRAY['project'::text, 'iteration'::text])) OR (repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])) OR ((attrs ->> 'project_id'::text) = ANY ((( SELECT public.cb_read_projects() AS cb_read_projects))::text[]))))));

CREATE POLICY app_select_reference ON public.code_blobs FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_callback_summaries FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_edges FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_external_refs FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_graph_commits FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_graph_layouts FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_graph_reports FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_graphs FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_node_embeddings FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_nodes FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_select_reference ON public.code_repos FOR SELECT TO codeboard_app USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org
  WHERE (public.cb_principal() IS NOT NULL))));

CREATE POLICY app_update ON public.code_edges FOR UPDATE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))) WITH CHECK ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_update ON public.code_graphs FOR UPDATE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))) WITH CHECK ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_update ON public.code_nodes FOR UPDATE TO codeboard_app USING ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[]))) WITH CHECK ((repo_id = ANY (( SELECT public.cb_write_repos() AS cb_write_repos)::uuid[])));

CREATE POLICY app_update ON public.code_repos FOR UPDATE TO codeboard_app USING ((id = ANY (( SELECT public.cb_admin_repos() AS cb_admin_repos)::uuid[]))) WITH CHECK (((id = ANY (( SELECT public.cb_admin_repos() AS cb_admin_repos)::uuid[])) AND (org_id = ANY (( SELECT public.cb_read_orgs() AS cb_read_orgs)::uuid[])) AND (org_id IS DISTINCT FROM public.cb_reference_org())));

CREATE POLICY app_update ON public.org_private_modules FOR UPDATE TO codeboard_app USING ((org_id = ANY (( SELECT public.cb_admin_orgs() AS cb_admin_orgs)::uuid[]))) WITH CHECK (((updated_by = public.cb_principal()) AND (org_id = ANY (( SELECT public.cb_admin_orgs() AS cb_admin_orgs)::uuid[]))));

ALTER TABLE public.code_blobs ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_callback_summaries ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_edge_vias ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_edges ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_edges_reference ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_edges_tenant ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_external_refs ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_finding_changes ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_finding_style ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_finding_uploads ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_findings ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_graph_changes ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_graph_commits ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_graph_extractions ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_graph_layouts ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_graph_reports ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_graphs ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_node_embeddings ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_nodes ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_nodes_reference ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_nodes_tenant ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_repos ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_text_blobs ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_text_files ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.code_text_refs ENABLE ROW LEVEL SECURITY;

CREATE POLICY graph_all ON public.code_edge_vias TO codeboard_graph USING (true) WITH CHECK (true);

CREATE POLICY graph_all ON public.code_graph_layouts TO codeboard_graph USING (true) WITH CHECK (true);

CREATE POLICY graph_all ON public.code_graph_reports TO codeboard_graph USING (true) WITH CHECK (true);

CREATE POLICY graph_delete ON public.code_edges FOR DELETE TO codeboard_graph USING ((kind = 'semantically_similar_to'::text));

CREATE POLICY graph_delete_through ON public.code_edges FOR DELETE TO codeboard_graph USING ((origin_path = '.codeboard/through'::text));

CREATE POLICY graph_insert ON public.code_edges FOR INSERT TO codeboard_graph WITH CHECK (((kind = 'semantically_similar_to'::text) AND (provenance = 'inferred'::text)));

CREATE POLICY graph_insert_through ON public.code_edges FOR INSERT TO codeboard_graph WITH CHECK (((kind = 'calls'::text) AND (provenance = 'inferred'::text) AND (origin_path = '.codeboard/through'::text)));

CREATE POLICY graph_select ON public.code_callback_summaries FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_select ON public.code_edges FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_select ON public.code_edges_reference FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_select ON public.code_edges_tenant FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_select ON public.code_external_refs FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_select ON public.code_graphs FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_select ON public.code_node_embeddings FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_select ON public.code_nodes FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_select ON public.code_nodes_reference FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_select ON public.code_nodes_tenant FOR SELECT TO codeboard_graph USING (true);

CREATE POLICY graph_update ON public.code_graphs FOR UPDATE TO codeboard_graph USING (true) WITH CHECK (true);

CREATE POLICY graph_update ON public.code_nodes FOR UPDATE TO codeboard_graph USING (true) WITH CHECK (true);

ALTER TABLE public.issue_embedding_cursors ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.issue_embeddings ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.jobs ENABLE ROW LEVEL SECURITY;

CREATE POLICY operator_all ON public.advisories TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.advisory_affected TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.advisory_sources TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_blobs TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_callback_summaries TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_edge_vias TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_edges TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_edges_reference TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_edges_tenant TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_external_refs TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_finding_changes TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_finding_style TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_finding_uploads TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_findings TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_graph_changes TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_graph_commits TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_graph_extractions TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_graphs TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_nodes TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_nodes_reference TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_nodes_tenant TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_repos TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_text_blobs TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_text_files TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.code_text_refs TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.issue_embedding_cursors TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.issue_embeddings TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.jobs TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.org_private_modules TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.reference_fetches TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.reference_maven_boms TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.reference_requests TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.reference_sumdb_state TO codeboard_operator USING (true) WITH CHECK (true);

CREATE POLICY operator_all ON public.reference_tier TO codeboard_operator USING (true) WITH CHECK (true);

ALTER TABLE public.org_private_modules ENABLE ROW LEVEL SECURITY;

CREATE POLICY reference_all ON public.advisories TO codeboard_reference USING (true) WITH CHECK (true);

CREATE POLICY reference_all ON public.advisory_affected TO codeboard_reference USING (true) WITH CHECK (true);

CREATE POLICY reference_all ON public.advisory_sources TO codeboard_reference USING (true) WITH CHECK (true);

CREATE POLICY reference_all ON public.reference_fetches TO codeboard_reference USING (true) WITH CHECK (true);

CREATE POLICY reference_all ON public.reference_maven_boms TO codeboard_reference USING (true) WITH CHECK (true);

CREATE POLICY reference_all ON public.reference_requests TO codeboard_reference USING (true) WITH CHECK (true);

CREATE POLICY reference_all ON public.reference_sumdb_state TO codeboard_reference USING (true) WITH CHECK (true);

ALTER TABLE public.reference_fetches ENABLE ROW LEVEL SECURITY;

CREATE POLICY reference_insert_code ON public.jobs FOR INSERT TO codeboard_reference WITH CHECK (((kind = 'embed_code'::text) AND (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))));

ALTER TABLE public.reference_maven_boms ENABLE ROW LEVEL SECURITY;

CREATE POLICY reference_own ON public.code_blobs TO codeboard_reference USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))) WITH CHECK ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));

CREATE POLICY reference_own ON public.code_callback_summaries TO codeboard_reference USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))) WITH CHECK ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));

CREATE POLICY reference_own ON public.code_edges TO codeboard_reference USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))) WITH CHECK ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));

CREATE POLICY reference_own ON public.code_external_refs TO codeboard_reference USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))) WITH CHECK ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));

CREATE POLICY reference_own ON public.code_graph_changes TO codeboard_reference USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))) WITH CHECK ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));

CREATE POLICY reference_own ON public.code_graph_commits TO codeboard_reference USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))) WITH CHECK ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));

CREATE POLICY reference_own ON public.code_graphs TO codeboard_reference USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))) WITH CHECK ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));

CREATE POLICY reference_own ON public.code_nodes TO codeboard_reference USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))) WITH CHECK ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));

CREATE POLICY reference_own ON public.code_repos TO codeboard_reference USING ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))) WITH CHECK ((org_id = ( SELECT public.cb_reference_org() AS cb_reference_org)));

ALTER TABLE public.reference_requests ENABLE ROW LEVEL SECURITY;

CREATE POLICY reference_select ON public.org_private_modules FOR SELECT TO codeboard_reference USING (true);

CREATE POLICY reference_select ON public.reference_tier FOR SELECT TO codeboard_reference USING (true);

CREATE POLICY reference_select_code ON public.jobs FOR SELECT TO codeboard_reference USING (((kind = 'embed_code'::text) AND (org_id = ( SELECT public.cb_reference_org() AS cb_reference_org))));

ALTER TABLE public.reference_sumdb_state ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.reference_tier ENABLE ROW LEVEL SECURITY;

CREATE POLICY worker_all ON public.code_node_embeddings TO codeboard_worker USING (true) WITH CHECK (true);

CREATE POLICY worker_all ON public.issue_embedding_cursors TO codeboard_worker USING (true) WITH CHECK (true);

CREATE POLICY worker_all ON public.issue_embeddings TO codeboard_worker USING (true) WITH CHECK (true);

CREATE POLICY worker_all ON public.jobs TO codeboard_worker USING ((kind = 'embed_code'::text)) WITH CHECK ((kind = 'embed_code'::text));

CREATE POLICY worker_select ON public.code_graphs FOR SELECT TO codeboard_worker USING (true);

CREATE POLICY worker_select ON public.code_nodes FOR SELECT TO codeboard_worker USING (true);

GRANT USAGE ON SCHEMA graph TO codeboard_app;
GRANT ALL ON SCHEMA graph TO codeboard_graph;
GRANT USAGE ON SCHEMA graph TO codeboard_graph_reader;

REVOKE ALL ON FUNCTION public.cb_code_edge_vias_check() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_code_edges_same_graph() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_code_external_refs_resolved_public() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_code_external_refs_same_graph() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_code_graph_changes_guard() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_code_graph_commits_guard() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_code_node_embeddings_cascade() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_code_node_embeddings_node() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_code_partition_check() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_code_text_add(repo uuid, ref_ text, paths text[], contents text[]) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_code_text_add(repo uuid, ref_ text, paths text[], contents text[]) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_code_text_begin(repo uuid, ref_ text, commit_ text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_code_text_begin(repo uuid, ref_ text, commit_ text) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_code_text_drop(repo uuid, ref_ text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_code_text_drop(repo uuid, ref_ text) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_code_text_refs(repos uuid[], refs text[]) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_code_text_refs(repos uuid[], refs text[]) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_code_text_search(repos uuid[], refs text[], pattern text, is_regex boolean, case_sensitive boolean, path_prefix text, max_files integer) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_code_text_search(repos uuid[], refs text[], pattern text, is_regex boolean, case_sensitive boolean, path_prefix text, max_files integer) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_dependency_licences(ecosystems text[], packages text[], versions text[]) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_dependency_licences(ecosystems text[], packages text[], versions text[]) TO codeboard_app;
GRANT ALL ON FUNCTION public.cb_dependency_licences(ecosystems text[], packages text[], versions text[]) TO codeboard_graph;
GRANT ALL ON FUNCTION public.cb_dependency_licences(ecosystems text[], packages text[], versions text[]) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_drop_code_graph_layout(graph uuid) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_drop_code_graph_layout(graph uuid) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_drop_code_graph_report(graph uuid) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_drop_code_graph_report(graph uuid) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_gc_code_blobs(grace interval, max_rows integer) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_gc_code_blobs(grace interval, max_rows integer) TO codeboard_graph;
GRANT ALL ON FUNCTION public.cb_gc_code_blobs(grace interval, max_rows integer) TO codeboard_operator;

REVOKE ALL ON FUNCTION public.cb_graph_readable(graph uuid) FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_graph_shortest_path(graph uuid, src uuid, dst uuid, max_depth integer, edge_types text[]) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_graph_shortest_path(graph uuid, src uuid, dst uuid, max_depth integer, edge_types text[]) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_graph_stale(graph uuid) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_graph_stale(graph uuid) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_graph_traverse(graph uuid, seed uuid, max_depth integer, edge_types text[], direction text, max_rows integer) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_graph_traverse(graph uuid, seed uuid, max_depth integer, edge_types text[], direction text, max_rows integer) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_grep_graph_source(g uuid, pattern text, is_regex boolean, case_sensitive boolean, path_prefix text, max_files integer) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_grep_graph_source(g uuid, pattern text, is_regex boolean, case_sensitive boolean, path_prefix text, max_files integer) TO codeboard_app;

GRANT ALL ON FUNCTION public.cb_principal() TO codeboard_graph_reader;

REVOKE ALL ON FUNCTION public.cb_prune_code_graph_changes(max_rows integer) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_prune_code_graph_changes(max_rows integer) TO codeboard_graph;
GRANT ALL ON FUNCTION public.cb_prune_code_graph_changes(max_rows integer) TO codeboard_operator;

REVOKE ALL ON FUNCTION public.cb_purge_org(oid uuid) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_purge_org(oid uuid) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_purge_repo(rid uuid) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_purge_repo(rid uuid) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_reference_bom_fill() FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_bom_fill() TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_fetching() FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_fetching() TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_mark(eco text, pkg text, ver text, attempted boolean) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_mark(eco text, pkg text, ver text, attempted boolean) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_missed(eco text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_missed(eco text) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_missed_targets(eco text, pkg text, ver text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_missed_targets(eco text, pkg text, ver text) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_needed(eco text, pkg text, ver text) FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_reference_org() FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_org() TO codeboard_app;
GRANT ALL ON FUNCTION public.cb_reference_org() TO codeboard_reference;
GRANT ALL ON FUNCTION public.cb_reference_org() TO codeboard_graph;
GRANT ALL ON FUNCTION public.cb_reference_org() TO codeboard_operator;
GRANT ALL ON FUNCTION public.cb_reference_org() TO codeboard_graph_reader;

REVOKE ALL ON FUNCTION public.cb_reference_prune(idle interval, lim integer) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_prune(idle interval, lim integer) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_reached() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_reference_repoint(graph_id uuid, eco text, pkg text, ver text, targets text[], nodes uuid[]) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_repoint(graph_id uuid, eco text, pkg text, ver text, targets text[], nodes uuid[]) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_resolvable(eco text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_resolvable(eco text) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_resolvable_go() FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_resolvable_go() TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_resolve(graph_id uuid, eco text, pkg text, ver text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_resolve(graph_id uuid, eco text, pkg text, ver text) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_resolve_map(graph_id uuid, eco text, pkg text, ver text, targets text[], nodes uuid[]) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_resolve_map(graph_id uuid, eco text, pkg text, ver text, targets text[], nodes uuid[]) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_siblings(eco text, pkg text, ver text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_siblings(eco text, pkg text, ver text) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_stale(extractor text, lim integer) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_stale(extractor text, lim integer) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_targets(eco text, pkg text, ver text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_targets(eco text, pkg text, ver text) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_tier_check() FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_reference_touch(graph_id uuid) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_touch(graph_id uuid) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_wanted(eco text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_wanted(eco text) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_wanted_boms() FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_wanted_boms() TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_wanted_go() FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_wanted_go() TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_wanted_go_via() FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_wanted_go_via() TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_reference_wanted_via(eco text) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_reference_wanted_via(eco text) TO codeboard_reference;

REVOKE ALL ON FUNCTION public.cb_resolved_changes_through(graph_id uuid, kind text, bound_node uuid, resolved_node uuid) FROM PUBLIC;

REVOKE ALL ON FUNCTION public.cb_restore_graphs() FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_restore_graphs() TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_restore_point(name_ text, OUT lsn text, OUT timeline integer, OUT wal_file text, OUT created_at timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_restore_point(name_ text, OUT lsn text, OUT timeline integer, OUT wal_file text, OUT created_at timestamptz) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_tenant_repos(after uuid, lim integer) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_tenant_repos(after uuid, lim integer) TO codeboard_app;

REVOKE ALL ON FUNCTION public.cb_wal_archive(OUT archiving boolean, OUT last_archived_wal text, OUT last_archived_at timestamptz, OUT archive_failed bigint, OUT current_wal_file text, OUT now_ timestamptz) FROM PUBLIC;
GRANT ALL ON FUNCTION public.cb_wal_archive(OUT archiving boolean, OUT last_archived_wal text, OUT last_archived_at timestamptz, OUT archive_failed bigint, OUT current_wal_file text, OUT now_ timestamptz) TO codeboard_app;

GRANT SELECT ON TABLE graph._graph_grants TO codeboard_graph_reader;
GRANT SELECT ON TABLE graph._graph_grants TO codeboard_graph;

GRANT SELECT ON TABLE graph._graph_quotas TO codeboard_graph_reader;
GRANT SELECT ON TABLE graph._graph_quotas TO codeboard_graph;

GRANT SELECT ON TABLE graph._graphs TO codeboard_app;
GRANT SELECT ON TABLE graph._graphs TO codeboard_graph;
GRANT SELECT ON TABLE graph._graphs TO codeboard_graph_reader;

GRANT UPDATE(updated_at) ON TABLE graph._graphs TO codeboard_graph;

GRANT UPDATE(sync_log_pruned_before_id) ON TABLE graph._graphs TO codeboard_graph;

GRANT SELECT ON TABLE graph._projection_generations TO codeboard_graph;
GRANT SELECT ON TABLE graph._projection_generations TO codeboard_graph_reader;

GRANT SELECT ON TABLE graph._projection_heads TO codeboard_graph;
GRANT SELECT ON TABLE graph._projection_heads TO codeboard_graph_reader;

GRANT SELECT ON TABLE graph._registered_edges TO codeboard_graph;

GRANT SELECT ON TABLE graph._registered_tables TO codeboard_graph;

GRANT SELECT ON TABLE graph._sync_buffer TO codeboard_app;
GRANT SELECT ON TABLE graph._sync_buffer TO codeboard_graph_reader;

GRANT SELECT ON TABLE graph._sync_log TO codeboard_app;
GRANT SELECT,DELETE ON TABLE graph._sync_log TO codeboard_graph;
GRANT SELECT ON TABLE graph._sync_log TO codeboard_graph_reader;

GRANT SELECT ON TABLE graph._sync_watermarks TO codeboard_graph;
GRANT SELECT ON TABLE graph._sync_watermarks TO codeboard_graph_reader;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.advisories TO codeboard_reference;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.advisories TO codeboard_operator;
GRANT SELECT ON TABLE public.advisories TO codeboard_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.advisory_affected TO codeboard_reference;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.advisory_affected TO codeboard_operator;
GRANT SELECT ON TABLE public.advisory_affected TO codeboard_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.advisory_sources TO codeboard_reference;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.advisory_sources TO codeboard_operator;
GRANT SELECT ON TABLE public.advisory_sources TO codeboard_app;

GRANT SELECT,INSERT ON TABLE public.code_blobs TO codeboard_app;
GRANT SELECT,INSERT,DELETE ON TABLE public.code_blobs TO codeboard_operator;
GRANT SELECT,INSERT,DELETE ON TABLE public.code_blobs TO codeboard_reference;

GRANT SELECT,INSERT,DELETE ON TABLE public.code_callback_summaries TO codeboard_reference;
GRANT SELECT ON TABLE public.code_callback_summaries TO codeboard_app;
GRANT SELECT ON TABLE public.code_callback_summaries TO codeboard_graph;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_callback_summaries TO codeboard_operator;

GRANT SELECT ON TABLE public.code_change_log_settings TO codeboard_app;
GRANT SELECT ON TABLE public.code_change_log_settings TO codeboard_graph;
GRANT SELECT,UPDATE ON TABLE public.code_change_log_settings TO codeboard_operator;

GRANT SELECT ON TABLE public.code_edge_vias TO codeboard_app;
GRANT SELECT,INSERT,DELETE ON TABLE public.code_edge_vias TO codeboard_graph;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_edge_vias TO codeboard_operator;

GRANT SELECT,INSERT,DELETE ON TABLE public.code_edges TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_edges TO codeboard_operator;
GRANT SELECT,INSERT,DELETE ON TABLE public.code_edges TO codeboard_graph;
GRANT SELECT,INSERT,DELETE ON TABLE public.code_edges TO codeboard_reference;

GRANT UPDATE(provenance) ON TABLE public.code_edges TO codeboard_app;
GRANT UPDATE(provenance) ON TABLE public.code_edges TO codeboard_reference;

GRANT UPDATE(confidence) ON TABLE public.code_edges TO codeboard_app;
GRANT UPDATE(confidence) ON TABLE public.code_edges TO codeboard_reference;

GRANT UPDATE(origin_path) ON TABLE public.code_edges TO codeboard_app;
GRANT UPDATE(origin_path) ON TABLE public.code_edges TO codeboard_reference;

GRANT UPDATE(line) ON TABLE public.code_edges TO codeboard_app;
GRANT UPDATE(line) ON TABLE public.code_edges TO codeboard_reference;

GRANT SELECT ON TABLE public.code_edges_reference TO codeboard_graph;
GRANT SELECT ON TABLE public.code_edges_reference TO codeboard_graph_reader;
GRANT SELECT ON TABLE public.code_edges_reference TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_edges_reference TO codeboard_operator;

GRANT SELECT ON TABLE public.code_edges_tenant TO codeboard_graph;
GRANT SELECT ON TABLE public.code_edges_tenant TO codeboard_graph_reader;
GRANT SELECT ON TABLE public.code_edges_tenant TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_edges_tenant TO codeboard_operator;

GRANT SELECT,DELETE ON TABLE public.code_external_refs TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_external_refs TO codeboard_operator;
GRANT SELECT,DELETE ON TABLE public.code_external_refs TO codeboard_reference;
GRANT SELECT ON TABLE public.code_external_refs TO codeboard_graph;

GRANT INSERT(org_id) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(org_id) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(repo_id) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(repo_id) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(graph_id) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(graph_id) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(src) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(src) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(kind) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(kind) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(ecosystem) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(ecosystem) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(package) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(package) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(version) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(version) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(target_key) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(target_key) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(origin_path) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(origin_path) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(line) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(line) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(bound_node) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(bound_node) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT INSERT(src_reference) ON TABLE public.code_external_refs TO codeboard_app;
GRANT INSERT(src_reference) ON TABLE public.code_external_refs TO codeboard_reference;

GRANT SELECT,INSERT,DELETE ON TABLE public.code_finding_changes TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_finding_changes TO codeboard_operator;

GRANT SELECT,INSERT,DELETE ON TABLE public.code_finding_style TO codeboard_app;
GRANT SELECT,INSERT,DELETE ON TABLE public.code_finding_style TO codeboard_operator;

GRANT SELECT,INSERT,DELETE ON TABLE public.code_finding_uploads TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_finding_uploads TO codeboard_operator;

GRANT SELECT,INSERT,DELETE ON TABLE public.code_findings TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_findings TO codeboard_operator;

GRANT SELECT,INSERT ON TABLE public.code_graph_changes TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_graph_changes TO codeboard_operator;
GRANT SELECT,INSERT ON TABLE public.code_graph_changes TO codeboard_reference;

GRANT SELECT,INSERT ON TABLE public.code_graph_commits TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_graph_commits TO codeboard_operator;
GRANT SELECT,INSERT ON TABLE public.code_graph_commits TO codeboard_reference;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_graph_extractions TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_graph_extractions TO codeboard_operator;

GRANT SELECT ON TABLE public.code_graph_layouts TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_graph_layouts TO codeboard_graph;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_graph_layouts TO codeboard_operator;

GRANT SELECT ON TABLE public.code_graph_projections TO codeboard_graph;
GRANT SELECT ON TABLE public.code_graph_projections TO codeboard_graph_reader;

GRANT UPDATE(sync_watermark) ON TABLE public.code_graph_projections TO codeboard_graph;

GRANT UPDATE(maintained_at) ON TABLE public.code_graph_projections TO codeboard_graph;

GRANT SELECT ON TABLE public.code_graph_reports TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_graph_reports TO codeboard_graph;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_graph_reports TO codeboard_operator;

GRANT SELECT,INSERT ON TABLE public.code_graphs TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_graphs TO codeboard_operator;
GRANT SELECT,INSERT ON TABLE public.code_graphs TO codeboard_reference;
GRANT SELECT ON TABLE public.code_graphs TO codeboard_graph_reader;

GRANT SELECT(id) ON TABLE public.code_graphs TO codeboard_graph;
GRANT SELECT(id) ON TABLE public.code_graphs TO codeboard_worker;

GRANT SELECT(org_id) ON TABLE public.code_graphs TO codeboard_worker;
GRANT SELECT(org_id) ON TABLE public.code_graphs TO codeboard_graph;

GRANT SELECT(repo_id) ON TABLE public.code_graphs TO codeboard_worker;
GRANT SELECT(repo_id) ON TABLE public.code_graphs TO codeboard_graph;

GRANT UPDATE(head_commit) ON TABLE public.code_graphs TO codeboard_app;
GRANT UPDATE(head_commit) ON TABLE public.code_graphs TO codeboard_reference;
GRANT SELECT(head_commit) ON TABLE public.code_graphs TO codeboard_graph;

GRANT UPDATE(extractor) ON TABLE public.code_graphs TO codeboard_app;
GRANT UPDATE(extractor) ON TABLE public.code_graphs TO codeboard_reference;

GRANT UPDATE(state_version) ON TABLE public.code_graphs TO codeboard_app;
GRANT SELECT(state_version) ON TABLE public.code_graphs TO codeboard_worker;
GRANT UPDATE(state_version) ON TABLE public.code_graphs TO codeboard_reference;
GRANT SELECT(state_version) ON TABLE public.code_graphs TO codeboard_graph;

GRANT UPDATE(analytics_due) ON TABLE public.code_graphs TO codeboard_app;
GRANT SELECT(analytics_due),UPDATE(analytics_due) ON TABLE public.code_graphs TO codeboard_graph;
GRANT UPDATE(analytics_due) ON TABLE public.code_graphs TO codeboard_reference;

GRANT UPDATE(updated_at) ON TABLE public.code_graphs TO codeboard_app;
GRANT SELECT(updated_at) ON TABLE public.code_graphs TO codeboard_graph;
GRANT UPDATE(updated_at) ON TABLE public.code_graphs TO codeboard_reference;

GRANT SELECT(similarity_at),UPDATE(similarity_at) ON TABLE public.code_graphs TO codeboard_graph;

GRANT SELECT ON TABLE public.code_node_embeddings TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_node_embeddings TO codeboard_worker;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_node_embeddings TO codeboard_operator;

GRANT SELECT(node_id) ON TABLE public.code_node_embeddings TO codeboard_graph;

GRANT SELECT(graph_id) ON TABLE public.code_node_embeddings TO codeboard_graph;

GRANT SELECT(model) ON TABLE public.code_node_embeddings TO codeboard_graph;

GRANT SELECT(embedding) ON TABLE public.code_node_embeddings TO codeboard_graph;

GRANT SELECT(updated_at) ON TABLE public.code_node_embeddings TO codeboard_graph;

GRANT SELECT,INSERT,DELETE ON TABLE public.code_nodes TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_nodes TO codeboard_operator;
GRANT SELECT ON TABLE public.code_nodes TO codeboard_graph;
GRANT SELECT,INSERT,DELETE ON TABLE public.code_nodes TO codeboard_reference;
GRANT SELECT ON TABLE public.code_nodes TO codeboard_graph_reader;

GRANT SELECT(id) ON TABLE public.code_nodes TO codeboard_worker;

GRANT SELECT(org_id) ON TABLE public.code_nodes TO codeboard_worker;

GRANT SELECT(repo_id) ON TABLE public.code_nodes TO codeboard_worker;

GRANT SELECT(graph_id) ON TABLE public.code_nodes TO codeboard_worker;

GRANT SELECT(kind) ON TABLE public.code_nodes TO codeboard_worker;
GRANT UPDATE(kind) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(kind) ON TABLE public.code_nodes TO codeboard_reference;

GRANT SELECT(name) ON TABLE public.code_nodes TO codeboard_worker;
GRANT UPDATE(name) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(name) ON TABLE public.code_nodes TO codeboard_reference;

GRANT SELECT(qualified_name) ON TABLE public.code_nodes TO codeboard_worker;
GRANT UPDATE(qualified_name) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(qualified_name) ON TABLE public.code_nodes TO codeboard_reference;

GRANT SELECT(file_path) ON TABLE public.code_nodes TO codeboard_worker;
GRANT UPDATE(file_path) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(file_path) ON TABLE public.code_nodes TO codeboard_reference;

GRANT UPDATE(language) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(language) ON TABLE public.code_nodes TO codeboard_reference;

GRANT UPDATE(start_line) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(start_line) ON TABLE public.code_nodes TO codeboard_reference;

GRANT UPDATE(end_line) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(end_line) ON TABLE public.code_nodes TO codeboard_reference;

GRANT SELECT(signature) ON TABLE public.code_nodes TO codeboard_worker;
GRANT UPDATE(signature) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(signature) ON TABLE public.code_nodes TO codeboard_reference;

GRANT SELECT(summary) ON TABLE public.code_nodes TO codeboard_worker;
GRANT UPDATE(summary) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(summary) ON TABLE public.code_nodes TO codeboard_reference;

GRANT UPDATE(attrs) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(attrs) ON TABLE public.code_nodes TO codeboard_reference;

GRANT UPDATE(community) ON TABLE public.code_nodes TO codeboard_graph;

GRANT UPDATE(degree) ON TABLE public.code_nodes TO codeboard_graph;

GRANT UPDATE(hub_score) ON TABLE public.code_nodes TO codeboard_graph;

GRANT UPDATE(updated_at) ON TABLE public.code_nodes TO codeboard_app;
GRANT UPDATE(updated_at) ON TABLE public.code_nodes TO codeboard_reference;

GRANT SELECT ON TABLE public.code_nodes_reference TO codeboard_graph;
GRANT SELECT ON TABLE public.code_nodes_reference TO codeboard_graph_reader;
GRANT SELECT ON TABLE public.code_nodes_reference TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_nodes_reference TO codeboard_operator;

GRANT SELECT ON TABLE public.code_nodes_tenant TO codeboard_graph;
GRANT SELECT ON TABLE public.code_nodes_tenant TO codeboard_graph_reader;
GRANT SELECT ON TABLE public.code_nodes_tenant TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_nodes_tenant TO codeboard_operator;

GRANT SELECT,INSERT ON TABLE public.code_repos TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_repos TO codeboard_operator;
GRANT SELECT,INSERT ON TABLE public.code_repos TO codeboard_reference;

GRANT UPDATE(fetch_dependencies) ON TABLE public.code_repos TO codeboard_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_text_blobs TO codeboard_operator;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_text_files TO codeboard_operator;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.code_text_refs TO codeboard_operator;

GRANT SELECT ON TABLE public.embedding_models TO codeboard_app;
GRANT SELECT ON TABLE public.embedding_models TO codeboard_worker;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.embedding_models TO codeboard_operator;
GRANT SELECT ON TABLE public.embedding_models TO codeboard_reference;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.issue_embedding_cursors TO codeboard_worker;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.issue_embedding_cursors TO codeboard_operator;

GRANT SELECT ON TABLE public.issue_embeddings TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.issue_embeddings TO codeboard_worker;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.issue_embeddings TO codeboard_operator;

GRANT INSERT ON TABLE public.jobs TO codeboard_app;
GRANT SELECT,INSERT,UPDATE ON TABLE public.jobs TO codeboard_worker;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.jobs TO codeboard_operator;
GRANT INSERT ON TABLE public.jobs TO codeboard_reference;

GRANT SELECT(dedupe_key) ON TABLE public.jobs TO codeboard_app;
GRANT SELECT(dedupe_key) ON TABLE public.jobs TO codeboard_reference;

GRANT USAGE ON SEQUENCE public.jobs_id_seq TO codeboard_app;
GRANT USAGE ON SEQUENCE public.jobs_id_seq TO codeboard_worker;
GRANT USAGE ON SEQUENCE public.jobs_id_seq TO codeboard_operator;

GRANT SELECT,INSERT,DELETE ON TABLE public.org_private_modules TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.org_private_modules TO codeboard_operator;

GRANT SELECT(org_id) ON TABLE public.org_private_modules TO codeboard_reference;

GRANT UPDATE(patterns) ON TABLE public.org_private_modules TO codeboard_app;
GRANT SELECT(patterns) ON TABLE public.org_private_modules TO codeboard_reference;

GRANT UPDATE(updated_by) ON TABLE public.org_private_modules TO codeboard_app;

GRANT UPDATE(updated_at) ON TABLE public.org_private_modules TO codeboard_app;

GRANT SELECT,INSERT,UPDATE ON TABLE public.reference_fetches TO codeboard_reference;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.reference_fetches TO codeboard_operator;

GRANT SELECT(ecosystem) ON TABLE public.reference_fetches TO codeboard_app;

GRANT SELECT(package) ON TABLE public.reference_fetches TO codeboard_app;

GRANT SELECT(version) ON TABLE public.reference_fetches TO codeboard_app;

GRANT SELECT(status) ON TABLE public.reference_fetches TO codeboard_app;

GRANT SELECT(last_error) ON TABLE public.reference_fetches TO codeboard_app;

GRANT SELECT(next_attempt_at) ON TABLE public.reference_fetches TO codeboard_app;

GRANT SELECT,INSERT,DELETE ON TABLE public.reference_maven_boms TO codeboard_reference;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.reference_maven_boms TO codeboard_operator;
GRANT SELECT ON TABLE public.reference_maven_boms TO codeboard_app;

GRANT SELECT,DELETE ON TABLE public.reference_requests TO codeboard_reference;
GRANT SELECT,INSERT,DELETE ON TABLE public.reference_requests TO codeboard_operator;

GRANT INSERT(ecosystem) ON TABLE public.reference_requests TO codeboard_app;

GRANT INSERT(package) ON TABLE public.reference_requests TO codeboard_app;

GRANT INSERT(version) ON TABLE public.reference_requests TO codeboard_app;

GRANT INSERT(dirs) ON TABLE public.reference_requests TO codeboard_app;

GRANT SELECT,INSERT,UPDATE ON TABLE public.reference_sumdb_state TO codeboard_reference;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE public.reference_sumdb_state TO codeboard_operator;

GRANT SELECT,INSERT ON TABLE public.reference_tier TO codeboard_operator;
GRANT SELECT ON TABLE public.reference_tier TO codeboard_reference;

-- Schema public: only its owner may grant on it; PostgreSQL 15+ already
-- gives PUBLIC no CREATE there.
DO $$
DECLARE r text;
BEGIN
    REVOKE CREATE ON SCHEMA public FROM PUBLIC;
    FOREACH r IN ARRAY ARRAY['codeboard_app', 'codeboard_worker', 'codeboard_mirror', 'codeboard_graph', 'codeboard_reference'] LOOP
        EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', r);
    END LOOP;
EXCEPTION WHEN insufficient_privilege THEN
    RAISE NOTICE 'not the owner of schema public: grant USAGE on it to codeboard_app, codeboard_worker, codeboard_mirror, codeboard_graph and codeboard_reference manually, and check that PUBLIC has no CREATE on it';
END;
$$;

-- Only pgGraph itself may create or alter objects in schema graph. Event
-- triggers need a superuser to create; without one, an administrator must
-- create this one (docs/operations/deploy.md).
DO $$
BEGIN
    IF (SELECT rolsuper FROM pg_roles WHERE rolname = current_user) THEN
        CREATE EVENT TRIGGER cb_guard_graph_schema_ddl ON ddl_command_end
            EXECUTE FUNCTION public.cb_guard_graph_schema_ddl();
    ELSE
        RAISE NOTICE 'not a superuser: create the cb_guard_graph_schema_ddl event trigger as a superuser (see docs/operations/deploy.md)';
    END IF;
END;
$$;

-- pg_create_restore_point is a superuser's unless EXECUTE is granted. The
-- migrator grants it to itself, the definer of cb_restore_point; a migrator
-- that can't (not a superuser) leaves a notice, and cuts fail until an
-- operator runs the GRANT as a superuser.
DO $$
BEGIN
  EXECUTE format('GRANT EXECUTE ON FUNCTION pg_catalog.pg_create_restore_point(text) TO %I', current_user);
EXCEPTION WHEN insufficient_privilege THEN
  RAISE NOTICE 'as a superuser: GRANT EXECUTE ON FUNCTION pg_catalog.pg_create_restore_point(text) TO %', current_user;
END
$$;

-- Runtime processes check at startup that the database has every migration
-- their binary embeds (internal/codeboard/postgres/schema.go), so they read
-- goose's version table: numbers and timestamps only. goose makes the table
-- before this migration runs, so the dump this was made from left it out.
GRANT SELECT (version_id, is_applied) ON public.goose_db_version
    TO codeboard_app, codeboard_worker, codeboard_graph, codeboard_reference;
GRANT SELECT, INSERT, UPDATE, DELETE ON public.goose_db_version TO codeboard_operator;

-- The rows the schema starts with.
INSERT INTO public.embedding_models (name, dimensions) VALUES ('nomic-embed-text', 768);
INSERT INTO public.code_change_log_settings DEFAULT VALUES;
INSERT INTO public.code_graph_projections (graph_name) VALUES ('default'), ('reference');
-- +goose StatementEnd
