-- name: MetricsBacklog :many
SELECT queue::text AS queue, class::text AS class, waiting::bigint AS waiting, oldest_seconds::float8 AS oldest_seconds
FROM hagane_metrics_backlog(sqlc.arg(at)::timestamptz);

-- name: MetricsRunners :many
SELECT class::text AS class, online::bigint AS online, registered::bigint AS registered
FROM hagane_metrics_runners(sqlc.arg(at)::timestamptz);
