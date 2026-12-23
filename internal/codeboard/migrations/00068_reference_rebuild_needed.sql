-- +goose Up
-- The reference worker extracts a tier graph again when an older extractor
-- built it, and it did so for every such graph, used or not. Each rebuild
-- counted as an ingest, so it restarted the graph's idle time and kept
-- cb_reference_prune (00067) from ever removing a graph no tenant uses.
--
-- This migration moves prune's test of whether a graph is needed into two
-- functions that both callers use:
--   - cb_reference_reached: the tier graphs a use resolves into, from a
--     tenant graph or, in turn, from a graph reached that way;
--   - cb_reference_needed: whether a tenant use, a tenant dependency node
--     or a queued request names a package at a version.
-- cb_reference_stale lists only the old-extractor graphs those functions
-- keep. A graph fetched recently that nothing uses (for an upgrade
-- comparison) is not rebuilt: it keeps its extraction until it is pruned,
-- or until it is asked for again, which rebuilds it.

-- +goose StatementBegin
CREATE FUNCTION cb_reference_reached() RETURNS uuid[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION cb_reference_needed(eco text, pkg text, ver text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION cb_reference_stale(extractor text, lim integer)
RETURNS TABLE (repo text, ref text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_reference_reached() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_needed(text, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_stale(text, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_stale(text, integer) TO codeboard_reference;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_prune(idle interval, lim integer)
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
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_reference_prune(idle interval, lim integer)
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
                NULL;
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
DROP FUNCTION cb_reference_stale(text, integer);
DROP FUNCTION cb_reference_needed(text, text, text);
DROP FUNCTION cb_reference_reached();
