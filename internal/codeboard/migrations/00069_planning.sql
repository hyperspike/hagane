-- +goose Up
-- Issues and projects in the code graph (docs/design/planning.md §6, PL5).
--
-- The builder writes them into the synthetic file .hagane/planning of the
-- default branch's graph: issue, project and iteration nodes, and the
-- edges between them and to code. A private project of the repo's own org
-- goes in too, and is filtered for each reader here.
--
-- Hagane decides which projects a request may read, as it decides repos,
-- and the transaction carries its answer: app.read_projects, a uuid[] of
-- project ids. A project or iteration node of .hagane/planning is read
-- only when its attrs.project_id is in that set, and an in_project or
-- in_iteration edge only when the node it points at is read. The builder,
-- which writes the repo, reads them all. Every other role is the
-- worker's, and the planning file is left out of what they compute
-- (degrees, communities, hub scores, layouts, reports, embeddings).
--
-- These policies are restrictive: they narrow what app_select allows, and
-- never widen it.

-- +goose StatementBegin
CREATE FUNCTION cb_read_projects() RETURNS uuid[] LANGUAGE sql STABLE PARALLEL SAFE
    SET search_path = pg_catalog, public, pg_temp
    AS $$ SELECT public.cb_uuid_set('app.read_projects') $$;
-- +goose StatementEnd

CREATE POLICY app_select_planning ON code_nodes AS RESTRICTIVE FOR SELECT TO codeboard_app
    USING (file_path <> '.hagane/planning' OR kind NOT IN ('project', 'iteration')
           OR repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])
           OR (attrs ->> 'project_id') = ANY ((SELECT public.cb_read_projects())::text[]));

-- The node the edge points at is read under the policies above, as the
-- caller.
CREATE POLICY app_select_planning ON code_edges AS RESTRICTIVE FOR SELECT TO codeboard_app
    USING (kind NOT IN ('in_project', 'in_iteration')
           OR repo_id = ANY ((SELECT public.cb_write_repos())::uuid[])
           OR EXISTS (SELECT 1 FROM public.code_nodes n WHERE n.id = code_edges.dst));

-- +goose Down
DROP POLICY app_select_planning ON code_edges;
DROP POLICY app_select_planning ON code_nodes;
DROP FUNCTION cb_read_projects();
