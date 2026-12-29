-- +goose Up
-- Shared Signals transmitter follow-ups (docs/design/step-up-ssf-dbsc.md
-- §2, Transmitting), as Dan decided them:
--
-- include_email: a SET's subject is the person's iss_sub alone unless an
-- owner turns this on for the stream; then their address is an alias. A
-- receiver can't turn it on.
--
-- status_by: who set the stream's status. An owner's paused or disabled
-- sticks: the receiver can't change it through the status endpoint (403),
-- only an owner can. status_by_principal is which owner.
--
-- token_revoked_at: a receiver's token found in a push (leaked-token-push)
-- is revoked when the rule enforces; it opens nothing until an owner
-- issues a new one. Its streams still deliver by push.

ALTER TABLE ssf_tx_streams
  ADD COLUMN include_email boolean NOT NULL DEFAULT false,
  ADD COLUMN status_by text NOT NULL DEFAULT 'receiver' CHECK (status_by IN ('receiver', 'owner')),
  ADD COLUMN status_by_principal uuid REFERENCES principals ON DELETE SET NULL;
-- Who paused a stream before this was kept isn't known: an owner's, so it
-- sticks.
UPDATE ssf_tx_streams SET status_by = 'owner' WHERE status <> 'enabled';

ALTER TABLE ssf_tx_receivers
  ADD COLUMN token_revoked_at timestamptz,
  ADD COLUMN token_revoked_reason text NOT NULL DEFAULT '' CHECK (length(token_revoked_reason) <= 500);

-- +goose StatementBegin
-- Live Hagane tokens among these hashes: now a Shared Signals receiver's
-- too, unless it was revoked.
CREATE OR REPLACE FUNCTION hagane_live_token_count(hashes bytea[]) RETURNS integer
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT ((SELECT count(*) FROM credentials
            WHERE secret_hash = ANY (hashes) AND kind = 'token' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()))
        + (SELECT count(*) FROM scim_tokens WHERE secret_hash = ANY (hashes) AND (expires_at IS NULL OR expires_at > now()))
        + (SELECT count(*) FROM runner_tokens WHERE hash = ANY (hashes) AND expires_at > now())
        + (SELECT count(*) FROM ssf_tx_receivers WHERE token_hash = ANY (hashes) AND token_revoked_at IS NULL))::integer
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The Shared Signals receivers whose live tokens are among these hashes,
-- for leaked-token-push: not credentials that freeze, so the rule revokes
-- their tokens instead.
CREATE FUNCTION hagane_live_ssf_receiver_ids(hashes bytea[]) RETURNS TABLE (id uuid, token_hash bytea, enterprise_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, r.token_hash, r.enterprise_id FROM ssf_tx_receivers r
  WHERE r.token_hash = ANY (hashes) AND r.token_revoked_at IS NULL
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- An enforcing leaked-token-push finding's response to a receiver's token
-- (no principal): revoked, if the receiver is the finding's enterprise's
-- and its token is live, and audited as the detector's. Returns what was
-- done: '' for nothing.
CREATE FUNCTION hagane_finding_revoke_ssf_token(fid uuid, rid uuid, at_ timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f security_findings;
  name_ text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO f FROM security_findings x WHERE x.id = fid FOR UPDATE;
  IF NOT FOUND OR f.state NOT IN ('open', 'confirmed') THEN
    RETURN '';
  END IF;
  UPDATE ssf_tx_receivers r SET token_revoked_at = at_, token_revoked_reason = 'Revoked by the ' || f.rule_id || ' rule.'
  WHERE r.id = rid AND r.enterprise_id = f.enterprise_id AND r.token_revoked_at IS NULL
  RETURNING r.name INTO name_;
  IF NOT FOUND THEN
    RETURN '';
  END IF;
  UPDATE security_findings x SET response = 'revoked_ssf_token' WHERE x.id = fid;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (f.enterprise_id, at_, 'ssf.receiver.token.revoked', 'detect', 'hagane', 'bot', 'ssf_receiver:' || rid,
    jsonb_build_object('finding', fid, 'rule', f.rule_id, 'name', name_));
  RETURN 'revoked_ssf_token';
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_live_ssf_receiver_ids(bytea[]), hagane_finding_revoke_ssf_token(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_live_ssf_receiver_ids(bytea[]), hagane_finding_revoke_ssf_token(uuid, uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_finding_revoke_ssf_token(uuid, uuid, timestamptz);
DROP FUNCTION hagane_live_ssf_receiver_ids(bytea[]);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_live_token_count(hashes bytea[]) RETURNS integer
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT ((SELECT count(*) FROM credentials
            WHERE secret_hash = ANY (hashes) AND kind = 'token' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()))
        + (SELECT count(*) FROM scim_tokens WHERE secret_hash = ANY (hashes) AND (expires_at IS NULL OR expires_at > now()))
        + (SELECT count(*) FROM runner_tokens WHERE hash = ANY (hashes) AND expires_at > now()))::integer
$$;
-- +goose StatementEnd
ALTER TABLE ssf_tx_receivers DROP COLUMN token_revoked_reason, DROP COLUMN token_revoked_at;
ALTER TABLE ssf_tx_streams DROP COLUMN status_by_principal, DROP COLUMN status_by, DROP COLUMN include_email;
