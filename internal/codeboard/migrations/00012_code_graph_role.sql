-- +goose Up
-- codeboard_graph: the graph maintenance worker (`codeboard graph worker`).
-- See docs/decisions/code-graph-schema.md.
--
-- pgGraph's maintenance (rebuilding the traversal base after ingests) needs
-- a graph administrator, which pgGraph defines as CREATE on schema graph,
-- plus table-level SELECT on every registered source table. Neither the app
-- nor the worker role may hold those, so a separate login role does exactly
-- this job: recompute graph analytics and run graph.maintenance(). The
-- analytics privileges granted to codeboard_worker in 00010 move here.

-- +goose StatementBegin
DO $$
BEGIN
    CREATE ROLE codeboard_graph NOLOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
BEGIN
    GRANT USAGE ON SCHEMA public TO codeboard_graph;
EXCEPTION WHEN insufficient_privilege THEN
    RAISE NOTICE 'not the owner of schema public; grant USAGE to codeboard_graph manually';
END;
$$;
-- +goose StatementEnd

-- Graph administrator for pgGraph. CREATE on the schema would also let the
-- role create functions there, such as a better-matching overload of
-- graph.traverse that the app role would then run; the event trigger below
-- forbids that.
GRANT USAGE, CREATE ON SCHEMA graph TO codeboard_graph;

-- pgGraph's rebuild reads the registered tables as the calling role and
-- needs table-level SELECT (column grants are not enough) and every row.
GRANT SELECT ON code_nodes, code_edges TO codeboard_graph;
CREATE POLICY graph_select ON code_nodes FOR SELECT TO codeboard_graph USING (true);
CREATE POLICY graph_select ON code_edges FOR SELECT TO codeboard_graph USING (true);

-- Analytics: claim changed graphs, write analytics columns, clear the flag.
GRANT SELECT (id, analytics_due, updated_at) ON code_graphs TO codeboard_graph;
GRANT UPDATE (analytics_due) ON code_graphs TO codeboard_graph;
CREATE POLICY graph_select ON code_graphs FOR SELECT TO codeboard_graph USING (true);
CREATE POLICY graph_update ON code_graphs FOR UPDATE TO codeboard_graph USING (true) WITH CHECK (true);
GRANT UPDATE (community, degree, hub_score) ON code_nodes TO codeboard_graph;
CREATE POLICY graph_update ON code_nodes FOR UPDATE TO codeboard_graph USING (true) WITH CHECK (true);

-- The embedding worker no longer touches code graphs.
DROP POLICY worker_select ON code_repos;
DROP POLICY worker_select ON code_graphs;
DROP POLICY worker_select ON code_graph_commits;
DROP POLICY worker_select ON code_nodes;
DROP POLICY worker_select ON code_edges;
DROP POLICY worker_update ON code_graphs;
DROP POLICY worker_update ON code_nodes;
REVOKE ALL ON code_repos, code_graphs, code_graph_commits, code_nodes, code_edges FROM codeboard_worker;
SELECT 1 FROM graph.revoke_graph('default', 'codeboard_worker', 'read');
REVOKE SELECT ON graph._graphs, graph._sync_log, graph._sync_buffer FROM codeboard_worker;
REVOKE USAGE ON SCHEMA graph FROM codeboard_worker;

-- Only pgGraph itself may create or alter objects in schema graph. Its own
-- DDL (sync trigger functions during build and maintenance) runs inside its
-- SECURITY DEFINER functions as the extension owner, a superuser; anything
-- else is refused. Event triggers need a superuser to create; without one,
-- an administrator must create this trigger (docs/operations/deploy.md).
-- +goose StatementBegin
CREATE FUNCTION cb_guard_graph_schema_ddl() RETURNS event_trigger
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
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
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
BEGIN
    IF (SELECT rolsuper FROM pg_roles WHERE rolname = current_user) THEN
        CREATE EVENT TRIGGER cb_guard_graph_schema_ddl ON ddl_command_end
            EXECUTE FUNCTION cb_guard_graph_schema_ddl();
    ELSE
        RAISE NOTICE 'not a superuser: create the cb_guard_graph_schema_ddl event trigger as a superuser (see docs/operations/deploy.md)';
    END IF;
END;
$$;
-- +goose StatementEnd
