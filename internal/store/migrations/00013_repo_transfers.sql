-- +goose Up
-- Repository transfers: an offer of a repo to another org of its
-- enterprise, as gitdb's OfferTransfer/AcceptTransfer. The (org,
-- enterprise) foreign keys keep both orgs in the repo's enterprise.
CREATE TABLE repo_transfers (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL,
  repo_id       uuid NOT NULL REFERENCES repos,
  -- The repo as offered, for the new org, which can't see it until it's
  -- theirs. Neither changes while it is on offer: gitdb refuses renames.
  repo_name     text NOT NULL,
  gitdb_id      bigint,
  from_org      uuid NOT NULL,
  to_org        uuid NOT NULL,
  offered_by    uuid NOT NULL REFERENCES principals,
  state         text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'completed', 'cancelled', 'rejected', 'expired')),
  -- The new org's teams given a role on completing: [{"team": slug, "role": name}].
  teams         jsonb NOT NULL DEFAULT '[]',
  created_at    timestamptz NOT NULL,
  expires_at    timestamptz NOT NULL,
  decided_at    timestamptz,
  decided_by    uuid REFERENCES principals,
  CHECK (from_org <> to_org),
  FOREIGN KEY (from_org, enterprise_id) REFERENCES orgs (id, enterprise_id),
  FOREIGN KEY (to_org, enterprise_id) REFERENCES orgs (id, enterprise_id)
);
CREATE UNIQUE INDEX repo_transfers_pending ON repo_transfers (repo_id) WHERE state = 'pending';
CREATE INDEX repo_transfers_to ON repo_transfers (to_org, created_at) WHERE state = 'pending';

-- Seen by who may withdraw it (repo.transfer) or answer it
-- (org.transfers.respond in the new org).
ALTER TABLE repo_transfers ENABLE ROW LEVEL SECURITY;
CREATE POLICY repo_transfers_read ON repo_transfers FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND ('org.transfers.respond' = ANY(hagane_principal_org_perms(hagane_current_principal(), to_org))
      OR 'repo.transfer' = ANY(hagane_request_repo_perms(repo_id))));
CREATE POLICY repo_transfers_offer ON repo_transfers FOR INSERT TO hagane_app
  WITH CHECK (enterprise_id = hagane_current_enterprise() AND offered_by = hagane_current_principal()
    AND state = 'pending' AND 'repo.transfer' = ANY(hagane_request_repo_perms(repo_id))
    AND from_org = (SELECT org_id FROM repos WHERE id = repo_id));
-- Withdrawing, declining, lapsing. Completing is hagane_complete_transfer's.
CREATE POLICY repo_transfers_decide ON repo_transfers FOR UPDATE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise() AND state = 'pending'
    AND ('org.transfers.respond' = ANY(hagane_principal_org_perms(hagane_current_principal(), to_org))
      OR 'repo.transfer' = ANY(hagane_request_repo_perms(repo_id))))
  WITH CHECK (state IN ('pending', 'cancelled', 'rejected', 'expired'));

-- Completes a pending, unexpired transfer for one who may answer it in
-- the new org: the repo becomes the new org's, the old org's teams lose
-- their roles on it, and the new org's named teams get theirs. Returns the
-- repo's id, or NULL when there is no such transfer. A repo of the same
-- name in the new org fails on repos_live_name.
-- +goose StatementBegin
CREATE FUNCTION hagane_complete_transfer(tid uuid, teams jsonb, at timestamptz) RETURNS uuid
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  tr repo_transfers;
  e  jsonb;
  tm uuid;
  rl uuid;
BEGIN
  SELECT * INTO tr FROM repo_transfers WHERE id = tid AND state = 'pending' AND expires_at > at
    AND enterprise_id = hagane_current_enterprise() FOR UPDATE;
  IF NOT FOUND OR NOT 'org.transfers.respond' = ANY(hagane_principal_org_perms(hagane_current_principal(), tr.to_org)) THEN
    RETURN NULL;
  END IF;
  UPDATE repos SET org_id = tr.to_org, updated_at = at, version = version + 1 WHERE id = tr.repo_id AND deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  DELETE FROM team_repo_grants WHERE repo_id = tr.repo_id;
  FOR e IN SELECT * FROM jsonb_array_elements(teams) LOOP
    SELECT t.id INTO tm FROM teams t WHERE t.org_id = tr.to_org AND t.slug = e->>'team' AND t.deleted_at IS NULL;
    SELECT r.id INTO rl FROM roles r WHERE r.level = 'repo' AND r.name = e->>'role'
      AND (r.enterprise_id IS NULL OR r.enterprise_id = tr.enterprise_id) ORDER BY r.enterprise_id IS NULL LIMIT 1;
    IF tm IS NULL OR rl IS NULL THEN
      RAISE EXCEPTION 'unknown team or role %', e USING ERRCODE = 'invalid_parameter_value';
    END IF;
    INSERT INTO team_repo_grants (team_id, repo_id, role_id) VALUES (tm, tr.repo_id, rl)
      ON CONFLICT (team_id, repo_id) DO UPDATE SET role_id = EXCLUDED.role_id;
  END LOOP;
  UPDATE repo_transfers SET state = 'completed', teams = hagane_complete_transfer.teams, decided_at = at,
    decided_by = hagane_current_principal() WHERE id = tid;
  RETURN tr.repo_id;
END $$;
-- +goose StatementEnd

-- Whether the org has a live repo by the name: a transfer would collide.
-- It tells the offerer only that the name is taken, not what by.
CREATE FUNCTION hagane_org_has_repo(oid uuid, repo_name text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE r.org_id = oid AND lower(r.name) = lower(repo_name) AND r.deleted_at IS NULL
      AND o.enterprise_id = hagane_current_enterprise())
$$;

GRANT SELECT, INSERT, UPDATE ON repo_transfers TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_has_repo(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_has_repo(uuid, text) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_complete_transfer(uuid, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_complete_transfer(uuid, jsonb, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_org_has_repo(uuid, text);
DROP FUNCTION hagane_complete_transfer(uuid, jsonb, timestamptz);
DROP TABLE repo_transfers;
