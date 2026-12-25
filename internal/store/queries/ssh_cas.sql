-- SSH certificate authorities (00179).

-- name: SSHCAs :many
SELECT id::uuid AS id, name::text AS name, public_key::text AS public_key, fingerprint::text AS fingerprint,
  orgs::text[] AS orgs, registered::boolean AS registered, created_by::text AS created_by,
  created_at::timestamptz AS created_at, (removed_at IS NOT NULL)::boolean AS removed,
  coalesce(removed_at, created_at)::timestamptz AS removed_at
FROM hagane_ssh_cas(sqlc.arg(enterprise_id)::uuid);

-- name: SSHCAAdd :one
SELECT coalesce(id, '00000000-0000-0000-0000-000000000000')::uuid AS id, problem::text AS problem
FROM hagane_ssh_ca_add(sqlc.arg(enterprise_id)::uuid, sqlc.arg(name)::text, sqlc.arg(public_key)::text,
  sqlc.arg(fingerprint)::text, sqlc.arg(orgs)::text[], sqlc.arg(at)::timestamptz);

-- name: SSHCARegistered :exec
SELECT hagane_ssh_ca_registered(sqlc.arg(id)::uuid, sqlc.arg(gitdb_id)::bigint);

-- name: SSHCARemove :one
SELECT coalesce(hagane_ssh_ca_remove(sqlc.arg(enterprise_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz), -1)::bigint AS gitdb_id;

-- name: GitdbSSHCert :one
SELECT hagane_gitdb_ssh_cert(sqlc.arg(fingerprint)::text, sqlc.arg(principal)::bigint, sqlc.arg(repo)::bigint)::text AS refused;
