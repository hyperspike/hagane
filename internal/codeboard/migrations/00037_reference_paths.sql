-- +goose Up
-- Ecosystems whose uses resolve by path (docs/decisions/reference-graphs.md):
-- a Rust use names "value::Value", which the crate's graph knows by its
-- qualified name or a re-export, not by node key as Go's does. The
-- reference worker resolves those in Go, against the dependency graph's
-- index, and these functions give it the uses' targets and take back what
-- each resolved to. Like cb_reference_wanted_go (00032) they reveal which
-- dependency symbols are used, never by whom.

-- Versions of ecosystem eco with uses not yet looked up.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_wanted(eco text)
RETURNS TABLE (package text, version text, uses bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT x.package, x.version, count(*)
    FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
    GROUP BY x.package, x.version
    ORDER BY x.package, x.version
$$;
-- +goose StatementEnd

-- The distinct targets of those uses for one version.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_targets(eco text, pkg text, ver text) RETURNS SETOF text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT DISTINCT x.target_key FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NULL
    ORDER BY 1
$$;
-- +goose StatementEnd

-- Resolves the unresolved uses of eco/pkg@ver whose target is targets[i]
-- to nodes[i], each a node of the tier graph graph_id, and marks the graphs
-- using them due. Returns the uses resolved.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_resolve_map(graph_id uuid, eco text, pkg text, ver text, targets text[], nodes uuid[])
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
        RETURNING x.graph_id),
    due AS (
        UPDATE public.code_graphs g SET analytics_due = true
        FROM (SELECT DISTINCT r.graph_id FROM resolved r) d
        WHERE g.id = d.graph_id
        RETURNING g.id)
    SELECT count(*) INTO n FROM resolved;
    RETURN n;
END;
$$;
-- +goose StatementEnd

REVOKE EXECUTE ON FUNCTION cb_reference_wanted(text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_targets(text, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_resolve_map(uuid, text, text, text, text[], uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_wanted(text) TO codeboard_reference;
GRANT EXECUTE ON FUNCTION cb_reference_targets(text, text, text) TO codeboard_reference;
GRANT EXECUTE ON FUNCTION cb_reference_resolve_map(uuid, text, text, text, text[], uuid[]) TO codeboard_reference;

-- How a fetch was verified: Go's checksum database or proxy, a crate's
-- index checksum, an npm integrity hash, a PyPI digest.
ALTER TABLE reference_fetches DROP CONSTRAINT reference_fetches_verified_check;
ALTER TABLE reference_fetches ADD CONSTRAINT reference_fetches_verified_check
    CHECK (verified IN ('sumdb', 'proxy', 'index', 'integrity', 'digest'));
