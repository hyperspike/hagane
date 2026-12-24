-- What the metrics endpoint reports of the work queues: how much is waiting
-- and for how long, across every enterprise. It sees counts and ages only,
-- never a row, so it is the one read that crosses enterprises.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION hagane_metrics_backlog(now_at timestamptz)
RETURNS TABLE (queue text, class text, waiting bigint, oldest_seconds double precision)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  -- Webhook deliveries due now (retries not yet due wait for their time).
  SELECT 'webhook_deliveries', '', count(*),
         coalesce(extract(epoch FROM now_at - min(next_attempt_at)), 0)::double precision
  FROM webhook_deliveries WHERE state = 'pending' AND next_attempt_at <= now_at
  UNION ALL
  -- Jobs waiting for a runner, by runner class.
  SELECT 'actions_jobs', c.class, count(j.id),
         coalesce(extract(epoch FROM now_at - min(j.queued_at)), 0)::double precision
  FROM (VALUES ('standard'), ('agent')) AS c(class)
  LEFT JOIN workflow_jobs j ON j.class = c.class AND j.status = 'queued'
  GROUP BY c.class
  UNION ALL
  -- Mail that is due.
  SELECT 'emails', '', count(*), coalesce(extract(epoch FROM now_at - min(due_at)), 0)::double precision
  FROM email_queue WHERE due_at <= now_at
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_metrics_runners(now_at timestamptz)
RETURNS TABLE (class text, online bigint, registered bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  -- Online: seen in the last minute (a runner polls every few seconds).
  SELECT c.class, count(r.id) FILTER (WHERE r.last_seen_at >= now_at - interval '1 minute'), count(r.id)
  FROM (VALUES ('standard'), ('agent')) AS c(class)
  LEFT JOIN runners r ON r.class = c.class AND r.deleted_at IS NULL
  GROUP BY c.class
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_metrics_backlog(timestamptz), hagane_metrics_runners(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_metrics_backlog(timestamptz), hagane_metrics_runners(timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_metrics_runners(timestamptz);
DROP FUNCTION hagane_metrics_backlog(timestamptz);
