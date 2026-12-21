-- +goose Up
-- Custom repository properties, and rulesets that select repos by them.
--
-- The enterprise's owners define properties (property_definitions): a
-- name, a type (string, single_select, multi_select, true_false), allowed
-- values for the selects, and a default, which a required property must
-- have, so every repo has a value. A repo's values (repos.properties) are
-- only those set; its effective values add the defaults.
--
-- Properties select policy, so who sets a value matters: a definition is
-- editable_by the enterprise (its owners, by setEnterpriseRepoProperties)
-- or by repo_admins too (replaceProperties). By default only the
-- enterprise can, so a repo's admins can't move their repo out of a
-- ruleset by relabelling it.
--
-- An org's or enterprise's ruleset may select repos by property
-- (prop_include, prop_exclude: [{"name", "values": [...]}]) as well as, or
-- instead of, by name. A repo matches a target when one of its effective
-- values (a boolean as "true" or "false") is among the target's values; it
-- must match every include target and no exclude target. The store leaves
-- out rulesets whose property condition the repo doesn't meet, so the
-- engine sees only the rest.

CREATE TABLE property_definitions (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id  uuid NOT NULL REFERENCES enterprises,
  name           text NOT NULL CHECK (name ~ '^[a-z][a-z0-9_-]{0,62}$'),
  type           text NOT NULL CHECK (type IN ('string', 'single_select', 'multi_select', 'true_false')),
  description    text NOT NULL DEFAULT '' CHECK (length(description) <= 500),
  allowed_values text[] NOT NULL DEFAULT '{}',
  required       boolean NOT NULL DEFAULT false,
  default_value  jsonb,
  editable_by    text NOT NULL DEFAULT 'enterprise' CHECK (editable_by IN ('enterprise', 'repo_admins')),
  created_at     timestamptz NOT NULL,
  updated_at     timestamptz NOT NULL,
  CHECK ((type IN ('single_select', 'multi_select')) = (cardinality(allowed_values) > 0)),
  CHECK (cardinality(allowed_values) <= 200),
  CHECK (NOT required OR default_value IS NOT NULL)
);
CREATE UNIQUE INDEX property_definitions_name ON property_definitions (enterprise_id, name);

ALTER TABLE property_definitions ENABLE ROW LEVEL SECURITY;
CREATE POLICY property_definitions_read ON property_definitions FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());
CREATE POLICY property_definitions_write ON property_definitions FOR ALL TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.properties.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)))
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.properties.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON property_definitions TO hagane_app;

ALTER TABLE repos ADD COLUMN properties jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(properties) = 'object');

ALTER TABLE rulesets ADD COLUMN prop_include jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(prop_include) = 'array'),
  ADD COLUMN prop_exclude jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(prop_exclude) = 'array');
ALTER TABLE rulesets ADD CONSTRAINT rulesets_repo_props CHECK (repo_id IS NULL OR (prop_include = '[]' AND prop_exclude = '[]'));

-- A JSON property value as the list of strings a ruleset target compares.
-- +goose StatementBegin
CREATE FUNCTION hagane_property_strings(v jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE jsonb_typeof(v) WHEN 'array' THEN v WHEN 'null' THEN '[]'::jsonb ELSE jsonb_build_array(v #>> '{}') END
$$;
-- +goose StatementEnd

-- Repo rid's effective values, {name: [strings]}: what is set, else the
-- default, for every property its enterprise defines.
-- +goose StatementBegin
CREATE FUNCTION hagane_repo_property_values(rid uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(jsonb_object_agg(d.name, hagane_property_strings(coalesce(r.properties -> d.name, d.default_value))), '{}')
  FROM repos r JOIN property_definitions d ON d.enterprise_id = r.enterprise_id
  WHERE r.id = rid AND coalesce(r.properties -> d.name, d.default_value) IS NOT NULL
$$;
-- +goose StatementEnd

-- Whether the values vals meet a ruleset's property condition.
-- +goose StatementBegin
CREATE FUNCTION hagane_props_match(inc jsonb, exc jsonb, vals jsonb) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT NOT EXISTS (
      SELECT 1 FROM jsonb_array_elements(inc) t
      WHERE NOT EXISTS (SELECT 1 FROM jsonb_array_elements_text(coalesce(vals -> (t ->> 'name'), '[]')) v(x)
                        WHERE t -> 'values' ? v.x))
    AND NOT EXISTS (
      SELECT 1 FROM jsonb_array_elements(exc) t
      WHERE EXISTS (SELECT 1 FROM jsonb_array_elements_text(coalesce(vals -> (t ->> 'name'), '[]')) v(x)
                    WHERE t -> 'values' ? v.x))
$$;
-- +goose StatementEnd

-- 00017's, again: leaving out what the repo's properties don't select.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_repo_rulesets(p uuid, rid uuid)
RETURNS TABLE (id uuid, name text, level text, target text, enforcement text, ref_include text[], ref_exclude text[],
               repo_include text[], repo_exclude text[], rules jsonb, bypassed boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.name,
    CASE WHEN s.repo_id IS NOT NULL THEN 'repo' WHEN s.org_id IS NOT NULL THEN 'org' ELSE 'enterprise' END,
    s.target, s.enforcement, s.ref_include, s.ref_exclude, s.repo_include, s.repo_exclude, s.rules,
    hagane_ruleset_bypassed(p, rid, s.bypass)
  FROM repos r CROSS JOIN LATERAL (SELECT hagane_repo_property_values(r.id) AS vals) pv
  JOIN rulesets s ON s.enterprise_id = r.enterprise_id
    AND (s.repo_id = r.id OR s.org_id = r.org_id OR (s.org_id IS NULL AND s.repo_id IS NULL))
  WHERE r.id = rid AND s.deleted_at IS NULL AND s.enforcement <> 'disabled'
    AND hagane_props_match(s.prop_include, s.prop_exclude, pv.vals)
  ORDER BY s.created_at, s.id
$$;
-- +goose StatementEnd

-- Sets repo rid's properties (only those named; null unsets one) for the
-- request's principal. by_enterprise: through the enterprise's endpoint,
-- which may set any property; otherwise only repo_admins' ones, by a
-- holder of repo.properties.write. Values are checked against their
-- definitions. problem: '' on success, or a message naming the property.
-- +goose StatementBegin
CREATE FUNCTION hagane_set_repo_properties(rid uuid, vals jsonb, by_enterprise boolean, at timestamptz)
RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r repos;
  k text;
  v jsonb;
  d property_definitions;
  next jsonb;
BEGIN
  SELECT * INTO r FROM repos WHERE id = rid AND deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND OR r.enterprise_id IS DISTINCT FROM hagane_current_enterprise() THEN
    RETURN 'forbidden';
  END IF;
  IF by_enterprise THEN
    IF NOT 'enterprise.properties.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), r.enterprise_id)) THEN
      RETURN 'forbidden';
    END IF;
  ELSIF NOT 'repo.properties.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN 'forbidden';
  END IF;
  next := r.properties;
  FOR k, v IN SELECT * FROM jsonb_each(vals) LOOP
    SELECT * INTO d FROM property_definitions WHERE enterprise_id = r.enterprise_id AND name = k;
    IF NOT FOUND THEN
      RETURN k || ': the enterprise defines no such property';
    END IF;
    IF NOT by_enterprise AND d.editable_by <> 'repo_admins' THEN
      RETURN k || ': only the enterprise''s owners set it';
    END IF;
    IF jsonb_typeof(v) = 'null' THEN
      next := next - k;
      CONTINUE;
    END IF;
    IF NOT (CASE d.type
      WHEN 'string' THEN jsonb_typeof(v) = 'string' AND length(v #>> '{}') BETWEEN 1 AND 75
      WHEN 'true_false' THEN jsonb_typeof(v) = 'boolean'
      WHEN 'single_select' THEN jsonb_typeof(v) = 'string' AND (v #>> '{}') = ANY(d.allowed_values)
      ELSE jsonb_typeof(v) = 'array' AND jsonb_array_length(v) BETWEEN 1 AND 50
        AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(v) e WHERE jsonb_typeof(e) <> 'string' OR NOT (e #>> '{}') = ANY(d.allowed_values))
      END) THEN
      RETURN k || ': not a value of this ' || d.type || ' property';
    END IF;
    next := jsonb_set(next, ARRAY[k], v);
  END LOOP;
  UPDATE repos SET properties = next, updated_at = at WHERE id = rid;
  RETURN '';
END $$;
-- +goose StatementEnd

-- A live repo of enterprise eid by org and name, for its owners' bulk
-- property setting: under RLS they may not see a private repo.
-- +goose StatementBegin
CREATE FUNCTION hagane_enterprise_repo(eid uuid, org_login text, repo_name text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id FROM repos r JOIN orgs o ON o.id = r.org_id
  WHERE r.enterprise_id = eid AND eid = hagane_current_enterprise() AND o.deleted_at IS NULL AND r.deleted_at IS NULL
    AND lower(o.login) = lower(org_login) AND lower(r.name) = lower(repo_name)
    AND 'enterprise.properties.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid))
$$;
-- +goose StatementEnd

-- Whether a live ruleset of the enterprise targets property name, and
-- whether any of its repos holds one of values (for removing them).
-- +goose StatementBegin
CREATE FUNCTION hagane_property_in_use(eid uuid, pname text, vals text[],
  OUT by_rulesets boolean, OUT by_repos boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT
    EXISTS (SELECT 1 FROM rulesets s, jsonb_array_elements(s.prop_include || s.prop_exclude) t
            WHERE s.enterprise_id = eid AND s.deleted_at IS NULL AND t ->> 'name' = pname),
    EXISTS (SELECT 1 FROM repos r, jsonb_array_elements_text(hagane_property_strings(r.properties -> pname)) x(v)
            WHERE r.enterprise_id = eid AND x.v = ANY(vals))
  WHERE eid = hagane_current_enterprise()
$$;
-- +goose StatementEnd

-- Deleting a definition drops its values.
-- +goose StatementBegin
CREATE FUNCTION hagane_property_definition_deleted() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE repos SET properties = properties - OLD.name WHERE enterprise_id = OLD.enterprise_id AND properties ? OLD.name;
  RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER property_definitions_deleted AFTER DELETE ON property_definitions
  FOR EACH ROW EXECUTE FUNCTION hagane_property_definition_deleted();

-- Properties choose rulesets, so the AuthzProvider's cache goes with them.
CREATE TRIGGER property_definitions_authz AFTER INSERT OR UPDATE OR DELETE ON property_definitions
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_rulesets_authz_notify();
CREATE TRIGGER repos_properties_authz AFTER UPDATE OF properties ON repos
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_rulesets_authz_notify();

REVOKE ALL ON FUNCTION hagane_repo_property_values(uuid), hagane_set_repo_properties(uuid, jsonb, boolean, timestamptz),
  hagane_property_in_use(uuid, text, text[]), hagane_enterprise_repo(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_repo_property_values(uuid), hagane_set_repo_properties(uuid, jsonb, boolean, timestamptz),
  hagane_property_in_use(uuid, text, text[]), hagane_enterprise_repo(uuid, text, text) TO hagane_app;

-- +goose Down
DROP TRIGGER repos_properties_authz ON repos;
DROP FUNCTION hagane_enterprise_repo(uuid, text, text);
DROP FUNCTION hagane_property_in_use(uuid, text, text[]);
DROP FUNCTION hagane_set_repo_properties(uuid, jsonb, boolean, timestamptz);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_repo_rulesets(p uuid, rid uuid)
RETURNS TABLE (id uuid, name text, level text, target text, enforcement text, ref_include text[], ref_exclude text[],
               repo_include text[], repo_exclude text[], rules jsonb, bypassed boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.name,
    CASE WHEN s.repo_id IS NOT NULL THEN 'repo' WHEN s.org_id IS NOT NULL THEN 'org' ELSE 'enterprise' END,
    s.target, s.enforcement, s.ref_include, s.ref_exclude, s.repo_include, s.repo_exclude, s.rules,
    hagane_ruleset_bypassed(p, rid, s.bypass)
  FROM repos r JOIN rulesets s ON s.enterprise_id = r.enterprise_id
    AND (s.repo_id = r.id OR s.org_id = r.org_id OR (s.org_id IS NULL AND s.repo_id IS NULL))
  WHERE r.id = rid AND s.deleted_at IS NULL AND s.enforcement <> 'disabled'
  ORDER BY s.created_at, s.id
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_props_match(jsonb, jsonb, jsonb);
DROP FUNCTION hagane_repo_property_values(uuid);
DROP FUNCTION hagane_property_strings(jsonb);
ALTER TABLE rulesets DROP CONSTRAINT rulesets_repo_props, DROP COLUMN prop_exclude, DROP COLUMN prop_include;
ALTER TABLE repos DROP COLUMN properties;
DROP TABLE property_definitions;
DROP FUNCTION hagane_property_definition_deleted();
