-- Rulesets, under RLS. level picks the layer: enterprise (org_id and
-- repo_id NULL), org (org_id) or repo (repo_id).

-- name: ListRulesets :many
SELECT * FROM rulesets
WHERE enterprise_id = sqlc.arg(enterprise_id) AND deleted_at IS NULL
  AND CASE sqlc.arg(level)::text
    WHEN 'org' THEN org_id = sqlc.narg(org_id)::uuid
    WHEN 'repo' THEN repo_id = sqlc.narg(repo_id)::uuid
    ELSE org_id IS NULL AND repo_id IS NULL END
  AND (sqlc.narg(id)::uuid IS NULL OR id = sqlc.narg(id)::uuid)
  AND (created_at, id) > (sqlc.arg(after_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY created_at, id
LIMIT sqlc.arg(lim);

-- name: CreateRuleset :one
INSERT INTO rulesets (enterprise_id, org_id, repo_id, name, target, enforcement, ref_include, ref_exclude,
  repo_include, repo_exclude, prop_include, prop_exclude, rules, bypass, created_by, created_at, updated_at)
VALUES (sqlc.arg(enterprise_id), sqlc.narg(org_id)::uuid, sqlc.narg(repo_id)::uuid, sqlc.arg(name), sqlc.arg(target),
  sqlc.arg(enforcement), sqlc.arg(ref_include), sqlc.arg(ref_exclude), sqlc.arg(repo_include), sqlc.arg(repo_exclude),
  sqlc.arg(prop_include)::jsonb, sqlc.arg(prop_exclude)::jsonb,
  sqlc.arg(rules), sqlc.arg(bypass), hagane_current_principal(), sqlc.arg(now), sqlc.arg(now))
RETURNING id;

-- name: UpdateRuleset :exec
UPDATE rulesets SET name = sqlc.arg(name), target = sqlc.arg(target), enforcement = sqlc.arg(enforcement),
  ref_include = sqlc.arg(ref_include), ref_exclude = sqlc.arg(ref_exclude), repo_include = sqlc.arg(repo_include),
  repo_exclude = sqlc.arg(repo_exclude), prop_include = sqlc.arg(prop_include)::jsonb, prop_exclude = sqlc.arg(prop_exclude)::jsonb,
  rules = sqlc.arg(rules), bypass = sqlc.arg(bypass), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: DeleteRuleset :exec
UPDATE rulesets SET deleted_at = sqlc.arg(now)::timestamptz WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: OrgEnterprise :one
SELECT enterprise_id FROM orgs WHERE id = sqlc.arg(id);

-- name: RepoRulesets :many
-- The rulesets that may apply to the repo, as the request's principal.
SELECT id::uuid AS id, name::text AS name, level::text AS level, target::text AS target,
  enforcement::text AS enforcement, ref_include::text[] AS ref_include, ref_exclude::text[] AS ref_exclude,
  repo_include::text[] AS repo_include, repo_exclude::text[] AS repo_exclude, rules::jsonb AS rules,
  bypassed::boolean AS bypassed
FROM hagane_repo_rulesets(hagane_current_principal(), sqlc.arg(repo_id)::uuid);

-- name: GitdbRulesets :many
-- The same, by gitdb's ids, for the AuthzProvider.
SELECT id::uuid AS id, name::text AS name, level::text AS level, target::text AS target,
  enforcement::text AS enforcement, ref_include::text[] AS ref_include, ref_exclude::text[] AS ref_exclude,
  repo_include::text[] AS repo_include, repo_exclude::text[] AS repo_exclude, rules::jsonb AS rules,
  bypassed::boolean AS bypassed, repo_name::text AS repo_name
FROM hagane_gitdb_rulesets(sqlc.arg(principal)::bigint, sqlc.arg(repo)::bigint);

-- name: AuditRulesetEvaluated :exec
SELECT hagane_audit_ruleset_evaluated(sqlc.arg(principal)::bigint, sqlc.arg(repo)::bigint, sqlc.arg(ruleset_id)::uuid,
  sqlc.arg(op)::text, sqlc.arg(ref)::text, sqlc.arg(rule)::text, sqlc.arg(at)::timestamptz);

-- name: FindPrincipalIn :one
-- A live user or bot of the enterprise, by login.
SELECT id FROM principals
WHERE enterprise_id = sqlc.arg(enterprise_id) AND lower(login) = lower(sqlc.arg(login)) AND kind IN ('user', 'bot') AND deleted_at IS NULL;

-- name: GitdbServiceRulesets :many
-- The rulesets on a repo for Hagane's own writes, which bypass none.
SELECT id::uuid AS id, name::text AS name, level::text AS level, target::text AS target,
  enforcement::text AS enforcement, ref_include::text[] AS ref_include, ref_exclude::text[] AS ref_exclude,
  repo_include::text[] AS repo_include, repo_exclude::text[] AS repo_exclude, rules::jsonb AS rules,
  bypassed::boolean AS bypassed, repo_name::text AS repo_name, default_branch::text AS default_branch
FROM hagane_gitdb_service_rulesets(sqlc.arg(repo)::bigint);

-- name: FindWriterIn :one
-- A live user, bot or agent of the enterprise, by login and kind: a
-- required_evidence rule's writer.
SELECT id FROM principals
WHERE enterprise_id = sqlc.arg(enterprise_id) AND lower(login) = lower(sqlc.arg(login)) AND kind = sqlc.arg(kind)::text AND deleted_at IS NULL;
