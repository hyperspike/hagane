-- The dependency proxy (00332, docs/design/dependency-proxy.md).

-- name: ProxyUpstream :one
SELECT route::text AS route, coalesce(id, '00000000-0000-0000-0000-000000000000')::uuid AS id, coalesce(url, '')::text AS url,
  coalesce(username, '')::text AS username, coalesce(password, '')::text AS password, coalesce(images, '{}')::text[] AS images,
  coalesce(tag_ttl, 0)::int AS tag_ttl
FROM hagane_proxy_upstream(sqlc.arg(org)::text, sqlc.arg(alias)::text);

-- name: ProxyFind :many
SELECT digest::text AS digest, media_type::text AS media_type, body::bytea AS body, checked_at::timestamptz AS checked_at
FROM hagane_proxy_find(sqlc.arg(upstream)::uuid, sqlc.arg(image)::text, sqlc.arg(ref)::text, sqlc.arg(now)::timestamptz);

-- name: ProxyChecked :exec
SELECT hagane_proxy_checked(sqlc.arg(upstream)::uuid, sqlc.arg(image)::text, sqlc.arg(tag)::text, sqlc.arg(now)::timestamptz);

-- name: ProxyUntag :exec
SELECT hagane_proxy_untag(sqlc.arg(upstream)::uuid, sqlc.arg(image)::text, sqlc.arg(tag)::text);

-- name: ProxyPut :one
SELECT hagane_proxy_put(sqlc.arg(upstream)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(media_type)::text,
  sqlc.arg(body)::bytea, sqlc.arg(tag)::text, sqlc.arg(quota)::bigint, sqlc.arg(now)::timestamptz)::boolean AS stored;

-- name: ProxyBlob :one
SELECT hagane_proxy_blob(sqlc.arg(upstream)::uuid, sqlc.arg(digest)::text, sqlc.arg(now)::timestamptz)::bigint AS size;

-- name: ProxyBlobElsewhere :one
SELECT coalesce(upstream_id, '00000000-0000-0000-0000-000000000000')::uuid AS upstream_id, coalesce(size, -1)::bigint AS size
FROM hagane_proxy_blob_elsewhere(sqlc.arg(upstream)::uuid, sqlc.arg(digest)::text);

-- name: ProxyAddBlob :one
SELECT hagane_proxy_add_blob(sqlc.arg(upstream)::uuid, sqlc.arg(digest)::text, sqlc.arg(size)::bigint, sqlc.arg(quota)::bigint,
  sqlc.arg(now)::timestamptz)::boolean AS stored;

-- name: ProxyForgetBlob :exec
SELECT hagane_proxy_forget_blob(sqlc.arg(upstream)::uuid, sqlc.arg(digest)::text);

-- name: ProxyLease :one
SELECT hagane_proxy_lease(sqlc.arg(upstream)::uuid, sqlc.arg(digests)::text[], sqlc.arg(now)::timestamptz)::bigint[] AS ids;

-- name: ProxyExpire :one
SELECT tags::bigint AS tags, manifests::bigint AS manifests, blobs::bigint AS blobs FROM hagane_proxy_expire(sqlc.arg(now)::timestamptz);

-- name: PackageUpstreams :many
SELECT coalesce(id, '00000000-0000-0000-0000-000000000000')::uuid AS id, alias::text AS alias, url::text AS url, enabled::boolean AS enabled,
  username::text AS username, has_password::boolean AS has_password, images::text[] AS images, blocked::text[] AS blocked,
  tag_ttl::int AS tag_ttl, cache_days::int AS cache_days, coalesce(created_at, 'epoch')::timestamptz AS created_at, coalesce(updated_at, 'epoch')::timestamptz AS updated_at,
  used::bigint AS used
FROM hagane_package_upstreams(sqlc.arg(org)::uuid, sqlc.arg(format)::text);

-- name: SetPackageUpstream :one
SELECT coalesce(was, 'null')::jsonb AS was, became::jsonb AS became
FROM hagane_set_package_upstream(sqlc.arg(org)::uuid, sqlc.arg(id)::uuid, sqlc.arg(format)::text, sqlc.arg(alias)::text, sqlc.arg(url)::text,
  sqlc.arg(enabled)::boolean, sqlc.arg(username)::text, sqlc.narg(password)::text, sqlc.arg(keep_password)::boolean, sqlc.arg(images)::text[],
  sqlc.arg(blocked)::text[], sqlc.arg(tag_ttl)::int, sqlc.arg(cache_days)::int, sqlc.arg(now)::timestamptz);

-- name: DeletePackageUpstream :one
SELECT coalesce(hagane_delete_package_upstream(sqlc.arg(org)::uuid, sqlc.arg(format)::text, sqlc.arg(alias)::text), 'null')::jsonb AS was;

-- Package upstreams (00336): npm, PyPI and Maven.

-- name: PkgUpstream :many
SELECT route::text AS route, coalesce(id, '00000000-0000-0000-0000-000000000000')::uuid AS id, coalesce(alias, '')::text AS alias,
  coalesce(url, '')::text AS url, coalesce(username, '')::text AS username, coalesce(password, '')::text AS password,
  coalesce(images, '{}')::text[] AS images, coalesce(blocked, '{}')::text[] AS blocked, coalesce(tag_ttl, 0)::int AS tag_ttl
FROM hagane_pkg_upstream(sqlc.arg(org)::text, sqlc.arg(format)::text, sqlc.arg(name)::text);

-- name: ProxyDoc :many
SELECT body::bytea AS body, etag::text AS etag, last_modified::text AS last_modified, base_url::text AS base_url, checked_at::timestamptz AS checked_at
FROM hagane_proxy_doc(sqlc.arg(upstream)::uuid, sqlc.arg(name)::text, sqlc.arg(kind)::text, sqlc.arg(now)::timestamptz);

-- name: ProxyPutDoc :one
SELECT hagane_proxy_put_doc(sqlc.arg(upstream)::uuid, sqlc.arg(name)::text, sqlc.arg(kind)::text, sqlc.arg(body)::bytea, sqlc.arg(etag)::text,
  sqlc.arg(last_modified)::text, sqlc.arg(base_url)::text, sqlc.arg(quota)::bigint, sqlc.arg(now)::timestamptz)::boolean AS stored;

-- name: ProxyDocChecked :exec
SELECT hagane_proxy_doc_checked(sqlc.arg(upstream)::uuid, sqlc.arg(name)::text, sqlc.arg(kind)::text, sqlc.arg(now)::timestamptz);

-- name: ProxyDropDoc :exec
SELECT hagane_proxy_drop_doc(sqlc.arg(upstream)::uuid, sqlc.arg(name)::text);

-- name: ProxyPkgFile :many
SELECT blob_key::text AS blob_key, size::bigint AS size, sha1::text AS sha1, md5::text AS md5, sha256::text AS sha256, sha512::text AS sha512
FROM hagane_proxy_pkg_file(sqlc.arg(upstream)::uuid, sqlc.arg(name)::text, sqlc.arg(filename)::text, sqlc.arg(now)::timestamptz);

-- name: ProxyPutFile :one
SELECT hagane_proxy_put_file(sqlc.arg(upstream)::uuid, sqlc.arg(name)::text, sqlc.arg(filename)::text, sqlc.arg(key)::text, sqlc.arg(size)::bigint,
  sqlc.arg(sha1)::text, sqlc.arg(md5)::text, sqlc.arg(sha256)::text, sqlc.arg(sha512)::text, sqlc.arg(quota)::bigint,
  sqlc.arg(now)::timestamptz)::text AS result;

-- name: ProxyForgetFile :exec
SELECT hagane_proxy_forget_file(sqlc.arg(upstream)::uuid, sqlc.arg(name)::text, sqlc.arg(filename)::text);

-- name: ProxyPkgExpire :one
SELECT docs::bigint AS docs, files::bigint AS files FROM hagane_proxy_pkg_expire(sqlc.arg(now)::timestamptz);
