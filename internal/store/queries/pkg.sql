-- Package registries' core (00310, docs/design/packages.md).

-- name: PkgJobRepo :one
-- The repo of the job whose token the caller is; the zero id for none.
SELECT coalesce(hagane_pkg_job_repo(), '00000000-0000-0000-0000-000000000000')::uuid AS repo_id;

-- name: PkgLocate :one
SELECT id::uuid AS id, repo_id::uuid AS repo_id, updated_at::timestamptz AS updated_at
FROM hagane_pkg_locate(sqlc.arg(org)::uuid, sqlc.arg(format)::text, sqlc.arg(name)::text);

-- name: PkgID :one
SELECT coalesce(hagane_pkg_id(sqlc.arg(repo)::uuid, sqlc.arg(format)::text, sqlc.arg(name)::text),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: PkgPublish :one
SELECT refused::text AS refused, coalesce(package_id, '00000000-0000-0000-0000-000000000000')::uuid AS package_id,
  coalesce(version_id, '00000000-0000-0000-0000-000000000000')::uuid AS version_id, staged::boolean AS staged,
  linked::boolean AS linked, tags::text[] AS tags, previous::text[] AS previous
FROM hagane_pkg_publish(sqlc.arg(repo)::uuid, sqlc.arg(format)::text, sqlc.arg(name)::text, sqlc.arg(version)::text,
  sqlc.arg(metadata)::jsonb, sqlc.arg(fresh)::boolean, sqlc.arg(tags)::text[], sqlc.arg(filenames)::text[], sqlc.arg(keys)::text[],
  sqlc.arg(sizes)::bigint[], sqlc.arg(sha1s)::text[], sqlc.arg(md5s)::text[], sqlc.arg(sha256s)::text[], sqlc.arg(sha512s)::text[],
  sqlc.arg(types)::text[], sqlc.arg(quota)::bigint, sqlc.arg(now)::timestamptz);

-- name: PkgTag :one
SELECT refused::text AS refused, tagged::boolean AS tagged, previous::text AS previous
FROM hagane_pkg_tag(sqlc.arg(id)::uuid, sqlc.arg(tag)::text, sqlc.arg(version)::text, sqlc.arg(approvable)::boolean, sqlc.arg(now)::timestamptz);

-- name: PkgUntag :one
SELECT hagane_pkg_untag(sqlc.arg(id)::uuid, sqlc.arg(tag)::text, sqlc.arg(now)::timestamptz)::text AS version;

-- name: PkgDeprecate :one
SELECT present::boolean AS found, changed::boolean AS changed
FROM hagane_pkg_deprecate(sqlc.arg(id)::uuid, sqlc.arg(version)::text, sqlc.narg(message)::text, sqlc.arg(now)::timestamptz);

-- name: PkgRelease :one
SELECT refused::text AS refused, tags::text[] AS tags, previous::text[] AS previous
FROM hagane_pkg_release(sqlc.arg(id)::uuid, sqlc.arg(version)::text, sqlc.narg(tags)::text[], sqlc.arg(now)::timestamptz);

-- name: PkgDelete :one
SELECT refused::text AS refused, versions::text[] AS versions, tags::text[] AS tags, files::bigint AS files
FROM hagane_pkg_delete(sqlc.arg(id)::uuid, sqlc.arg(version)::text, sqlc.arg(now)::timestamptz);

-- name: PkgVersions :many
SELECT id::uuid AS id, version::text AS version, metadata::jsonb AS metadata, (released_at IS NOT NULL)::boolean AS released,
  coalesce(released_at, created_at)::timestamptz AS released_at, staged_tags::text[] AS staged_tags,
  (deprecated IS NOT NULL)::boolean AS is_deprecated, coalesce(deprecated, '')::text AS deprecated, tags::text[] AS tags, files::jsonb AS files,
  coalesce(published_by, '00000000-0000-0000-0000-000000000000')::uuid AS published_by,
  coalesce(on_behalf_of, '00000000-0000-0000-0000-000000000000')::uuid AS on_behalf_of,
  coalesce(run_number, 0)::bigint AS run_number, workflow::text AS workflow, commit_sha::text AS commit_sha, created_at::timestamptz AS created_at
FROM hagane_pkg_versions(sqlc.arg(id)::uuid, sqlc.arg(version)::text, sqlc.arg(staged)::boolean, sqlc.arg(lim)::int, sqlc.arg(off)::int);

-- name: PkgTags :many
SELECT tag::text AS tag, version::text AS version, coalesce(moved_by, '00000000-0000-0000-0000-000000000000')::uuid AS moved_by,
  moved_at::timestamptz AS moved_at
FROM hagane_pkg_tags(sqlc.arg(id)::uuid);

-- name: PkgFile :one
SELECT version::text AS version, blob_key::text AS blob_key, size::bigint AS size, sha1::text AS sha1, sha256::text AS sha256,
  sha512::text AS sha512, content_type::text AS content_type, released::boolean AS released
FROM hagane_pkg_file(sqlc.arg(id)::uuid, sqlc.arg(filename)::text);

-- name: PkgList :many
-- One repo's packages of a format, or with no repo, an org's.
SELECT id::uuid AS id, repo_id::uuid AS repo_id, owner::text AS owner, repo::text AS repo, name::text AS name, latest::text AS latest,
  description::text AS description, version_count::bigint AS version_count, updated_at::timestamptz AS updated_at
FROM hagane_pkg_list(sqlc.narg(org)::uuid, sqlc.narg(repo_id)::uuid, sqlc.arg(format)::text, sqlc.arg(q)::text, sqlc.arg(lim)::int, sqlc.arg(off)::int);

-- name: PkgMove :one
SELECT coalesce(hagane_pkg_move(sqlc.arg(org)::uuid, sqlc.arg(format)::text, sqlc.arg(name)::text, sqlc.arg(repo)::uuid, sqlc.arg(now)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS was;
