-- +goose Up
-- Correcting the artifact of a use (docs/decisions/package-manifests.md,
-- "Code to dependency"): a Java or Kotlin import names a package, and the
-- extractor guesses the Maven artifact providing it. Once the artifacts a
-- graph uses are fetched, their package lists say which one has it. These
-- functions let the reference worker find the uses its guessed artifact
-- lacked, and move each to the artifact, used by the same graph, that has
-- the declaration. Like the others they reveal what is used, never by whom.

-- Versions with uses looked up and not found.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_missed(eco text)
RETURNS TABLE (package text, version text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT DISTINCT x.package, x.version FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.version <> '' AND x.resolved_node IS NULL AND x.resolve_attempted_at IS NOT NULL
    ORDER BY 1, 2
$$;
-- +goose StatementEnd

-- The targets of those uses.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_missed_targets(eco text, pkg text, ver text) RETURNS SETOF text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT DISTINCT x.target_key FROM public.code_external_refs x
    WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.resolved_node IS NULL
    ORDER BY 1
$$;
-- +goose StatementEnd

-- The other versioned dependencies of the graphs that use pkg@ver.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_siblings(eco text, pkg text, ver text)
RETURNS TABLE (package text, version text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT DISTINCT o.package, o.version FROM public.code_external_refs o
    WHERE o.ecosystem = eco AND o.version <> '' AND o.package <> pkg
      AND o.graph_id IN (SELECT x.graph_id FROM public.code_external_refs x
                         WHERE x.ecosystem = eco AND x.package = pkg AND x.version = ver AND x.resolved_node IS NULL)
    ORDER BY 1, 2
$$;
-- +goose StatementEnd

-- Moves the unresolved uses of eco/pkg@ver whose target is targets[i] to
-- the dependency whose tier graph is graph_id, resolved to nodes[i] (a node
-- of it), in the graphs that also use that dependency at that version,
-- unless the use is already recorded against it there. The provenance is
-- inferred: the artifact came from a package index, not the import.
-- Returns the uses moved.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_repoint(graph_id uuid, eco text, pkg text, ver text, targets text[], nodes uuid[])
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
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
-- +goose StatementEnd

REVOKE EXECUTE ON FUNCTION cb_reference_missed(text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_missed_targets(text, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_siblings(text, text, text) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_repoint(uuid, text, text, text, text[], uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_missed(text) TO codeboard_reference;
GRANT EXECUTE ON FUNCTION cb_reference_missed_targets(text, text, text) TO codeboard_reference;
GRANT EXECUTE ON FUNCTION cb_reference_siblings(text, text, text) TO codeboard_reference;
GRANT EXECUTE ON FUNCTION cb_reference_repoint(uuid, text, text, text, text[], uuid[]) TO codeboard_reference;
