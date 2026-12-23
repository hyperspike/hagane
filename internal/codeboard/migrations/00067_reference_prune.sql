-- +goose Up
-- Pruning the reference tier (docs/design/s5-graph.md, §3.2). A fetched
-- dependency version's graph was kept forever. cb_reference_prune removes
-- the graphs no tenant needs any more, which the reference worker runs
-- hourly.
--
-- A tier graph is needed while any of these holds:
--   - a tenant graph's use names its package at its version, resolved or
--     not (cb_reference_wanted_go and cb_reference_wanted ask for those);
--   - a tenant graph's dependency node declares or locks its package at
--     its version (the advisories' pinned level, and the versions
--     cb_reference_wanted_via fetches for what dependencies use);
--   - a use resolves into it from a tenant graph, or from a tier graph that
--     is needed in turn. That covers a use resolved to the nearest version
--     (inferred), and a chain of dependencies. Following it from tenants,
--     not from every tier graph, lets a cycle of unused graphs go too;
--   - a request for it is still queued (reference_requests);
--   - it was ingested less than idle ago: a version fetched for an upgrade
--     comparison, which no graph uses yet, is kept that long.
--
-- A pruned version's graph goes with its nodes, edges, external
-- references, embeddings, layout, report, callback summaries and
-- extractions (all cascade), its ingest history, its queued embedding
-- jobs and its fetch state, so asking for it again fetches it again. A
-- repo whose last version went goes with its source; source its other
-- versions no longer name goes to cb_gc_code_blobs.

-- The dependency nodes, by name, for the pinned check.
CREATE INDEX code_nodes_dependency_idx ON code_nodes (name) WHERE kind = 'dependency';

-- +goose StatementBegin
CREATE FUNCTION cb_reference_prune(idle interval, lim integer)
RETURNS TABLE (ecosystem text, package text, version text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
    WITH RECURSIVE r(graph_id) AS (
        SELECT DISTINCT rn.graph_id
        FROM public.code_external_refs x JOIN public.code_nodes rn ON rn.id = x.resolved_node
        WHERE x.org_id IS DISTINCT FROM tier AND rn.org_id = tier
        UNION
        SELECT rn.graph_id
        FROM r
        JOIN public.code_external_refs y ON y.graph_id = r.graph_id
        JOIN public.code_nodes rn ON rn.id = y.resolved_node
        WHERE rn.org_id = tier
    )
    SELECT coalesce(array_agg(r.graph_id), '{}') INTO reached FROM r;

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
        CONTINUE WHEN EXISTS (
            SELECT 1 FROM public.code_external_refs x
            WHERE x.ecosystem = eco AND x.package = pkg AND x.version = g.ref AND x.org_id IS DISTINCT FROM tier);
        CONTINUE WHEN EXISTS (
            SELECT 1 FROM public.code_nodes n
            WHERE n.kind = 'dependency' AND n.name = pkg AND n.attrs->>'ecosystem' = eco
              AND n.org_id IS DISTINCT FROM tier
              AND (g.ref IN (SELECT d.value FROM jsonb_each_text(CASE WHEN jsonb_typeof(n.attrs->'declared') = 'object'
                                                                  THEN n.attrs->'declared' ELSE '{}'::jsonb END) d)
                   OR (jsonb_typeof(n.attrs->'locked') = 'array' AND n.attrs->'locked' ? g.ref)));
        CONTINUE WHEN EXISTS (
            SELECT 1 FROM public.reference_requests q
            WHERE q.ecosystem = eco AND q.package = pkg AND q.version = g.ref);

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
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reference_prune(interval, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_prune(interval, integer) TO codeboard_reference;

-- +goose Down
DROP FUNCTION cb_reference_prune(interval, integer);
DROP INDEX code_nodes_dependency_idx;
