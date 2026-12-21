-- +goose Up
-- Bots and agents, managed through the API. Each belongs to an org
-- (principals.org_id) and is a member of it:
--
--   - a bot is a service identity the org's owners (org.bots.write)
--     create; it gets access like anyone, through teams and collaborator
--     roles, and may be bound to a SPIFFE ID;
--   - an agent acts for the member who created it (on_behalf_of): what it
--     may do is the intersection of its own grants and that human's, so its
--     human gives it repo roles directly (hagane_set_agent_repo) without
--     repo.collaborators.write, since it can never exceed them.
--
-- Neither has a password or a session: they authenticate with short-lived
-- tokens (credentials.expires_at, always set for them) minted here, and
-- later SPIFFE JWT-SVIDs. Who may manage one (hagane_can_manage): for a
-- bot, its org's owners; for an agent, its human and its org's owners.
-- Agents manage nothing.
ALTER TABLE principals
  ADD COLUMN org_id      uuid REFERENCES orgs,
  ADD COLUMN description text NOT NULL DEFAULT '',
  ADD COLUMN spiffe_id   text,
  ADD CONSTRAINT principals_spiffe_bot CHECK (spiffe_id IS NULL OR kind = 'bot'),
  ADD CONSTRAINT principals_spiffe_form CHECK (spiffe_id IS NULL OR spiffe_id ~ '^spiffe://[a-z0-9.-]+(/[A-Za-z0-9._~%!$&''()*+,;=:@-]+)+$');
CREATE UNIQUE INDEX principals_spiffe ON principals (spiffe_id) WHERE spiffe_id IS NOT NULL AND deleted_at IS NULL;
CREATE INDEX principals_org ON principals (org_id) WHERE org_id IS NOT NULL AND deleted_at IS NULL;

ALTER TABLE credentials
  ADD COLUMN name       text NOT NULL DEFAULT '',
  ADD COLUMN created_by uuid REFERENCES principals;

-- Whether the request's principal may manage bot or agent p.
CREATE FUNCTION hagane_can_manage(p uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT CASE pr.kind
      WHEN 'bot' THEN 'org.bots.write' = ANY(hagane_principal_org_perms(me.id, pr.org_id))
      WHEN 'agent' THEN pr.on_behalf_of = me.id OR 'org.agents.write' = ANY(hagane_principal_org_perms(me.id, pr.org_id))
      ELSE false END
    FROM principals pr, principals me
    WHERE pr.id = p AND pr.deleted_at IS NULL AND pr.org_id IS NOT NULL
      AND me.id = hagane_current_principal() AND me.deleted_at IS NULL AND me.kind <> 'agent'
      AND pr.enterprise_id = me.enterprise_id), false)
$$;

-- Creates a bot or an agent in org oid, as a member of it: a bot for a
-- caller with org.bots.write, an agent acting for a calling user with
-- org.agents.create. Returns its id; NULL when the caller may not.
-- +goose StatementBegin
CREATE FUNCTION hagane_create_workload(oid uuid, k text, login_ text, display text, descr text, spiffe text, at timestamptz)
RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me principals;
  o  orgs;
  id_ uuid := gen_random_uuid();
BEGIN
  SELECT * INTO me FROM principals WHERE id = hagane_current_principal() AND deleted_at IS NULL;
  SELECT * INTO o FROM orgs WHERE id = oid AND deleted_at IS NULL;
  IF me.id IS NULL OR o.id IS NULL OR o.enterprise_id <> me.enterprise_id OR me.kind = 'agent'
     OR NOT (CASE k WHEN 'bot' THEN 'org.bots.write' WHEN 'agent' THEN 'org.agents.create' END)
       = ANY(hagane_principal_org_perms(me.id, oid))
     OR (k = 'agent' AND me.kind <> 'user') OR (k = 'agent' AND spiffe IS NOT NULL) THEN
    RETURN NULL;
  END IF;
  INSERT INTO principals (id, enterprise_id, login, kind, on_behalf_of, display_name, created_at, org_id, description, spiffe_id)
  VALUES (id_, o.enterprise_id, login_, k, CASE k WHEN 'agent' THEN me.id END, display, at, oid, descr, spiffe);
  INSERT INTO org_members (org_id, principal_id, role_id)
  SELECT oid, id_, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'member';
  RETURN id_;
END $$;
-- +goose StatementEnd

-- Changes a bot's or agent's name, description and (a bot's) SPIFFE ID.
-- +goose StatementBegin
CREATE FUNCTION hagane_update_workload(p uuid, display text, descr text, set_spiffe boolean, spiffe text)
RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_can_manage(p) THEN
    RETURN false;
  END IF;
  UPDATE principals SET display_name = coalesce(display, display_name), description = coalesce(descr, description),
    spiffe_id = CASE WHEN set_spiffe THEN spiffe ELSE spiffe_id END
  WHERE id = p;
  RETURN true;
END $$;
-- +goose StatementEnd

-- Deletes a bot or agent: soft-deletes it, revokes every token it holds,
-- and takes its memberships and grants away. Its login stays taken.
-- +goose StatementBegin
CREATE FUNCTION hagane_delete_workload(p uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_can_manage(p) THEN
    RETURN false;
  END IF;
  UPDATE principals SET deleted_at = at, gitdb_issuer = NULL, spiffe_id = NULL WHERE id = p;
  UPDATE credentials SET revoked_at = at WHERE principal_id = p AND revoked_at IS NULL;
  DELETE FROM team_members WHERE principal_id = p;
  DELETE FROM repo_grants WHERE principal_id = p;
  DELETE FROM org_members WHERE principal_id = p;
  RETURN true;
END $$;
-- +goose StatementEnd

-- Mints a token for bot or agent p, stored as its secret's hash. It must
-- expire; permissions NULL is all of p's, repo_ids NULL all its repos.
-- +goose StatementBegin
CREATE FUNCTION hagane_mint_workload_token(p uuid, secret bytea, name_ text, perms text[], repos uuid[],
  expires timestamptz, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cid uuid;
BEGIN
  IF NOT hagane_can_manage(p) OR expires IS NULL OR expires <= at THEN
    RETURN NULL;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, created_at, expires_at, name, created_by)
  VALUES (p, 'token', secret, perms, repos, at, expires, name_, hagane_current_principal())
  RETURNING id INTO cid;
  RETURN cid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_revoke_workload_token(p uuid, cid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_can_manage(p) THEN
    RETURN false;
  END IF;
  UPDATE credentials SET revoked_at = at WHERE id = cid AND principal_id = p AND revoked_at IS NULL;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

-- The tokens of bot or agent p, for one who may manage it.
CREATE FUNCTION hagane_workload_tokens(p uuid)
RETURNS TABLE (id uuid, name text, permissions text[], repo_ids uuid[], created_at timestamptz,
               expires_at timestamptz, last_used_at timestamptz, revoked_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.name, c.permissions, c.repo_ids, c.created_at, c.expires_at, c.last_used_at, c.revoked_at
  FROM credentials c WHERE c.principal_id = p AND c.kind = 'token' AND hagane_can_manage(p)
  ORDER BY c.created_at DESC, c.id
$$;

-- Gives agent p role rl on repo rid of its org (NULL rl takes it away),
-- for its human or its org's owners. Capped by its human, so it needs no
-- repo.collaborators.write.
-- +goose StatementBegin
CREATE FUNCTION hagane_set_agent_repo(p uuid, rid uuid, rl uuid) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_can_manage(p) OR NOT EXISTS (
       SELECT 1 FROM principals a JOIN repos r ON r.id = rid AND r.org_id = a.org_id AND r.deleted_at IS NULL
       WHERE a.id = p AND a.kind = 'agent') THEN
    RETURN false;
  END IF;
  IF rl IS NULL THEN
    DELETE FROM repo_grants WHERE repo_id = rid AND principal_id = p;
  ELSE
    INSERT INTO repo_grants (repo_id, principal_id, role_id) VALUES (rid, p, rl)
    ON CONFLICT (repo_id, principal_id) DO UPDATE SET role_id = EXCLUDED.role_id;
  END IF;
  RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_can_manage(uuid), hagane_create_workload(uuid, text, text, text, text, text, timestamptz),
  hagane_update_workload(uuid, text, text, boolean, text), hagane_delete_workload(uuid, timestamptz),
  hagane_mint_workload_token(uuid, bytea, text, text[], uuid[], timestamptz, timestamptz),
  hagane_revoke_workload_token(uuid, uuid, timestamptz), hagane_workload_tokens(uuid),
  hagane_set_agent_repo(uuid, uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_can_manage(uuid), hagane_create_workload(uuid, text, text, text, text, text, timestamptz),
  hagane_update_workload(uuid, text, text, boolean, text), hagane_delete_workload(uuid, timestamptz),
  hagane_mint_workload_token(uuid, bytea, text, text[], uuid[], timestamptz, timestamptz),
  hagane_revoke_workload_token(uuid, uuid, timestamptz), hagane_workload_tokens(uuid),
  hagane_set_agent_repo(uuid, uuid, uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_set_agent_repo(uuid, uuid, uuid);
DROP FUNCTION hagane_workload_tokens(uuid);
DROP FUNCTION hagane_revoke_workload_token(uuid, uuid, timestamptz);
DROP FUNCTION hagane_mint_workload_token(uuid, bytea, text, text[], uuid[], timestamptz, timestamptz);
DROP FUNCTION hagane_delete_workload(uuid, timestamptz);
DROP FUNCTION hagane_update_workload(uuid, text, text, boolean, text);
DROP FUNCTION hagane_create_workload(uuid, text, text, text, text, text, timestamptz);
DROP FUNCTION hagane_can_manage(uuid);
ALTER TABLE credentials DROP COLUMN created_by, DROP COLUMN name;
DROP INDEX principals_org;
DROP INDEX principals_spiffe;
ALTER TABLE principals DROP CONSTRAINT principals_spiffe_form, DROP CONSTRAINT principals_spiffe_bot,
  DROP COLUMN spiffe_id, DROP COLUMN description, DROP COLUMN org_id;
