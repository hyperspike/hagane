-- +goose Up
-- Jira's development panel (docs/design/everyday.md, D12): an org's
-- Jira Cloud site, reached with an OAuth client-credentials pair its
-- admin makes in Jira, is sent the commits, branches and pull requests of
-- the org's repos that name its issues (PROJ-123), from the event outbox.

CREATE TABLE jira_connections (
  org_id        uuid PRIMARY KEY REFERENCES orgs(id) ON DELETE CASCADE,
  enterprise_id uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  site_url      text NOT NULL CHECK (site_url ~ '^https?://[^/\s]+$'),
  cloud_id      text NOT NULL CHECK (cloud_id ~ '^[A-Za-z0-9-]{1,64}$'),
  client_id     text NOT NULL CHECK (length(client_id) BETWEEN 1 AND 200),
  secret        text NOT NULL, -- sealed, jira_connections/secret/<org id>
  created_by    uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  -- The last event of the enterprise sent; none before the connection.
  seq           bigint NOT NULL,
  next_at       timestamptz NOT NULL,
  last_at       timestamptz,
  last_status   text CHECK (last_status IN ('ok', 'failed')),
  last_error    text NOT NULL DEFAULT '',
  failures      int NOT NULL DEFAULT 0,
  lease         uuid,
  lease_until   timestamptz
);
ALTER TABLE jira_connections ENABLE ROW LEVEL SECURITY;
CREATE POLICY jira_connections_admin ON jira_connections FOR ALL TO hagane_app
  USING ('org.integrations.write' = ANY(hagane_request_org_perms(org_id)))
  WITH CHECK ('org.integrations.write' = ANY(hagane_request_org_perms(org_id))
    AND enterprise_id = (SELECT o.enterprise_id FROM orgs o WHERE o.id = org_id));
GRANT SELECT, INSERT, UPDATE, DELETE ON jira_connections TO hagane_app;

-- +goose StatementBegin
-- Where a new connection starts: after what has happened already.
CREATE FUNCTION hagane_events_top(eid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(max(seq), 0) FROM events WHERE enterprise_id = eid
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_events_top(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_events_top(uuid) TO hagane_app;

-- +goose StatementBegin
-- The worker's: connections due, leased.
CREATE FUNCTION hagane_jira_claim(now_at timestamptz, until timestamptz, lease_id uuid, lim int)
RETURNS TABLE (org_id uuid, enterprise_id uuid, cloud_id text, client_id text, secret text, seq bigint, failures int)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE jira_connections j SET lease = lease_id, lease_until = until
  FROM (SELECT x.org_id FROM jira_connections x WHERE x.next_at <= now_at AND (x.lease_until IS NULL OR x.lease_until < now_at)
        ORDER BY x.next_at LIMIT lim FOR UPDATE SKIP LOCKED) d
  WHERE j.org_id = d.org_id
  RETURNING j.org_id, j.enterprise_id, j.cloud_id, j.client_id, j.secret, j.seq, j.failures
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_jira_claim(timestamptz, timestamptz, uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_jira_claim(timestamptz, timestamptz, uuid, int) TO hagane_app;

-- +goose StatementBegin
-- The events a connection is sent: its org's repos' pushes and pull
-- requests after seq, but confidential ones'.
CREATE FUNCTION hagane_jira_events(oid uuid, after bigint, lim int)
RETURNS TABLE (seq bigint, type text, repo_id uuid, repo_full_name text, payload jsonb, at timestamptz, actor_login text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT e.seq, e.type, e.repo_id, o.login || '/' || r.name, e.payload, e.at, e.actor_login
  FROM jira_connections j
  JOIN events e ON e.enterprise_id = j.enterprise_id AND e.seq > after
  JOIN repos r ON r.id = e.repo_id AND r.org_id = j.org_id AND r.deleted_at IS NULL
  JOIN orgs o ON o.id = r.org_id
  WHERE j.org_id = oid AND e.perm <> 'repo.issues.confidential.read'
    AND e.type IN ('push.created', 'push.updated', 'pull.opened', 'pull.edited', 'pull.closed', 'pull.reopened', 'pull.merged',
      'pull.synchronize', 'pull.converted_to_draft', 'pull.ready_for_review')
  ORDER BY e.seq LIMIT lim
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_jira_events(uuid, bigint, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_jira_events(uuid, bigint, int) TO hagane_app;

-- +goose StatementBegin
-- A run's end: the cursor, when it went, and when next.
CREATE FUNCTION hagane_jira_done(oid uuid, lease_id uuid, upto bigint, at timestamptz, status text, error text, next timestamptz)
RETURNS boolean
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH u AS (
    UPDATE jira_connections SET seq = greatest(seq, upto), last_at = at, last_status = status, last_error = left(error, 1000),
      failures = CASE WHEN status = 'ok' THEN 0 ELSE failures + 1 END, next_at = next, lease = NULL, lease_until = NULL
    WHERE org_id = oid AND lease = lease_id RETURNING 1)
  SELECT EXISTS (SELECT 1 FROM u)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_jira_done(uuid, uuid, bigint, timestamptz, text, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_jira_done(uuid, uuid, bigint, timestamptz, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_jira_done(uuid, uuid, bigint, timestamptz, text, text, timestamptz);
DROP FUNCTION hagane_jira_events(uuid, bigint, int);
DROP FUNCTION hagane_jira_claim(timestamptz, timestamptz, uuid, int);
DROP FUNCTION hagane_events_top(uuid);
DROP TABLE jira_connections;
