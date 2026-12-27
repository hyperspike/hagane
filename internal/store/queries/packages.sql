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
-- A layer's size; -1 when the repo doesn't have it. One freed since
-- freed_since is there for those who may push.
SELECT coalesce(hagane_package_blob(sqlc.arg(repo)::uuid, sqlc.arg(digest)::text, sqlc.narg(freed_since)::timestamptz), -1)::bigint;

-- name: PackageBytes :one
SELECT hagane_package_bytes(sqlc.arg(repo)::uuid)::bigint;

-- name: PackageAddBlob :one
SELECT hagane_package_add_blob(sqlc.arg(repo)::uuid, sqlc.arg(digest)::text, sqlc.arg(size)::bigint, sqlc.arg(quota)::bigint,
  sqlc.arg(now)::timestamptz)::boolean;

-- name: PackageGarbageNext :one
SELECT repo_id::uuid AS repo_id, image::text AS image, digest::text AS digest FROM hagane_package_garbage_next(sqlc.arg(now)::timestamptz);

-- name: PackageGarbageLater :exec
SELECT hagane_package_garbage_later(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(due)::timestamptz);

-- name: PackageGarbageDone :exec
SELECT hagane_package_garbage_done(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text);

-- name: PackageForgetBlobs :one
-- The schema owner's.
SELECT hagane_package_forget_blobs(sqlc.arg(now)::timestamptz)::bigint;

-- name: PackageCheck :one
SELECT hagane_package_check(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(size)::bigint, sqlc.arg(layers)::text[],
  sqlc.arg(children)::text[], sqlc.arg(tag)::text, sqlc.arg(quota)::bigint, sqlc.arg(now)::timestamptz)::text;

-- name: PackagePut :one
SELECT refused::text AS refused, published::boolean AS published, tagged::boolean AS tagged, previous::text AS previous
FROM hagane_package_put(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(media_type)::text,
  sqlc.arg(artifact_type)::text, sqlc.arg(subject)::text, sqlc.arg(size)::bigint, sqlc.arg(annotations)::jsonb,
  sqlc.arg(layers)::text[], sqlc.arg(children)::text[], sqlc.arg(platforms)::text[], sqlc.arg(tag)::text, sqlc.arg(quota)::bigint,
  sqlc.arg(now)::timestamptz);

-- name: PackageList :many
-- One repo's packages, or with no repo, an org's.
SELECT repo_id::uuid AS repo_id, owner::text AS owner, repo::text AS repo, image::text AS image, tag_count::bigint AS tag_count,
  latest_tag::text AS latest_tag, latest_digest::text AS latest_digest, updated_at::timestamptz AS updated_at
FROM hagane_package_list(sqlc.narg(org)::uuid, sqlc.narg(repo_id)::uuid, sqlc.arg(lim)::int, sqlc.arg(off)::int);

-- name: PackageVersions :many
SELECT digest::text AS digest, media_type::text AS media_type, artifact_type::text AS artifact_type, subject::text AS subject,
  bytes::bigint AS bytes, annotations::jsonb AS annotations, children::text[] AS children, platforms::text[] AS platforms, tags::text[] AS tags,
  coalesce(pushed_by, '00000000-0000-0000-0000-000000000000')::uuid AS pushed_by,
  coalesce(on_behalf_of, '00000000-0000-0000-0000-000000000000')::uuid AS on_behalf_of,
  coalesce(run_number, 0)::bigint AS run_number, workflow::text AS workflow, commit_sha::text AS commit_sha, created_at::timestamptz AS created_at
FROM hagane_package_versions(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(lim)::int, sqlc.arg(off)::int);

-- name: PackageTagList :many
SELECT tag::text AS tag, digest::text AS digest, coalesce(moved_by, '00000000-0000-0000-0000-000000000000')::uuid AS moved_by,
  moved_at::timestamptz AS moved_at, immutable::boolean AS immutable
FROM hagane_package_tag_list(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(tag)::text, sqlc.arg(lim)::int, sqlc.arg(off)::int);

-- name: PackagePoint :one
SELECT refused::text AS refused, tagged::boolean AS tagged, previous::text AS previous
FROM hagane_package_point(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(tag)::text, sqlc.arg(digest)::text, sqlc.arg(now)::timestamptz);

-- name: PackageUntag :one
SELECT hagane_package_untag(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(tag)::text)::text;

-- name: PackageDelete :one
SELECT refused::text AS refused, digests::text[] AS digests, tags::text[] AS tags
FROM hagane_package_delete(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(now)::timestamptz);

-- name: PackageSettings :one
SELECT immutable_tags::text[] AS immutable_tags, used::bigint AS used, retention::jsonb AS retention, org_retention::jsonb AS org_retention
FROM hagane_package_settings(sqlc.arg(repo)::uuid);

-- name: PackageSetSettings :exec
SELECT hagane_package_set_settings(sqlc.arg(repo)::uuid, sqlc.arg(immutable_tags)::text[], sqlc.narg(retention)::jsonb);

-- name: PackageRetain :one
SELECT hagane_package_retain(sqlc.arg(now)::timestamptz, sqlc.arg(round)::timestamptz, sqlc.arg(lim)::int)::bigint AS n;

-- name: OrgPackageSettings :one
SELECT hagane_org_package_settings(sqlc.arg(org)::uuid)::jsonb AS retention;

-- name: SetOrgPackageSettings :one
SELECT hagane_set_org_package_settings(sqlc.arg(org)::uuid, sqlc.narg(retention)::jsonb)::jsonb AS was;

-- name: RegistryWindow :one
SELECT coalesce(hagane_registry_window(sqlc.arg(now)::timestamptz), 'epoch')::timestamptz AS open_until;

-- name: RegistryWindowSet :one
SELECT coalesce(hagane_registry_window_set(sqlc.narg(until)::timestamptz, sqlc.arg(by)::text, sqlc.arg(now)::timestamptz), 'epoch')::timestamptz AS was;

-- name: PackageLease :one
SELECT hagane_package_lease(sqlc.arg(repo)::uuid, sqlc.arg(digests)::text[], sqlc.arg(now)::timestamptz)::bigint[] AS ids;

-- name: PackageUnlease :exec
SELECT hagane_package_unlease(sqlc.arg(ids)::bigint[], sqlc.arg(now)::timestamptz);

-- name: PackageUnnamed :one
SELECT hagane_package_unnamed(sqlc.arg(digests)::text[], sqlc.arg(freed_since)::timestamptz, sqlc.arg(now)::timestamptz)::text[] AS digests;

-- name: PackageCollect :one
SELECT hagane_package_collect(sqlc.arg(digest)::text, sqlc.arg(freed_since)::timestamptz, sqlc.arg(now)::timestamptz)::boolean AS unnamed;
