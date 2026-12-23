-- name: RegistryCredential :one
SELECT credential_id::uuid AS credential_id, credential_kind::text AS credential_kind,
  permissions::text[] AS permissions, repo_ids::uuid[] AS repo_ids, principal_id::uuid AS principal_id,
  login::text AS login, kind::text AS kind, enterprise_id::uuid AS enterprise_id,
  coalesce(on_behalf_of, '00000000-0000-0000-0000-000000000000')::uuid AS on_behalf_of,
  on_behalf_login::text AS on_behalf_login
FROM hagane_registry_credential(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: HasPackage :one
SELECT (hagane_package_id(sqlc.arg(repo)::uuid, sqlc.arg(image)::text) IS NOT NULL)::boolean;

-- name: PackageFind :one
-- The digest of the manifest a tag or a digest names; '' for none.
SELECT coalesce(hagane_package_find(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(ref)::text), '')::text;

-- name: PackageTags :many
SELECT tag::text AS tag FROM hagane_package_tags(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(after)::text, sqlc.arg(lim)::int);

-- name: PackageReferrers :many
SELECT digest::text AS digest, media_type::text AS media_type, artifact_type::text AS artifact_type, size::bigint AS size,
  annotations::jsonb AS annotations, more::boolean AS more
FROM hagane_package_referrers(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(subject)::text, sqlc.arg(artifact_type)::text,
  sqlc.arg(after)::text, sqlc.arg(lim)::int);

-- name: PackageBlob :one
-- A layer's size; -1 when the repo doesn't have it.
SELECT coalesce(hagane_package_blob(sqlc.arg(repo)::uuid, sqlc.arg(digest)::text), -1)::bigint;

-- name: PackageBytes :one
SELECT hagane_package_bytes(sqlc.arg(repo)::uuid)::bigint;

-- name: PackageAddBlob :one
SELECT hagane_package_add_blob(sqlc.arg(repo)::uuid, sqlc.arg(digest)::text, sqlc.arg(size)::bigint, sqlc.arg(quota)::bigint,
  sqlc.arg(now)::timestamptz)::boolean;

-- name: PackageGarbage :many
SELECT repo_id::uuid AS repo_id, image::text AS image, digest::text AS digest
FROM hagane_package_garbage(sqlc.arg(lim)::int, sqlc.arg(now)::timestamptz);

-- name: PackageGarbageDone :exec
SELECT hagane_package_garbage_done(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text);

-- name: PackageForgetBlobs :one
-- The schema owner's.
SELECT hagane_package_forget_blobs(sqlc.arg(now)::timestamptz)::bigint;

-- name: PackageCheck :one
SELECT hagane_package_check(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(size)::bigint, sqlc.arg(layers)::text[], sqlc.arg(children)::text[],
  sqlc.arg(quota)::bigint)::text;

-- name: PackagePut :one
SELECT refused::text AS refused, published::boolean AS published, tagged::boolean AS tagged, previous::text AS previous
FROM hagane_package_put(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(media_type)::text,
  sqlc.arg(artifact_type)::text, sqlc.arg(subject)::text, sqlc.arg(size)::bigint, sqlc.arg(annotations)::jsonb,
  sqlc.arg(layers)::text[], sqlc.arg(children)::text[], sqlc.arg(tag)::text, sqlc.arg(quota)::bigint, sqlc.arg(now)::timestamptz);
