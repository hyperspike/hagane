-- Every query runs as hagane_app inside store.Tx, so RLS applies: a repo
-- the caller can't see is simply absent.

-- name: AuthorizeRepo :one
SELECT repo_id::uuid AS repo_id, deleted::boolean AS deleted, effective::text[] AS effective, held::text[] AS held,
  sso::text AS sso
FROM hagane_authorize_repo(sqlc.arg(owner)::text, sqlc.arg(name)::text, sqlc.narg(id)::uuid);

-- name: AuthorizeOrg :one
SELECT org_id::uuid AS org_id, effective::text[] AS effective, held::text[] AS held, sso::text AS sso
FROM hagane_authorize_org(sqlc.arg(login)::text);

-- name: GetRepo :one
SELECT r.*, o.login AS owner_login, o.gitdb_org, o.personal_principal_id AS owner_user
FROM repos r JOIN orgs o ON o.id = r.org_id
WHERE r.id = $1;

-- name: ListOrgRepos :many
-- One page of an org's repos by name, live or deleted, holding the
-- permission need. RLS and the permission filter both run in the query, so
-- a page is never short.
SELECT r.*, o.login AS owner_login, o.gitdb_org, o.personal_principal_id AS owner_user
FROM repos r JOIN orgs o ON o.id = r.org_id
WHERE r.org_id = sqlc.arg(org_id)
  AND (r.deleted_at IS NOT NULL) = sqlc.arg(deleted)::boolean
  AND r.name COLLATE "C" > sqlc.arg(after)::text
  AND sqlc.arg(need)::text = ANY(hagane_request_repo_perms(r.id))
ORDER BY r.name COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: GetOrg :one
SELECT * FROM orgs WHERE id = $1;

-- name: CreateRepo :exec
-- No RETURNING: it would be checked against the read policy, whose
-- permission function can't see a row its own statement inserts. Read it
-- back with GetRepo.
INSERT INTO repos (id, enterprise_id, org_id, name, description, visibility, default_branch,
  object_format, created_at, updated_at)
SELECT sqlc.arg(id), o.enterprise_id, o.id, sqlc.arg(name), sqlc.arg(description), sqlc.arg(visibility),
  sqlc.arg(default_branch), sqlc.arg(object_format), sqlc.arg(now), sqlc.arg(now)
FROM orgs o WHERE o.id = sqlc.arg(org_id);

-- name: UpdateRepo :one
-- A compare-and-set on version (If-Match). No row means the version moved.
UPDATE repos SET
  name           = coalesce(sqlc.narg(name), name),
  description    = coalesce(sqlc.narg(description), description),
  visibility     = coalesce(sqlc.narg(visibility), visibility),
  default_branch = coalesce(sqlc.narg(default_branch), default_branch),
  archived       = coalesce(sqlc.narg(archived), archived),
  is_template    = coalesce(sqlc.narg(is_template), is_template),
  version        = version + 1,
  updated_at     = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND version = sqlc.arg(version)
RETURNING *;

-- name: SetDefaultBranch :exec
UPDATE repos SET default_branch = sqlc.arg(default_branch), version = version + 1, updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: SoftDeleteRepo :exec
UPDATE repos SET deleted_at = sqlc.arg(now)::timestamptz, version = version + 1
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: RestoreRepo :one
UPDATE repos SET deleted_at = NULL, version = version + 1, updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND deleted_at IS NOT NULL
RETURNING *;

-- name: GetIdempotencyKey :one
SELECT resource_id FROM idempotency_keys
WHERE principal_id = sqlc.arg(principal_id) AND key = sqlc.arg(key) AND operation = sqlc.arg(operation);

-- name: PutIdempotencyKey :exec
INSERT INTO idempotency_keys (principal_id, key, operation, resource_id)
VALUES (sqlc.arg(principal_id), sqlc.arg(key), sqlc.arg(operation), sqlc.arg(resource_id));

-- name: ListDeletedBranches :many
SELECT * FROM deleted_branches
WHERE repo_id = sqlc.arg(repo_id) AND name COLLATE "C" > sqlc.arg(after)::text
ORDER BY name COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: GetDeletedBranch :one
SELECT * FROM deleted_branches WHERE repo_id = $1 AND name = $2;

-- name: PutDeletedBranch :exec
INSERT INTO deleted_branches (repo_id, name, commit_id, deleted_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(name), sqlc.arg(commit_id), sqlc.arg(deleted_at))
ON CONFLICT (repo_id, name) DO UPDATE SET commit_id = excluded.commit_id, deleted_at = excluded.deleted_at;

-- name: DropDeletedBranch :exec
DELETE FROM deleted_branches WHERE repo_id = $1 AND name = $2;

-- name: SetRepoGitdbID :exec
UPDATE repos SET gitdb_id = sqlc.arg(gitdb_id)::bigint WHERE id = sqlc.arg(id) AND gitdb_id IS NULL;

-- name: SetRepoTopics :one
-- Topics change the repo, so its version (ETag) moves too.
UPDATE repos SET topics = sqlc.arg(topics)::text[], version = version + 1, updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL
RETURNING topics;

-- name: CreateFork :exec
-- As CreateRepo, for a fork of src.
INSERT INTO repos (id, enterprise_id, org_id, name, description, visibility, default_branch,
  object_format, created_at, updated_at, fork_of, fork_root)
SELECT sqlc.arg(id), o.enterprise_id, o.id, sqlc.arg(name), sqlc.arg(description), sqlc.arg(visibility),
  sqlc.arg(default_branch), sqlc.arg(object_format), sqlc.arg(now), sqlc.arg(now), sqlc.arg(src)::uuid, sqlc.arg(root)::uuid
FROM orgs o WHERE o.id = sqlc.arg(org_id);

-- name: ListForks :many
SELECT r.*, o.login AS owner_login, o.gitdb_org, o.personal_principal_id AS owner_user
FROM repos r JOIN orgs o ON o.id = r.org_id
WHERE r.fork_of = sqlc.arg(src) AND r.deleted_at IS NULL
  AND (o.login, r.name) > (sqlc.arg(after_owner)::text, sqlc.arg(after_name)::text)
  AND 'repo.metadata.read' = ANY(hagane_request_repo_perms(r.id))
ORDER BY o.login, r.name
LIMIT sqlc.arg(lim);

-- name: CountForks :one
-- How many of a repo's forks the caller can see, as ListForks lists them.
SELECT count(*) FROM repos r
WHERE r.fork_of = sqlc.arg(src) AND r.deleted_at IS NULL
  AND 'repo.metadata.read' = ANY(hagane_request_repo_perms(r.id));

-- name: RepoByName :one
-- A repo by owner and name, as the caller sees it.
SELECT r.*, o.login AS owner_login, o.gitdb_org, o.personal_principal_id AS owner_user
FROM repos r JOIN orgs o ON o.id = r.org_id
WHERE lower(o.login) = lower(sqlc.arg(owner)::text) AND lower(r.name) = lower(sqlc.arg(name)::text) AND r.deleted_at IS NULL;

-- name: RequestRepoPerms :one
SELECT hagane_request_repo_perms(sqlc.arg(repo_id)::uuid)::text[] AS perms;

-- name: PersonalOrg :one
-- The caller's personal org, made the first time: see 00074.
SELECT hagane_personal_org(sqlc.arg(at)::timestamptz)::uuid AS id;

-- name: PersonalOrgOf :one
-- A user's personal org by their login, if they have one.
SELECT o.id FROM orgs o JOIN principals p ON p.id = o.personal_principal_id
WHERE lower(p.login) = lower(sqlc.arg(login)::text) AND p.deleted_at IS NULL AND o.deleted_at IS NULL;
