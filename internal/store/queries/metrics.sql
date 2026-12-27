-- name: MetricsBacklog :many
SELECT queue::text AS queue, class::text AS class, waiting::bigint AS waiting, oldest_seconds::float8 AS oldest_seconds
FROM hagane_metrics_backlog(sqlc.arg(at)::timestamptz);

-- name: MetricsRunners :many
SELECT class::text AS class, online::bigint AS online, registered::bigint AS registered
FROM hagane_metrics_runners(sqlc.arg(at)::timestamptz);

-- name: MetricsRunnerDemand :many
SELECT class::text AS class, runs_on::text AS runs_on, queued::bigint AS queued, running::bigint AS running,
  oldest_seconds::float8 AS oldest_seconds
FROM hagane_metrics_runner_demand(sqlc.arg(at)::timestamptz);

-- name: MetricsRunnersBusy :many
SELECT class::text AS class, busy::bigint AS busy FROM hagane_metrics_runners_busy();
