-- +goose Up
-- CAEP risk-level-change says a subject's risk level changed
-- (step-up-ssf-dbsc.md §2, Transmitting): each stream keeps, for each
-- person, the level of every finding about them it has read (open:
-- the finding's severity; confirmed: HIGH), and the level it last told
-- the receiver. A person's level is their findings' highest, LOW with
-- none; a SET goes only when it changes, with previous_level the level
-- told before (none: unknown, and so omitted). A finding confirmed at
-- HIGH is no change, so it sends nothing.

CREATE TABLE ssf_tx_risk (
  stream_id     uuid NOT NULL REFERENCES ssf_tx_streams ON DELETE CASCADE,
  principal_id  uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  -- finding id → LOW, MEDIUM or HIGH: the findings read and not yet
  -- dismissed or resolved.
  findings      jsonb NOT NULL DEFAULT '{}',
  -- The level last sent; '' for none yet.
  told          text NOT NULL DEFAULT '' CHECK (told IN ('', 'LOW', 'MEDIUM', 'HIGH')),
  PRIMARY KEY (stream_id, principal_id)
);
ALTER TABLE ssf_tx_risk ENABLE ROW LEVEL SECURITY;
-- The worker's only (no principal): the owner's API doesn't read it.
CREATE POLICY ssf_tx_risk_service ON ssf_tx_risk FOR ALL TO hagane_app
  USING (hagane_current_principal() IS NULL) WITH CHECK (hagane_current_principal() IS NULL);
GRANT SELECT, INSERT, UPDATE, DELETE ON ssf_tx_risk TO hagane_app;

-- The batch also names the finding a finding's record is about.
DROP FUNCTION hagane_ssf_tx_batch(uuid, bigint, bigint);
-- +goose StatementBegin
CREATE FUNCTION hagane_ssf_tx_batch(sid uuid, from_seq bigint, through bigint)
RETURNS TABLE (seq bigint, at timestamptz, event text, operation text, actor_kind text, detail jsonb, in_org boolean,
  principal_id uuid, email text, credential_kind text, severity text, rule text, excluded boolean, finding_id uuid)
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
        -- A confirmed finding about a token or SSH key is RISC
        -- credential-compromise: about whose credential it is, who may not
        -- be whom the finding is about (leaked-token-push: whoever pushed it).
        WHEN a.rkind IN ('finding', 'security_finding') AND a.event = 'security.finding.confirmed' AND sf.credential_id IS NOT NULL
          THEN coalesce((SELECT c.principal_id FROM credentials c WHERE c.id = sf.credential_id AND c.kind <> 'session'),
            (SELECT k.principal_id FROM user_ssh_keys k WHERE k.id = sf.credential_id), sf.principal_id)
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
    EXISTS (SELECT 1 FROM ssf_tx_excluded e WHERE e.stream_id = sid AND e.principal_id = p.id),
    CASE WHEN f.rkind IN ('finding', 'security_finding') THEN f.rid END
  FROM f JOIN s ON true
  LEFT JOIN principals p ON p.id = f.pid AND p.enterprise_id = s.enterprise_id AND p.kind = 'user'
  ORDER BY f.seq;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_ssf_tx_batch(uuid, bigint, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_ssf_tx_batch(uuid, bigint, bigint) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_ssf_tx_batch(uuid, bigint, bigint);
-- +goose StatementBegin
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
        -- A confirmed finding about a token or SSH key is RISC
        -- credential-compromise: about whose credential it is, who may not
        -- be whom the finding is about (leaked-token-push: whoever pushed it).
        WHEN a.rkind IN ('finding', 'security_finding') AND a.event = 'security.finding.confirmed' AND sf.credential_id IS NOT NULL
          THEN coalesce((SELECT c.principal_id FROM credentials c WHERE c.id = sf.credential_id AND c.kind <> 'session'),
            (SELECT k.principal_id FROM user_ssh_keys k WHERE k.id = sf.credential_id), sf.principal_id)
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
REVOKE ALL ON FUNCTION hagane_ssf_tx_batch(uuid, bigint, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_ssf_tx_batch(uuid, bigint, bigint) TO hagane_app;

DROP TABLE ssf_tx_risk;
