-- Custom repository properties (00026).

-- name: ListPropertyDefinitions :many
SELECT * FROM property_definitions
WHERE enterprise_id = sqlc.arg(enterprise_id) AND (sqlc.narg(name)::text IS NULL OR name = sqlc.narg(name))
ORDER BY name;

-- name: CreatePropertyDefinition :exec
INSERT INTO property_definitions (enterprise_id, name, type, description, allowed_values, required, default_value,
  editable_by, created_at, updated_at)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(name), sqlc.arg(type), sqlc.arg(description), sqlc.arg(allowed_values),
  sqlc.arg(required), sqlc.narg(default_value)::jsonb, sqlc.arg(editable_by), sqlc.arg(at), sqlc.arg(at));

-- name: UpdatePropertyDefinition :execrows
UPDATE property_definitions SET description = sqlc.arg(description), allowed_values = sqlc.arg(allowed_values),
  required = sqlc.arg(required), default_value = sqlc.narg(default_value)::jsonb, editable_by = sqlc.arg(editable_by),
  updated_at = sqlc.arg(at)
WHERE enterprise_id = sqlc.arg(enterprise_id) AND name = sqlc.arg(name);

-- name: DeletePropertyDefinition :execrows
DELETE FROM property_definitions WHERE enterprise_id = sqlc.arg(enterprise_id) AND name = sqlc.arg(name);

-- name: PropertyInUse :one
SELECT coalesce(by_rulesets, false)::boolean AS by_rulesets, coalesce(by_repos, false)::boolean AS by_repos
FROM hagane_property_in_use(sqlc.arg(enterprise_id)::uuid, sqlc.arg(name)::text, sqlc.arg(vals)::text[]);

-- name: RepoProperties :one
SELECT properties FROM repos WHERE id = sqlc.arg(id);

-- name: SetRepoProperties :one
SELECT hagane_set_repo_properties(sqlc.arg(id)::uuid, sqlc.arg(vals)::jsonb, sqlc.arg(by_enterprise)::boolean,
  sqlc.arg(at)::timestamptz)::text AS problem;

-- name: EnterpriseRepo :one
SELECT coalesce(hagane_enterprise_repo(sqlc.arg(enterprise_id)::uuid, sqlc.arg(org)::text, sqlc.arg(repo)::text),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;
