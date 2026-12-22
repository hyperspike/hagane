-- +goose Up
-- Versions Maven BOMs and parent POMs manage (docs/decisions/package-manifests.md,
-- "BOMs and parents"). An artifact a build declares without a version takes
-- it from an imported BOM or a parent POM outside the corpus; the reference
-- worker reads those published POMs and stores what they manage here.
-- Public data, like reference_fetches: no tenant's rows. A BOM's fetch
-- state is in reference_fetches under ecosystem 'mavenbom'.
CREATE TABLE reference_maven_boms (
    bom         text NOT NULL CHECK (length(bom) BETWEEN 1 AND 512),
    bom_version text NOT NULL CHECK (length(bom_version) BETWEEN 1 AND 128),
    artifact    text NOT NULL CHECK (length(artifact) BETWEEN 1 AND 512),
    version     text NOT NULL CHECK (length(version) BETWEEN 1 AND 128),
    PRIMARY KEY (bom, bom_version, artifact)
);
ALTER TABLE reference_maven_boms ENABLE ROW LEVEL SECURITY;
ALTER TABLE reference_maven_boms FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON reference_maven_boms TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY reference_all ON reference_maven_boms TO codeboard_reference USING (true) WITH CHECK (true);
CREATE POLICY app_select ON reference_maven_boms FOR SELECT TO codeboard_app USING (cb_principal() IS NOT NULL);
GRANT SELECT, INSERT, DELETE ON reference_maven_boms TO codeboard_reference;
GRANT SELECT, INSERT, UPDATE, DELETE ON reference_maven_boms TO codeboard_operator;
GRANT SELECT ON reference_maven_boms TO codeboard_app;

-- The BOMs and external parents tenants' Maven dependency nodes name
-- (attrs.scope "import" or "parent", with the version attrs.declared gives
-- for that manifest), in every organization. Like cb_reference_wanted it
-- reveals what is used, never by whom.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_wanted_boms()
RETURNS TABLE (bom text, version text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT DISTINCT d.attrs->>'name', d.attrs->'declared'->>s.key
    FROM public.code_nodes d, jsonb_each_text(CASE WHEN jsonb_typeof(d.attrs->'scope') = 'object'
                                                  THEN d.attrs->'scope' ELSE '{}'::jsonb END) s
    WHERE d.kind = 'dependency' AND d.attrs->>'ecosystem' = 'maven' AND s.value IN ('import', 'parent')
      AND coalesce(d.attrs->'declared'->>s.key, '') <> '' AND length(d.attrs->'declared'->>s.key) <= 128
      AND length(d.attrs->>'name') <= 512
    ORDER BY 1, 2
$$;
-- +goose StatementEnd

-- Gives Maven uses without a version the version a BOM or parent manages,
-- from the BOM the nearest manifest containing the use's file names (a
-- manifest in the repository root contains every file). A use keeps its
-- version until its file is ingested again, which clears it; the next
-- pass fills it again. Returns the uses given a version.
-- +goose StatementBegin
CREATE FUNCTION cb_reference_bom_fill() RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    WITH imports AS (
        SELECT d.graph_id, s.key AS manifest, d.attrs->>'name' AS bom, d.attrs->'declared'->>s.key AS bom_version,
               CASE WHEN strpos(s.key, '/') = 0 THEN '' ELSE regexp_replace(s.key, '/[^/]*$', '') END AS dir
        FROM public.code_nodes d, jsonb_each_text(CASE WHEN jsonb_typeof(d.attrs->'scope') = 'object'
                                                      THEN d.attrs->'scope' ELSE '{}'::jsonb END) s
        WHERE d.kind = 'dependency' AND d.attrs->>'ecosystem' = 'maven' AND s.value IN ('import', 'parent')
          AND coalesce(d.attrs->'declared'->>s.key, '') <> ''
          AND d.graph_id IN (SELECT x.graph_id FROM public.code_external_refs x WHERE x.ecosystem = 'maven' AND x.version = '')),
    pick AS (
        SELECT DISTINCT ON (x.id) x.id, e.version
        FROM public.code_external_refs x
        JOIN imports i ON i.graph_id = x.graph_id AND (i.dir = '' OR starts_with(x.origin_path, i.dir || '/'))
        JOIN public.reference_maven_boms e ON e.bom = i.bom AND e.bom_version = i.bom_version AND e.artifact = x.package
        WHERE x.ecosystem = 'maven' AND x.version = ''
        ORDER BY x.id, length(i.dir) DESC, i.manifest, i.bom)
    UPDATE public.code_external_refs x SET version = p.version FROM pick p WHERE x.id = p.id;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd

REVOKE EXECUTE ON FUNCTION cb_reference_wanted_boms() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION cb_reference_bom_fill() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_reference_wanted_boms() TO codeboard_reference;
GRANT EXECUTE ON FUNCTION cb_reference_bom_fill() TO codeboard_reference;
