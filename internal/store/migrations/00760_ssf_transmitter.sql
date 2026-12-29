-- +goose Up
-- OpenID Shared Signals: Hagane as a transmitter of its own CAEP and RISC
-- events (docs/design/step-up-ssf-dbsc.md §2, Transmitting). An enterprise's owner
-- makes a receiver (a bearer token for the stream management API); the
-- receiver makes its streams, or the owner makes push streams for it.
-- Each stream reads its enterprise's audit log from delivered_seq on, as an
-- audit stream does, turns the records that are security events into SETs,
-- and queues them in ssf_tx_events until they're pushed or polled.
--
-- Requests with a principal (the API) reach these tables through the
-- enterprise.ssf.* policies; those without one (the stream management
-- API, which authenticates the receiver's token itself, and the delivery
-- worker) through the _service policies. The SETs are signed with keys of
-- their own (signing_keys purpose 'ssf', or OpenBao Transit's
-- hagane-ssf), published at /ssf/jwks.json, so no SET verifies as any
-- other Hagane token, nor any other token as a SET.

ALTER TABLE signing_keys DROP CONSTRAINT signing_keys_purpose_check;
ALTER TABLE signing_keys ADD CONSTRAINT signing_keys_purpose_check CHECK (purpose IN ('hagane', 'actions', 'registry', 'ssf'));

CREATE TABLE ssf_tx_receivers (
  id            uuid PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  token_hash    bytea NOT NULL UNIQUE,
  -- Each SET's aud; '' is the stream's push endpoint (or, polled, its
  -- stream's URL).
  audience      text NOT NULL DEFAULT '' CHECK (length(audience) <= 500),
  created_by    uuid REFERENCES principals,
  created_at    timestamptz NOT NULL,
  last_used_at  timestamptz
);
CREATE UNIQUE INDEX ssf_tx_receivers_name ON ssf_tx_receivers (enterprise_id, lower(name));

CREATE TABLE ssf_tx_streams (
  id                   uuid PRIMARY KEY,
  receiver_id          uuid NOT NULL REFERENCES ssf_tx_receivers ON DELETE CASCADE,
  enterprise_id        uuid NOT NULL REFERENCES enterprises,
  description          text NOT NULL DEFAULT '' CHECK (length(description) <= 500),
  delivery             text NOT NULL CHECK (delivery IN ('push', 'poll')),
  endpoint_url         text NOT NULL DEFAULT '' CHECK (delivery = 'poll' OR (endpoint_url ~ '^https://' AND length(endpoint_url) <= 1000)),
  -- Sealed (secrets.AAD('ssf_tx_streams', 'authorization_header', id)):
  -- the Authorization header each push carries, when the receiver gave one.
  authorization_header text NOT NULL DEFAULT '',
  events_requested     text[] NOT NULL DEFAULT '{}' CHECK (cardinality(events_requested) <= 32),
  status               text NOT NULL DEFAULT 'enabled' CHECK (status IN ('enabled', 'paused', 'disabled')),
  status_reason        text NOT NULL DEFAULT '' CHECK (length(status_reason) <= 500),
  -- The last audit record read: a new stream starts at the log's head.
  delivered_seq        bigint NOT NULL,
  created_at           timestamptz NOT NULL,
  updated_at           timestamptz NOT NULL,
  verify_requested_at  timestamptz,
  -- Push delivery: the last attempt, and the wait after a failed one
  -- (doubling from 10 s to 15 minutes), so every replica waits it out.
  last_error           text NOT NULL DEFAULT '',
  last_attempt_at      timestamptz,
  last_success_at      timestamptz,
  retry_after          timestamptz,
  retry_wait           interval
);
CREATE INDEX ssf_tx_streams_receiver ON ssf_tx_streams (receiver_id);
CREATE INDEX ssf_tx_streams_enterprise ON ssf_tx_streams (enterprise_id);

-- The people a stream's receiver removed (remove_subject): the default
-- subjects are ALL, so this is who is left out.
CREATE TABLE ssf_tx_excluded (
  stream_id    uuid NOT NULL REFERENCES ssf_tx_streams ON DELETE CASCADE,
  principal_id uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  PRIMARY KEY (stream_id, principal_id)
);

-- SETs waiting to be pushed or polled, in order; kept at most 7 days.
CREATE TABLE ssf_tx_events (
  id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  stream_id     uuid NOT NULL REFERENCES ssf_tx_streams ON DELETE CASCADE,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  jti           text NOT NULL,
  event         text NOT NULL,
  set           text NOT NULL,
  created_at    timestamptz NOT NULL,
  UNIQUE (stream_id, jti)
);
CREATE INDEX ssf_tx_events_stream ON ssf_tx_events (stream_id, id);

ALTER TABLE ssf_tx_receivers ENABLE ROW LEVEL SECURITY;
ALTER TABLE ssf_tx_streams ENABLE ROW LEVEL SECURITY;
ALTER TABLE ssf_tx_excluded ENABLE ROW LEVEL SECURITY;
ALTER TABLE ssf_tx_events ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
DO $$
DECLARE
  t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['ssf_tx_receivers', 'ssf_tx_streams', 'ssf_tx_excluded', 'ssf_tx_events'] LOOP
    EXECUTE format($f$CREATE POLICY %1$s_service ON %1$s FOR ALL TO hagane_app
      USING (hagane_current_principal() IS NULL) WITH CHECK (hagane_current_principal() IS NULL)$f$, t);
    EXECUTE format($f$CREATE POLICY %1$s_read ON %1$s FOR SELECT TO hagane_app
      USING (enterprise_id = hagane_current_enterprise()
        AND 'enterprise.ssf.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)))$f$, t);
    EXECUTE format($f$CREATE POLICY %1$s_write ON %1$s FOR ALL TO hagane_app
      USING (enterprise_id = hagane_current_enterprise()
        AND 'enterprise.ssf.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)))
      WITH CHECK (enterprise_id = hagane_current_enterprise()
        AND 'enterprise.ssf.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)))$f$, t);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %s TO hagane_app', t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A stream's next window of the audit log: the records after
-- delivered_seq, at most lim of them (seq is dense within an enterprise).
-- through is where the stream's cursor goes once they're queued.
CREATE FUNCTION hagane_ssf_tx_window(sid uuid, lim int, OUT enterprise_id uuid, OUT from_seq bigint, OUT through bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  SELECT s.enterprise_id, s.delivered_seq INTO enterprise_id, from_seq FROM ssf_tx_streams s WHERE s.id = sid;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  through := greatest(from_seq, least(from_seq + lim,
    coalesce((SELECT max(a.seq) FROM audit_log a WHERE a.enterprise_id = hagane_ssf_tx_window.enterprise_id), 0)));
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The security events among a stream's window (from_seq, through], with
-- who each is about: the person (a user; agents and bots are left out),
-- their address, the credential's kind, and for findings their severity
-- and rule. excluded: the stream's receiver removed the person.
CREATE FUNCTION hagane_ssf_tx_batch(sid uuid, from_seq bigint, through bigint)
RETURNS TABLE (seq bigint, at timestamptz, event text, operation text, actor_kind text, detail jsonb, in_org boolean,
  principal_id uuid, email text, credential_kind text, severity text, rule text, excluded boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH s AS (SELECT x.id, x.enterprise_id FROM ssf_tx_streams x WHERE x.id = sid),
  a AS (
    SELECT l.seq, l.at, l.event, l.operation, l.actor_kind, l.detail, l.org_id,
      split_part(l.resource, ':', 1) AS rkind,
      CASE WHEN substr(l.resource, strpos(l.resource, ':') + 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
        THEN substr(l.resource, strpos(l.resource, ':') + 1)::uuid END AS rid
    FROM audit_log l JOIN s ON l.enterprise_id = s.enterprise_id
    WHERE l.seq > from_seq AND l.seq <= through
      AND l.event IN ('security.finding.raised', 'security.finding.confirmed', 'security.finding.dismissed',
        'security.finding.resolved', 'security.frozen', 'security.unfrozen', 'security.credential.revoked',
        'user.session.revoked', 'user.sessions.revoked')
  ),
  f AS (
    SELECT a.*, sf.severity AS fsev, sf.rule_id AS frule,
      CASE
        WHEN a.rkind IN ('finding', 'security_finding') THEN sf.principal_id
        WHEN a.rkind = 'principal' THEN a.rid
        WHEN a.rkind = 'credential' THEN (SELECT c.principal_id FROM credentials c WHERE c.id = a.rid)
        WHEN a.rkind = 'ssh_key' THEN (SELECT k.principal_id FROM user_ssh_keys k WHERE k.id = a.rid)
      END AS pid,
      CASE
        WHEN a.rkind IN ('finding', 'security_finding') THEN sf.credential_id
        WHEN a.rkind IN ('credential', 'ssh_key') THEN a.rid
        WHEN coalesce(a.detail->>'credential_id', a.detail->>'session_id', '') ~ '^[0-9a-f-]{36}$'
          THEN coalesce(a.detail->>'credential_id', a.detail->>'session_id')::uuid
      END AS cid
    FROM a LEFT JOIN security_findings sf ON a.rkind IN ('finding', 'security_finding') AND sf.id = a.rid
  )
  SELECT f.seq, f.at, f.event, f.operation, f.actor_kind, f.detail, f.org_id IS NOT NULL, p.id,
    coalesce(hagane_email_address(p.id, NULL), ''),
    coalesce((SELECT c.kind FROM credentials c WHERE c.id = f.cid),
      (SELECT 'ssh_key'::text FROM user_ssh_keys k WHERE k.id = f.cid), ''),
    coalesce(f.fsev, ''), coalesce(f.frule, ''),
    EXISTS (SELECT 1 FROM ssf_tx_excluded e WHERE e.stream_id = sid AND e.principal_id = p.id)
  FROM f JOIN s ON true
  LEFT JOIN principals p ON p.id = f.pid AND p.enterprise_id = s.enterprise_id AND p.kind = 'user'
  ORDER BY f.seq;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The head of an enterprise's audit log, where a new stream starts.
CREATE FUNCTION hagane_ssf_tx_head(eid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(max(a.seq), 0) FROM audit_log a
  WHERE a.enterprise_id = eid
    AND (hagane_current_principal() IS NULL OR eid = hagane_current_enterprise())
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The enterprise's person a receiver's subject names (no principal): by
-- id (iss_sub) or by address (email).
CREATE FUNCTION hagane_ssf_tx_subject(eid uuid, kind_ text, value_ text) RETURNS uuid
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT p.id FROM principals p
    WHERE p.enterprise_id = eid AND p.kind = 'user' AND p.deleted_at IS NULL
      AND ((kind_ = 'id' AND p.id::text = value_) OR (kind_ = 'email' AND lower(hagane_email_address(p.id, NULL)) = lower(value_)))
    ORDER BY p.id LIMIT 1);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A receiver's change to its streams, through the stream management API
-- (no principal): audited with the receiver as the actor.
CREATE FUNCTION hagane_ssf_tx_audit(rid uuid, ev text, res text, detail_ jsonb, at_ timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  SELECT r.enterprise_id, at_, ev, ev, r.name, 'ssf', res, coalesce(detail_, '{}') || jsonb_build_object('receiver_id', r.id)
  FROM ssf_tx_receivers r WHERE r.id = rid;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_ssf_tx_window(uuid, int), hagane_ssf_tx_batch(uuid, bigint, bigint), hagane_ssf_tx_head(uuid),
  hagane_ssf_tx_audit(uuid, text, text, jsonb, timestamptz), hagane_ssf_tx_subject(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_ssf_tx_window(uuid, int), hagane_ssf_tx_batch(uuid, bigint, bigint), hagane_ssf_tx_head(uuid),
  hagane_ssf_tx_audit(uuid, text, text, jsonb, timestamptz), hagane_ssf_tx_subject(uuid, text, text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_ssf_tx_subject(uuid, text, text);
DROP FUNCTION hagane_ssf_tx_audit(uuid, text, text, jsonb, timestamptz);
DROP FUNCTION hagane_ssf_tx_head(uuid);
DROP FUNCTION hagane_ssf_tx_batch(uuid, bigint, bigint);
DROP FUNCTION hagane_ssf_tx_window(uuid, int);
DROP TABLE ssf_tx_events, ssf_tx_excluded, ssf_tx_streams, ssf_tx_receivers;
DELETE FROM signing_keys WHERE purpose = 'ssf';
ALTER TABLE signing_keys DROP CONSTRAINT signing_keys_purpose_check;
ALTER TABLE signing_keys ADD CONSTRAINT signing_keys_purpose_check CHECK (purpose IN ('hagane', 'actions', 'registry'));
