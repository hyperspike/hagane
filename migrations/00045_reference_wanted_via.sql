-- +goose Up
-- Go packages that dependency graphs use in turn, at the versions the
-- organizations whose code reaches those graphs are at
-- (docs/decisions/dependency-advisories.md, "Through other dependencies").
-- A dependency graph's own uses carry the version its go.mod asks for, the
-- minimum; the build that uses it selects its own, and advisories match
-- that one. Starting from the reference graphs that tenants' uses resolve
-- into, each graph reached adds the graphs of the packages its uses name,
-- at the reaching tenant graph's required version, until nothing new is
-- reached. The result lists package directories not yet in the graph of
-- that version (nor known to be missing from it), and, like
-- cb_reference_wanted_go (00032), nothing about who uses them.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_wanted_go_via()
RETURNS TABLE (package text, version text, dirs text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    WITH RECURSIVE
    -- The Go module versions each tenant graph's go.mod files require.
    sel AS (
        SELECT DISTINCT n.graph_id, n.name AS module, d.value AS version
        FROM public.code_nodes n
        CROSS JOIN LATERAL jsonb_each_text(CASE WHEN jsonb_typeof(n.attrs->'declared') = 'object'
                                                THEN n.attrs->'declared' ELSE '{}'::jsonb END) d
        WHERE n.kind = 'dependency' AND n.attrs->>'ecosystem' = 'go' AND d.value <> ''
          AND n.org_id IS DISTINCT FROM public.cb_reference_org()
    ),
    -- (tenant graph, reference graph its code reaches, directly or through
    -- other reference graphs at its versions).
    reached(tenant, graph) AS (
        SELECT DISTINCT x.graph_id, rn.graph_id
        FROM public.code_external_refs x JOIN public.code_nodes rn ON rn.id = x.resolved_node
        WHERE x.ecosystem = 'go' AND x.org_id IS DISTINCT FROM public.cb_reference_org()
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
REVOKE EXECUTE ON FUNCTION cb_reference_wanted_go_via() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_wanted_go_via() TO codeboard_reference;

-- Uses in the reference tier's own graphs are wanted through
-- cb_reference_wanted_go_via, at the versions tenants are at, and no
-- longer at the minimum each dependency's go.mod asks for, which no build
-- need use. Otherwise as in 00032.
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
    GROUP BY x.package, x.version
    ORDER BY x.package, x.version
$$;
-- +goose StatementEnd

-- The same for the ecosystems whose uses resolve by path (00037), whose
-- packages are fetched whole: the package versions the dependency graphs
-- tenants reach use in turn, at the versions those tenants are at (the
-- versions their lockfiles lock, else an exact declared one), not yet in
-- the tier.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_wanted_via(eco text)
RETURNS TABLE (package text, version text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    WITH RECURSIVE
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
    ),
    reached(tenant, graph) AS (
        SELECT DISTINCT x.graph_id, rn.graph_id
        FROM public.code_external_refs x JOIN public.code_nodes rn ON rn.id = x.resolved_node
        WHERE x.ecosystem = eco AND x.org_id IS DISTINCT FROM public.cb_reference_org()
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
REVOKE EXECUTE ON FUNCTION cb_reference_wanted_via(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_wanted_via(text) TO codeboard_reference;

-- As cb_reference_wanted_go: the tier's own uses are wanted through
-- cb_reference_wanted_via, at tenants' versions. Otherwise as in 00037.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_wanted(eco text)
RETURNS TABLE (package text, version text, uses bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT x.package, x.version, count(*)
    FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
      AND x.org_id IS DISTINCT FROM public.cb_reference_org()
    GROUP BY x.package, x.version
    ORDER BY x.package, x.version
$$;
-- +goose StatementEnd
