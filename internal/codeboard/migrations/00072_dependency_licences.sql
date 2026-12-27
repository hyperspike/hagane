-- Licences of dependency versions (Hagane's docs/design/sbom.md): the SPDX
-- expression each version the reference worker fetched declares, or its
-- licence file's, read from the archive it fetched anyway. NULL is not
-- known, which an SBOM says as NOASSERTION. Licences are public facts of
-- public packages, so any graph reader may have them, by name.

-- +goose Up
ALTER TABLE reference_fetches ADD COLUMN licence text CHECK (length(licence) <= 500);

-- +goose StatementBegin
CREATE FUNCTION cb_dependency_licences(ecosystems text[], packages text[], versions text[])
RETURNS TABLE (ecosystem text, package text, version text, licence text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT f.ecosystem, f.package, f.version, f.licence
    FROM unnest(ecosystems, packages, versions) AS w(ecosystem, package, version)
    JOIN public.reference_fetches f ON f.ecosystem = w.ecosystem AND f.package = w.package AND f.version = w.version
    WHERE f.status = 'ok' AND f.licence IS NOT NULL
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_dependency_licences(text[], text[], text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_dependency_licences(text[], text[], text[]) TO codeboard_app, codeboard_graph, codeboard_reference;

-- +goose Down
DROP FUNCTION cb_dependency_licences(text[], text[], text[]);
ALTER TABLE reference_fetches DROP COLUMN licence;
