-- +goose Up
-- Uses of repositories that do not fetch dependencies resolve into the
-- graphs the reference tier already has. Migration 00047 meant to keep this
-- ("Uses still resolve into the dependency graphs already fetched") but
-- narrowed the wanted lists, the only route to resolution, to repositories
-- that fetch. A use ingested after its version was fetched, or re-ingested
-- in full as an extractor change forces, then never resolved: on the LAN
-- stack every use of a repository synced at codeboard/103, and with them
-- its through edges, external uses and reachable advisories.
--
-- These list the versions with unresolved uses whose graph the tier has
-- built, whichever repository asked for it. The reference worker resolves
-- them without fetching or re-extracting anything (worker.go, pathworker.go).

-- +goose StatementBegin
CREATE FUNCTION cb_reference_resolvable_go()
RETURNS TABLE (package text, version text, dirs text[], uses bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reference_resolvable_go() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_resolvable_go() TO codeboard_reference;

-- +goose StatementBegin
CREATE FUNCTION cb_reference_resolvable(eco text)
RETURNS TABLE (package text, version text, uses bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reference_resolvable(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_resolvable(text) TO codeboard_reference;
