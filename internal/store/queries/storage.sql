-- name: OrgStorageState :one
-- An org's total and limit (0: none), for any caller: before an upload.
SELECT used::bigint AS used, quota::bigint AS quota, quota_from::text AS quota_from, warn_percent::int AS warn_percent,
  level::text AS level, coalesce(reconciled_at, 'epoch')::timestamptz AS reconciled_at
FROM hagane_org_storage_state(sqlc.arg(org)::uuid, sqlc.arg(instance_quota)::bigint);

-- name: RepoOrgStorageState :one
-- The same for a repo's org.
SELECT s.used::bigint AS used, s.quota::bigint AS quota, s.org_id::uuid AS org_id
FROM hagane_repo_org_storage_state(sqlc.arg(repo)::uuid, sqlc.arg(instance_quota)::bigint) s;

-- name: GitdbOrgStorageState :one
-- The same for a repo by gitdb's id (the policy hook).
SELECT s.used::bigint AS used, s.quota::bigint AS quota
FROM hagane_gitdb_org_storage_state(sqlc.arg(repo)::bigint, sqlc.arg(instance_quota)::bigint) s;

-- name: OrgStorageUsage :many
SELECT category::text AS category, bytes::bigint AS bytes FROM hagane_org_storage_usage(sqlc.arg(org)::uuid);

-- name: OrgStorageReconcile :one
SELECT hagane_org_storage_reconcile(sqlc.arg(org)::uuid, sqlc.narg(git)::bigint, sqlc.arg(now)::timestamptz)::bigint AS drift;

-- name: OrgStorageDue :many
SELECT org_id::uuid AS org_id, gitdb_ids::bigint[] AS gitdb_ids
FROM hagane_org_storage_due(sqlc.arg(before)::timestamptz, sqlc.arg(lim)::int);

-- name: OrgStorageLevels :one
SELECT hagane_org_storage_levels(sqlc.arg(instance_quota)::bigint, sqlc.arg(now)::timestamptz)::int AS changed;

-- name: StorageSettings :one
-- default_quota -1: none set (the instance's).
SELECT coalesce(default_quota, -1)::bigint AS default_quota, warn_percent::int AS warn_percent FROM hagane_storage_settings(sqlc.arg(enterprise)::uuid);

-- name: SetStorageSettings :one
SELECT coalesce(was_quota, -1)::bigint AS was_quota, was_warn::int AS was_warn
FROM hagane_set_storage_settings(sqlc.arg(enterprise)::uuid, sqlc.narg(default_quota)::bigint, sqlc.arg(warn_percent)::int, sqlc.arg(now)::timestamptz);

-- name: EnterpriseStorageOrgs :many
SELECT org_id::uuid AS org_id, login::text AS login, used::bigint AS used, quota::bigint AS quota, quota_from::text AS quota_from,
  coalesce(override, -1)::bigint AS override, level::text AS level, coalesce(reconciled_at, 'epoch')::timestamptz AS reconciled_at
FROM hagane_enterprise_storage_orgs(sqlc.arg(enterprise)::uuid, sqlc.arg(instance_quota)::bigint, sqlc.arg(after)::text, sqlc.arg(lim)::int);

-- name: SetOrgStorageQuota :one
SELECT problem::text AS problem, coalesce(was, -1)::bigint AS was, coalesce(org, '00000000-0000-0000-0000-000000000000')::uuid AS org
FROM hagane_set_org_storage_quota(sqlc.arg(enterprise)::uuid, sqlc.arg(login)::text, sqlc.narg(quota)::bigint);
