-- Licence policies (00348), under RLS: the enterprise's (org NULL) or an
-- org's.

-- name: LicencePolicy :many
-- The enterprise's policy (org NULL), or an org's; none when it has none.
SELECT p.*, coalesce(pr.login, '')::text AS updated_by_login
FROM licence_policies p LEFT JOIN principals pr ON pr.id = p.updated_by
WHERE p.enterprise_id = sqlc.arg(enterprise_id)
  AND CASE WHEN sqlc.narg(org_id)::uuid IS NULL THEN p.org_id IS NULL ELSE p.org_id = sqlc.narg(org_id)::uuid END;

-- name: SetLicencePolicy :exec
INSERT INTO licence_policies (enterprise_id, org_id, rules, unlisted, unknown, ignored, skip_development, updated_by, updated_at)
VALUES (sqlc.arg(enterprise_id), sqlc.narg(org_id)::uuid, sqlc.arg(rules), sqlc.arg(unlisted), sqlc.arg(unknown),
  sqlc.arg(ignored)::text[], sqlc.arg(skip_development), hagane_current_principal(), sqlc.arg(now))
ON CONFLICT (org_id) WHERE org_id IS NOT NULL DO UPDATE SET rules = EXCLUDED.rules, unlisted = EXCLUDED.unlisted,
  unknown = EXCLUDED.unknown, ignored = EXCLUDED.ignored, skip_development = EXCLUDED.skip_development,
  updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at;

-- name: SetEnterpriseLicencePolicy :exec
INSERT INTO licence_policies (enterprise_id, org_id, rules, unlisted, unknown, ignored, skip_development, updated_by, updated_at)
VALUES (sqlc.arg(enterprise_id), NULL, sqlc.arg(rules), sqlc.arg(unlisted), sqlc.arg(unknown),
  sqlc.arg(ignored)::text[], sqlc.arg(skip_development), hagane_current_principal(), sqlc.arg(now))
ON CONFLICT (enterprise_id) WHERE org_id IS NULL DO UPDATE SET rules = EXCLUDED.rules, unlisted = EXCLUDED.unlisted,
  unknown = EXCLUDED.unknown, ignored = EXCLUDED.ignored, skip_development = EXCLUDED.skip_development,
  updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at;

-- name: DeleteLicencePolicy :execrows
DELETE FROM licence_policies
WHERE enterprise_id = sqlc.arg(enterprise_id)
  AND CASE WHEN sqlc.narg(org_id)::uuid IS NULL THEN org_id IS NULL ELSE org_id = sqlc.narg(org_id)::uuid END;

-- name: RepoLicencePolicies :many
-- The policies that apply to a repo: its enterprise's, then its org's.
SELECT p.*, CASE WHEN p.org_id IS NULL THEN 'enterprise' ELSE 'org' END::text AS level,
  CASE WHEN p.org_id IS NULL THEN e.slug ELSE o.login END::text AS layer_name
FROM repos r JOIN licence_policies p ON p.enterprise_id = r.enterprise_id AND (p.org_id IS NULL OR p.org_id = r.org_id)
  JOIN enterprises e ON e.id = r.enterprise_id JOIN orgs o ON o.id = r.org_id
WHERE r.id = sqlc.arg(repo_id)
ORDER BY p.org_id NULLS FIRST;
