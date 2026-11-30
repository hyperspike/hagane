-- +goose Up
-- Fetching dependencies is chosen per repository, and off until a
-- maintainer of the repository's scope turns it on
-- (docs/decisions/reference-graphs.md, "Which repositories fetch").
-- Every dependency version a repository's uses name, and those the
-- dependencies use in turn, became a graph in the reference tier, and each
-- graph was embedded node by node. On the LAN stack one install queued
-- 250 dependency graphs, over 480,000 nodes, behind its own repositories'.
--
-- Existing repositories start off too. Uses still resolve into the
-- dependency graphs already fetched, whichever repository's turn fetched
-- them; only fetching and re-extracting are gated.

ALTER TABLE code_repos ADD COLUMN fetch_dependencies boolean NOT NULL DEFAULT false;

-- Maintainers change the setting through codegraph.Service, which checks
-- the role too. Only this column: a repository's identity never changes.
CREATE POLICY app_update ON code_repos FOR UPDATE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3))
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3));
GRANT UPDATE (fetch_dependencies) ON code_repos TO codeboard_app;

-- Whether any repository fetches dependencies. Without one, the reference
-- worker does not re-extract the tier's graphs when the extractor changes.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_fetching() RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT EXISTS (SELECT 1 FROM public.code_repos WHERE fetch_dependencies)
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reference_fetching() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_fetching() TO codeboard_reference;

-- The functions below are those of 00041 and 00045, reading only the
-- graphs of repositories that fetch dependencies.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_wanted_go()
RETURNS TABLE (package text, version text, dirs text[], uses bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_wanted_go_via()
RETURNS TABLE (package text, version text, dirs text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_wanted(eco text)
RETURNS TABLE (package text, version text, uses bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT x.package, x.version, count(*)
    FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
      AND x.org_id IS DISTINCT FROM public.cb_reference_org()
      AND x.graph_id IN (SELECT g.id FROM public.code_graphs g JOIN public.code_repos r ON r.id = g.repo_id
                         WHERE r.fetch_dependencies)
    GROUP BY x.package, x.version
    ORDER BY x.package, x.version
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_wanted_via(eco text)
RETURNS TABLE (package text, version text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
$$;
-- +goose StatementEnd

-- BOMs and parents named by tenants' builds that fetch dependencies, and
-- by the dependency graphs already fetched.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_wanted_boms()
RETURNS TABLE (bom text, version text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
-- +goose StatementEnd
