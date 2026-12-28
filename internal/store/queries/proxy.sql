-- The dependency proxy (00305, docs/design/dependency-proxy.md).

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
  username::text AS username, has_password::boolean AS has_password, images::text[] AS images, tag_ttl::int AS tag_ttl,
  cache_days::int AS cache_days, coalesce(created_at, 'epoch')::timestamptz AS created_at, coalesce(updated_at, 'epoch')::timestamptz AS updated_at,
  used::bigint AS used
FROM hagane_package_upstreams(sqlc.arg(org)::uuid, sqlc.arg(format)::text);

-- name: SetPackageUpstream :one
SELECT coalesce(was, 'null')::jsonb AS was, became::jsonb AS became
FROM hagane_set_package_upstream(sqlc.arg(org)::uuid, sqlc.arg(id)::uuid, sqlc.arg(format)::text, sqlc.arg(alias)::text, sqlc.arg(url)::text,
  sqlc.arg(enabled)::boolean, sqlc.arg(username)::text, sqlc.narg(password)::text, sqlc.arg(keep_password)::boolean, sqlc.arg(images)::text[],
  sqlc.arg(tag_ttl)::int, sqlc.arg(cache_days)::int, sqlc.arg(now)::timestamptz);

-- name: DeletePackageUpstream :one
SELECT coalesce(hagane_delete_package_upstream(sqlc.arg(org)::uuid, sqlc.arg(format)::text, sqlc.arg(alias)::text), 'null')::jsonb AS was;
