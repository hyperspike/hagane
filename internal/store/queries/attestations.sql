-- Signed attestations (00331, docs/design/attestations.md).

-- name: AttestPush :one
SELECT coalesce(hagane_attest_push(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(name)::text,
  sqlc.arg(now)::timestamptz), 0)::bigint AS id;

-- name: AttestRequest :one
SELECT x.id::bigint AS id, x.facts::jsonb AS facts
FROM hagane_attest_request(sqlc.arg(repo)::uuid, sqlc.arg(name)::text, sqlc.arg(digest)::text, sqlc.arg(predicate_type)::text,
  sqlc.narg(predicate)::jsonb, sqlc.arg(image)::text, sqlc.arg(to_registry)::boolean, sqlc.arg(now)::timestamptz) x;

-- name: AttestRequestSigned :exec
SELECT hagane_attest_request_signed(sqlc.arg(id)::bigint, sqlc.arg(bundle)::bytea, sqlc.arg(key_id)::text, sqlc.arg(now)::timestamptz);

-- name: AttestClaim :many
SELECT x.id::bigint AS id, x.repo_id::uuid AS repo_id, x.image::text AS image, x.subject_name::text AS subject_name,
  x.subject_digest::text AS subject_digest, x.predicate_type::text AS predicate_type, x.source::text AS source,
  x.to_registry::boolean AS to_registry, x.facts::jsonb AS facts, x.predicate::jsonb AS predicate, x.tries::int AS tries,
  x.bundle::bytea AS bundle, x.key_id::text AS key_id,
  x.subject_media_type::text AS subject_media_type, x.subject_size::bigint AS subject_size, x.subject_gone::boolean AS subject_gone
FROM hagane_attest_claim(sqlc.arg(id)::bigint, sqlc.arg(lim)::int, sqlc.arg(now)::timestamptz) x;

-- name: AttestSigned :exec
SELECT hagane_attest_signed(sqlc.arg(id)::bigint, sqlc.arg(bundle)::bytea, sqlc.arg(key_id)::text, sqlc.arg(referrer)::text,
  sqlc.arg(now)::timestamptz);

-- name: AttestFailed :exec
SELECT hagane_attest_failed(sqlc.arg(id)::bigint, sqlc.arg(error)::text, sqlc.narg(bundle)::bytea, sqlc.narg(key_id)::text,
  sqlc.arg(now)::timestamptz);

-- name: AttestDrop :exec
SELECT hagane_attest_drop(sqlc.arg(id)::bigint);

-- name: AttestLease :one
SELECT hagane_attest_lease(sqlc.arg(digests)::text[], sqlc.arg(now)::timestamptz)::bigint[] AS ids;

-- name: AttestStore :one
SELECT hagane_attest_store(sqlc.arg(repo)::uuid, sqlc.arg(image)::text, sqlc.arg(digest)::text, sqlc.arg(media_type)::text,
  sqlc.arg(artifact_type)::text, sqlc.arg(subject)::text, sqlc.arg(size)::bigint, sqlc.arg(annotations)::jsonb,
  sqlc.arg(layers)::text[], sqlc.arg(sizes)::bigint[], sqlc.arg(now)::timestamptz)::boolean AS stored;

-- name: AttestKeys :many
SELECT k.key_id::text AS key_id, k.public_key::bytea AS public_key, k.source::text AS source, k.created_at::timestamptz AS created_at,
  coalesce(k.retired_at, 'epoch')::timestamptz AS retired_at
FROM hagane_attest_keys() k;

-- name: AttestSigningKey :many
SELECT k.key_id::text AS key_id, k.private_key::text AS private_key FROM hagane_attest_signing_key() k;

-- name: AttestKeyAdd :one
SELECT hagane_attest_key_add(sqlc.arg(key_id)::text, sqlc.arg(public_key)::bytea, sqlc.narg(private_key)::text, sqlc.arg(source)::text,
  sqlc.arg(rotate)::boolean, sqlc.arg(now)::timestamptz)::boolean AS added;

-- name: AttestKeyRevoke :one
SELECT hagane_attest_key_revoke(sqlc.arg(key_id)::text, sqlc.arg(now)::timestamptz)::boolean AS revoked;

-- name: AttestList :many
SELECT a.id::bigint AS id, a.image::text AS image, a.subject_name::text AS subject_name, a.subject_digest::text AS subject_digest,
  a.predicate_type::text AS predicate_type, a.source::text AS source, a.state::text AS state, a.bundle::bytea AS bundle,
  a.key_id::text AS key_id, a.referrer::text AS referrer, a.tries::int AS tries, a.error::text AS error, a.facts::jsonb AS facts,
  coalesce(a.created_by, '00000000-0000-0000-0000-000000000000')::uuid AS created_by, a.created_at::timestamptz AS created_at,
  coalesce(a.signed_at, 'epoch')::timestamptz AS signed_at
FROM hagane_attest_list(sqlc.arg(repo)::uuid, sqlc.arg(id)::bigint, sqlc.arg(digest)::text, sqlc.narg(image)::text,
  sqlc.arg(lim)::int, sqlc.arg(off)::int) a;
