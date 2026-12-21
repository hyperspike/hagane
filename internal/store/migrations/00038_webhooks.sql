-- +goose Up
-- Webhooks: the event outbox's first consumer (00035). A hook belongs to a
-- repo (its admins) or an org (its owners, for every repo in it) and
-- names the event types it wants. A worker fans each new event out into a
-- delivery per matching hook, then sends them, signed, at least once,
-- retrying with backoff until a delivery is delivered or fails for good
-- (a dead letter, which can be redelivered).
--
-- A hook is delivered only what its creator may still read: each event's
-- permission (perm), checked on the event's repo at fan-out. A creator
-- who loses access, or is purged, stops their hooks' deliveries.
--
-- The secret is sealed (hgs1:..., internal/secrets) and bound to the hook.
-- 00037 is the repo topics work's.
CREATE TABLE webhooks (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  org_id        uuid REFERENCES orgs(id) ON DELETE CASCADE,
  repo_id       uuid REFERENCES repos(id) ON DELETE CASCADE,
  url           text NOT NULL CHECK (url ~ '^https://' AND length(url) <= 2000),
  secret        text NOT NULL CHECK (starts_with(secret, 'hgs1:')),
  events        text[] NOT NULL CHECK (cardinality(events) BETWEEN 1 AND 50),
  active        boolean NOT NULL DEFAULT true,
  from_seq      bigint NOT NULL DEFAULT 0, -- the enterprise's last event before the hook
  created_by    uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL,
  CHECK (num_nonnulls(org_id, repo_id) = 1)
);
CREATE INDEX webhooks_repo ON webhooks (repo_id) WHERE repo_id IS NOT NULL;
CREATE INDEX webhooks_org ON webhooks (org_id) WHERE org_id IS NOT NULL;

-- How far each enterprise's events have been fanned out.
CREATE TABLE webhook_fanout (
  enterprise_id uuid PRIMARY KEY REFERENCES enterprises(id) ON DELETE CASCADE,
  seq           bigint NOT NULL
);

CREATE TABLE webhook_deliveries (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  webhook_id      uuid NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE,
  enterprise_id   uuid NOT NULL,
  event_seq       bigint NOT NULL,
  event_id        uuid NOT NULL,
  event_type      text NOT NULL,
  state           text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'delivered', 'failed')),
  attempts        integer NOT NULL DEFAULT 0,
  next_attempt_at timestamptz NOT NULL,
  last_status     integer,
  last_error      text NOT NULL DEFAULT '',
  duration_ms     integer,
  created_at      timestamptz NOT NULL,
  delivered_at    timestamptz,
  UNIQUE (webhook_id, event_id),
  FOREIGN KEY (enterprise_id, event_seq) REFERENCES events(enterprise_id, seq) ON DELETE CASCADE
);
CREATE INDEX webhook_deliveries_due ON webhook_deliveries (next_attempt_at) WHERE state = 'pending';
CREATE INDEX webhook_deliveries_hook ON webhook_deliveries (webhook_id, event_seq DESC);

-- A new hook starts after the enterprise's last event.
-- +goose StatementBegin
CREATE FUNCTION hagane_webhook_start() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  NEW.from_seq := coalesce((SELECT max(seq) FROM events WHERE enterprise_id = NEW.enterprise_id), 0);
  INSERT INTO webhook_fanout (enterprise_id, seq) VALUES (NEW.enterprise_id, NEW.from_seq)
  ON CONFLICT (enterprise_id) DO NOTHING;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER webhooks_start BEFORE INSERT ON webhooks FOR EACH ROW EXECUTE FUNCTION hagane_webhook_start();

-- Whether event type typ is one of patterns: "*", an exact type, or a
-- prefix ending in ".*" ("issue.*").
-- +goose StatementBegin
CREATE FUNCTION hagane_event_matches(typ text, patterns text[]) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT EXISTS (SELECT 1 FROM unnest(patterns) p
    WHERE p = '*' OR p = typ OR (right(p, 2) = '.*' AND starts_with(typ, left(p, -1))))
$$;
-- +goose StatementEnd

-- The worker's functions (internal/webhook) refuse a request's caller.

-- Fans out up to lim events per enterprise into deliveries; returns how
-- many deliveries it made. One worker at a time per enterprise.
-- +goose StatementBegin
CREATE FUNCTION hagane_webhook_fanout(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f record;
  upto bigint;
  made int := 0;
  n int;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN 0; -- the worker's, never a request's
  END IF;
  FOR f IN SELECT * FROM webhook_fanout LOOP
    IF NOT pg_try_advisory_xact_lock(hashtextextended('hagane_webhook_fanout:' || f.enterprise_id::text, 0)) THEN
      CONTINUE;
    END IF;
    SELECT max(seq) INTO upto FROM (SELECT seq FROM events WHERE enterprise_id = f.enterprise_id AND seq > f.seq
      ORDER BY seq LIMIT lim) s;
    IF upto IS NULL THEN
      CONTINUE;
    END IF;
    INSERT INTO webhook_deliveries (webhook_id, enterprise_id, event_seq, event_id, event_type, next_attempt_at, created_at)
    SELECT h.id, e.enterprise_id, e.seq, e.id, e.type, now_at, now_at
    FROM events e
    JOIN webhooks h ON h.enterprise_id = e.enterprise_id AND h.active AND e.seq > h.from_seq
      AND (h.repo_id = e.repo_id OR (h.org_id IS NOT NULL AND h.org_id = e.org_id))
    WHERE e.enterprise_id = f.enterprise_id AND e.seq > f.seq AND e.seq <= upto
      AND hagane_event_matches(e.type, h.events)
      AND h.created_by IS NOT NULL AND e.repo_id IS NOT NULL
      AND e.perm = ANY(hagane_effective_repo_perms(h.created_by, NULL, e.repo_id))
    ON CONFLICT (webhook_id, event_id) DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
    made := made + n;
    UPDATE webhook_fanout SET seq = upto WHERE enterprise_id = f.enterprise_id;
  END LOOP;
  RETURN made;
END $$;
-- +goose StatementEnd

-- Claims up to lim due deliveries of active hooks for lease (another
-- worker takes one back only after it), with what sending each needs. A
-- worker that dies mid-send leaves the delivery to be sent again: at
-- least once.
-- +goose StatementBegin
CREATE FUNCTION hagane_webhook_due(lim int, now_at timestamptz, lease interval)
RETURNS TABLE (id uuid, webhook_id uuid, attempts int, url text, secret text, event_id uuid, seq bigint, type text,
  event_at timestamptz, actor_login text, actor_kind text, on_behalf_login text, repo_id uuid, repo_full_name text, payload jsonb)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH due AS (
    SELECT d.id FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id AND h.active AND h.created_by IS NOT NULL
    WHERE hagane_current_principal() IS NULL AND d.state = 'pending' AND d.next_attempt_at <= now_at
    ORDER BY d.next_attempt_at, d.event_seq LIMIT lim
    FOR UPDATE OF d SKIP LOCKED
  ), claimed AS (
    UPDATE webhook_deliveries d SET next_attempt_at = now_at + lease FROM due WHERE d.id = due.id
    RETURNING d.id, d.webhook_id, d.attempts, d.enterprise_id, d.event_seq
  )
  SELECT c.id, c.webhook_id, c.attempts, h.url, h.secret, e.id, e.seq, e.type, e.at, e.actor_login, e.actor_kind,
    e.on_behalf_login, e.repo_id, coalesce(o.login || '/' || r.name, ''), e.payload
  FROM claimed c
  JOIN webhooks h ON h.id = c.webhook_id
  JOIN events e ON e.enterprise_id = c.enterprise_id AND e.seq = c.event_seq
  LEFT JOIN repos r ON r.id = e.repo_id
  LEFT JOIN orgs o ON o.id = r.org_id
  ORDER BY e.seq
$$;
-- +goose StatementEnd

-- Records a delivery attempt: delivered, retried at next_at, or (next_at
-- NULL) failed for good.
-- +goose StatementBegin
CREATE FUNCTION hagane_webhook_attempt(did uuid, ok boolean, status int, err text, ms int, next_at timestamptz, now_at timestamptz)
RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE webhook_deliveries SET attempts = attempts + 1, last_status = status, last_error = left(err, 1000), duration_ms = ms,
    state = CASE WHEN ok THEN 'delivered' WHEN next_at IS NULL THEN 'failed' ELSE 'pending' END,
    next_attempt_at = coalesce(next_at, next_attempt_at),
    delivered_at = CASE WHEN ok THEN now_at END
  WHERE id = did AND hagane_current_principal() IS NULL
$$;
-- +goose StatementEnd

-- Removes deliveries older than before (their events stay, for the API).
-- +goose StatementBegin
CREATE FUNCTION hagane_webhook_prune(before timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH gone AS (DELETE FROM webhook_deliveries
    WHERE hagane_current_principal() IS NULL AND created_at < before AND state <> 'pending' RETURNING 1)
  SELECT count(*) FROM gone
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_webhook_fanout(int, timestamptz), hagane_webhook_due(int, timestamptz, interval),
  hagane_webhook_attempt(uuid, boolean, int, text, int, timestamptz, timestamptz), hagane_webhook_prune(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_webhook_fanout(int, timestamptz), hagane_webhook_due(int, timestamptz, interval),
  hagane_webhook_attempt(uuid, boolean, int, text, int, timestamptz, timestamptz), hagane_webhook_prune(timestamptz) TO hagane_app;

-- RLS: a repo's hooks to holders of repo.webhooks.read or .write on it,
-- an org's to holders of org.webhooks.read or .write.
ALTER TABLE webhooks ENABLE ROW LEVEL SECURITY;
CREATE POLICY webhooks_read ON webhooks FOR SELECT TO hagane_app
  USING (CASE WHEN repo_id IS NOT NULL THEN 'repo.webhooks.read' = ANY(hagane_request_repo_perms(repo_id))
    ELSE 'org.webhooks.read' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)) END);
CREATE POLICY webhooks_write ON webhooks FOR ALL TO hagane_app
  USING (CASE WHEN repo_id IS NOT NULL THEN 'repo.webhooks.write' = ANY(hagane_request_repo_perms(repo_id))
    ELSE 'org.webhooks.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)) END)
  WITH CHECK (enterprise_id = coalesce((SELECT r.enterprise_id FROM repos r WHERE r.id = repo_id),
      (SELECT o.enterprise_id FROM orgs o WHERE o.id = org_id))
    AND CASE WHEN repo_id IS NOT NULL THEN 'repo.webhooks.write' = ANY(hagane_request_repo_perms(repo_id))
      ELSE 'org.webhooks.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), org_id)) END);
GRANT SELECT, INSERT, UPDATE, DELETE ON webhooks TO hagane_app;

ALTER TABLE webhook_deliveries ENABLE ROW LEVEL SECURITY;
CREATE POLICY webhook_deliveries_read ON webhook_deliveries FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM webhooks h WHERE h.id = webhook_id));
CREATE POLICY webhook_deliveries_redeliver ON webhook_deliveries FOR UPDATE TO hagane_app
  USING (EXISTS (SELECT 1 FROM webhooks h WHERE h.id = webhook_id
    AND CASE WHEN h.repo_id IS NOT NULL THEN 'repo.webhooks.write' = ANY(hagane_request_repo_perms(h.repo_id))
      ELSE 'org.webhooks.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), h.org_id)) END));
GRANT SELECT, UPDATE ON webhook_deliveries TO hagane_app;
ALTER TABLE webhook_fanout ENABLE ROW LEVEL SECURITY; -- only through the functions

-- +goose Down
DROP TABLE webhook_deliveries;
DROP TABLE webhook_fanout;
DROP TABLE webhooks;
DROP FUNCTION hagane_webhook_start();
DROP FUNCTION hagane_event_matches(text, text[]);
DROP FUNCTION hagane_webhook_fanout(int, timestamptz);
DROP FUNCTION hagane_webhook_due(int, timestamptz, interval);
DROP FUNCTION hagane_webhook_attempt(uuid, boolean, int, text, int, timestamptz, timestamptz);
DROP FUNCTION hagane_webhook_prune(timestamptz);
