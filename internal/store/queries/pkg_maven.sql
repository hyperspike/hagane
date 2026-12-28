-- Maven on the packages' core (00320, docs/design/packages.md §4).

-- name: PkgPend :one
SELECT hagane_pkg_pend(sqlc.arg(org)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(format)::text, sqlc.arg(name)::text, sqlc.arg(version)::text,
  sqlc.arg(filename)::text, sqlc.arg(key)::text, sqlc.arg(size)::bigint, sqlc.arg(sha1)::text, sqlc.arg(md5)::text, sqlc.arg(sha256)::text,
  sqlc.arg(sha512)::text, sqlc.arg(content_type)::text, sqlc.arg(cap)::bigint, sqlc.arg(now)::timestamptz)::text AS refused;

-- name: PkgPending :many
SELECT filename::text AS filename, blob_key::text AS blob_key, size::bigint AS size, sha1::text AS sha1, md5::text AS md5,
  sha256::text AS sha256, sha512::text AS sha512, content_type::text AS content_type
FROM hagane_pkg_pending(sqlc.arg(org)::uuid, sqlc.arg(format)::text, sqlc.arg(name)::text, sqlc.arg(version)::text);

-- name: PkgUnpend :exec
SELECT hagane_pkg_unpend(sqlc.arg(org)::uuid, sqlc.arg(format)::text, sqlc.arg(name)::text, sqlc.arg(version)::text, sqlc.arg(filenames)::text[]);

-- name: PkgPrune :one
SELECT hagane_pkg_prune(sqlc.arg(id)::uuid, sqlc.arg(version)::text, sqlc.arg(filenames)::text[], sqlc.arg(now)::timestamptz)::bigint AS pruned;
