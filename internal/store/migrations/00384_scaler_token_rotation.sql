-- +goose Up
-- A scaler's token rotates itself (docs/design/runner-autoscaling.md,
-- "Rotating the scaler's credential"), so no person rotates it by hand.
--
--   - The caller's own bot token, by the scope's runners permission, is
--     swapped for a new one with its name, permissions and repos. The old
--     one keeps working for an overlap (an hour), then expires; the new one
--     revokes it at once when the scaler has stored it.
--   - A rotation that was never picked up (the scaler crashed before it
--     stored the new token) can be done again from the old token, while it
--     overlaps: the unused successor is revoked and another is made. Once
--     the successor has been used, the old token can't rotate again, so a
--     copy of it can't fork the chain.

ALTER TABLE credentials ADD COLUMN rotated_from uuid REFERENCES credentials ON DELETE SET NULL;
CREATE INDEX credentials_rotated_from ON credentials (rotated_from) WHERE rotated_from IS NOT NULL;

-- +goose StatementBegin
-- The caller's credential, if it is a live bot token and the caller holds
-- the runners permission of the scope (org oid, or repo rid): what a
-- rotation starts from. No row otherwise. lifetime is what it was made to
-- live: a rotation cuts its expiry to the overlap, so once rotated it is
-- its newest successor's.
CREATE FUNCTION hagane_scaler_token(oid uuid, rid uuid, at timestamptz)
RETURNS TABLE (id uuid, name text, permissions text[], repo_ids uuid[], created_at timestamptz, expires_at timestamptz,
               rotated_from uuid, lifetime interval)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); eid uuid;
BEGIN
  IF rid IS NOT NULL THEN
    SELECT p.enterprise_id INTO eid FROM repos p WHERE p.id = rid AND p.deleted_at IS NULL;
  ELSE
    SELECT o.enterprise_id INTO eid FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL;
  END IF;
  IF eid IS NULL OR NOT hagane_runners_scope_ok(me, eid, CASE WHEN rid IS NULL THEN oid END, rid) THEN
    RETURN;
  END IF;
  RETURN QUERY
  SELECT c.id, c.name, c.permissions, c.repo_ids, c.created_at, c.expires_at, c.rotated_from,
         coalesce((SELECT n.expires_at - n.created_at FROM credentials n WHERE n.rotated_from = c.id
                   ORDER BY n.created_at DESC, n.id LIMIT 1), c.expires_at - c.created_at)
  FROM credentials c JOIN principals p ON p.id = c.principal_id
  WHERE c.id = hagane_current_credential() AND c.principal_id = me AND c.kind = 'token' AND p.kind = 'bot'
    AND c.revoked_at IS NULL AND c.expires_at > at;
END $$;

-- Rotates the caller's bot token: a new token, whose secret's hash is th,
-- expiring at expires, with the old one's name, permissions and repos;
-- the old one then expires by overlap_until (sooner if it already did).
-- outcome: 'rotated'; 'superseded' when the old token's successor has
-- been used (nothing changes); 'missing' when the caller's credential
-- isn't a live bot token of the scope's runners permission. replaced is
-- an unused successor this rotation revoked.
CREATE FUNCTION hagane_rotate_scaler_token(oid uuid, rid uuid, th bytea, expires timestamptz, overlap_until timestamptz,
                                           at timestamptz)
RETURNS TABLE (outcome text, new_id uuid, old_id uuid, old_expires_at timestamptz, replaced uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); cur record; nxt credentials; nid uuid; oexp timestamptz;
BEGIN
  SELECT * INTO cur FROM hagane_scaler_token(oid, rid, at);
  IF NOT FOUND OR expires IS NULL OR expires <= at THEN
    RETURN QUERY SELECT 'missing'::text, NULL::uuid, NULL::uuid, NULL::timestamptz, NULL::uuid;
    RETURN;
  END IF;
  -- One rotation of a token at a time.
  PERFORM 1 FROM credentials c WHERE c.id = cur.id FOR UPDATE;
  SELECT * INTO nxt FROM credentials c WHERE c.rotated_from = cur.id AND c.revoked_at IS NULL AND c.expires_at > at
  ORDER BY c.created_at DESC LIMIT 1;
  IF FOUND AND nxt.last_used_at IS NOT NULL THEN
    RETURN QUERY SELECT 'superseded'::text, nxt.id, cur.id, cur.expires_at, NULL::uuid;
    RETURN;
  END IF;
  IF FOUND THEN
    UPDATE credentials SET revoked_at = at WHERE id = nxt.id;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, created_at, expires_at, name, created_by,
                           rotated_from)
  VALUES (me, 'token', th, cur.permissions, cur.repo_ids, at, expires, cur.name, me, cur.id)
  RETURNING id INTO nid;
  UPDATE credentials SET expires_at = least(expires_at, overlap_until) WHERE id = cur.id RETURNING expires_at INTO oexp;
  RETURN QUERY SELECT 'rotated'::text, nid, cur.id, oexp, nxt.id;
END $$;

-- Revokes the token the caller's bot token was rotated from, if it is
-- still live: the scaler has stored the new one. Returns its id, or null.
CREATE FUNCTION hagane_revoke_rotated_token(oid uuid, rid uuid, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE cur record; prev uuid;
BEGIN
  SELECT * INTO cur FROM hagane_scaler_token(oid, rid, at);
  IF NOT FOUND OR cur.rotated_from IS NULL THEN
    RETURN NULL;
  END IF;
  UPDATE credentials SET revoked_at = at
  WHERE id = cur.rotated_from AND principal_id = hagane_current_principal() AND revoked_at IS NULL AND expires_at > at
  RETURNING id INTO prev;
  RETURN prev;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_scaler_token(uuid, uuid, timestamptz),
  hagane_rotate_scaler_token(uuid, uuid, bytea, timestamptz, timestamptz, timestamptz),
  hagane_revoke_rotated_token(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_scaler_token(uuid, uuid, timestamptz),
  hagane_rotate_scaler_token(uuid, uuid, bytea, timestamptz, timestamptz, timestamptz),
  hagane_revoke_rotated_token(uuid, uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_revoke_rotated_token(uuid, uuid, timestamptz);
DROP FUNCTION hagane_rotate_scaler_token(uuid, uuid, bytea, timestamptz, timestamptz, timestamptz);
DROP FUNCTION hagane_scaler_token(uuid, uuid, timestamptz);
ALTER TABLE credentials DROP COLUMN rotated_from;
