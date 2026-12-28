-- name: HealthDatabase :one
SELECT size_bytes::bigint AS size_bytes, connections::int AS connections, max_connections::int AS max_connections,
  long_transactions::int AS long_transactions, standbys::int AS standbys, standby_lag_seconds::float8 AS standby_lag_seconds,
  applied::bigint AS applied, postgres::int AS postgres
FROM hagane_health_database(sqlc.arg(enterprise)::uuid);

-- name: HealthProcesses :many
SELECT id::uuid AS id, kind::text AS kind, host::text AS host, release::text AS release, revision::text AS revision,
  schema::bigint AS schema, started_at::timestamptz AS started_at, seen_at::timestamptz AS seen_at
FROM hagane_health_processes(sqlc.arg(enterprise)::uuid);

-- name: HealthCounts :one
SELECT users::bigint AS users, bots::bigint AS bots, agents::bigint AS agents, orgs::bigint AS orgs, repos::bigint AS repos,
  deleted_repos::bigint AS deleted_repos
FROM hagane_health_counts(sqlc.arg(enterprise)::uuid);

-- name: HealthStorage :many
SELECT category::text AS category, bytes::bigint AS bytes FROM hagane_health_storage(sqlc.arg(enterprise)::uuid);
