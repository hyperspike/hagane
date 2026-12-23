-- +goose Up
-- SSH keys that log in to git over gitdb's SSH door: users' own, and
-- repos' deploy keys. Hagane keeps them and registers each in gitdb, which
-- authenticates the key and asks Hagane's AuthzProvider about what it
-- does. An SSH key is only good while Hagane has it: Check refuses a key
-- gitdb knows and Hagane doesn't, so one left behind in gitdb by a failed
-- request does nothing.
--
-- A user's key acts as the user. A deploy key belongs to one repo, not to
-- whoever added it: it reads, or reads and pushes, that repo alone, under
-- its rulesets with no bypass. In gitdb a deploy key is a key of one
-- gitdb user, hagane-deploy-keys, scoped to its repo; that user is no
-- Hagane principal, so nothing else it might do is allowed.

CREATE TABLE user_ssh_keys (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  principal_id  uuid NOT NULL REFERENCES principals,
  title         text NOT NULL DEFAULT '' CHECK (length(title) <= 255),
  public_key    text NOT NULL CHECK (length(public_key) <= 16384),
  fingerprint   text NOT NULL,
  -- gitdb's credential id
  gitdb_id      bigint NOT NULL,
  created_at    timestamptz NOT NULL,
  deleted_at    timestamptz
);
CREATE INDEX user_ssh_keys_principal ON user_ssh_keys (principal_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX user_ssh_keys_gitdb ON user_ssh_keys (gitdb_id);

CREATE TABLE deploy_keys (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  repo_id       uuid NOT NULL REFERENCES repos,
  title         text NOT NULL CHECK (length(title) BETWEEN 1 AND 255),
  public_key    text NOT NULL CHECK (length(public_key) <= 16384),
  fingerprint   text NOT NULL,
  -- write: it may push; otherwise it only reads.
  write         boolean NOT NULL DEFAULT false,
  gitdb_id      bigint NOT NULL,
  created_by    uuid NOT NULL REFERENCES principals,
  created_at    timestamptz NOT NULL,
  deleted_at    timestamptz
);
CREATE INDEX deploy_keys_repo ON deploy_keys (repo_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX deploy_keys_gitdb ON deploy_keys (gitdb_id);

-- gitdb authenticates a key by its fingerprint alone, so a key is one
-- user's or one repo's, across every enterprise.
-- +goose StatementBegin
CREATE FUNCTION hagane_ssh_key_taken(fp text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM user_ssh_keys WHERE fingerprint = fp AND deleted_at IS NULL)
      OR EXISTS (SELECT 1 FROM deploy_keys WHERE fingerprint = fp AND deleted_at IS NULL)
$$;
-- +goose StatementEnd
CREATE UNIQUE INDEX user_ssh_keys_fingerprint ON user_ssh_keys (fingerprint) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX deploy_keys_fingerprint ON deploy_keys (fingerprint) WHERE deleted_at IS NULL;

-- A user sees and manages their own; only a user, from a signed-in
-- session, adds one, as for API tokens (00097): a token can't make a
-- credential that outlives it.
ALTER TABLE user_ssh_keys ENABLE ROW LEVEL SECURITY;
CREATE POLICY user_ssh_keys_own ON user_ssh_keys FOR SELECT TO hagane_app
  USING (principal_id = hagane_current_principal());
CREATE POLICY user_ssh_keys_add ON user_ssh_keys FOR INSERT TO hagane_app
  WITH CHECK (principal_id = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM principals WHERE id = principal_id AND kind = 'user' AND deleted_at IS NULL)
    AND EXISTS (SELECT 1 FROM credentials c WHERE c.id = hagane_current_credential() AND c.principal_id = user_ssh_keys.principal_id
      AND c.kind = 'session')
    AND NOT hagane_ssh_key_taken(fingerprint));
CREATE POLICY user_ssh_keys_remove ON user_ssh_keys FOR UPDATE TO hagane_app
  USING (principal_id = hagane_current_principal() AND deleted_at IS NULL)
  WITH CHECK (principal_id = hagane_current_principal());
GRANT SELECT, INSERT ON user_ssh_keys TO hagane_app;
GRANT UPDATE (deleted_at) ON user_ssh_keys TO hagane_app;

-- A repo's deploy keys, to holders of repo.deploykeys.read or .write.
ALTER TABLE deploy_keys ENABLE ROW LEVEL SECURITY;
CREATE POLICY deploy_keys_read ON deploy_keys FOR SELECT TO hagane_app
  USING ('repo.deploykeys.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY deploy_keys_add ON deploy_keys FOR INSERT TO hagane_app
  WITH CHECK ('repo.deploykeys.write' = ANY(hagane_request_repo_perms(repo_id))
    AND created_by = hagane_current_principal()
    AND enterprise_id = (SELECT r.enterprise_id FROM repos r WHERE r.id = repo_id AND r.deleted_at IS NULL)
    AND NOT hagane_ssh_key_taken(fingerprint));
CREATE POLICY deploy_keys_remove ON deploy_keys FOR UPDATE TO hagane_app
  USING ('repo.deploykeys.write' = ANY(hagane_request_repo_perms(repo_id)) AND deleted_at IS NULL)
  WITH CHECK ('repo.deploykeys.write' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT ON deploy_keys TO hagane_app;
GRANT UPDATE (deleted_at) ON deploy_keys TO hagane_app;

-- What gitdb's SSH key cred, used by gitdb principal gp on gitdb repo
-- grid, is to Hagane: 'user' for a live key of that user, 'deploy' for a
-- live deploy key (write: it may push; repo_ok: it is this repo's), ''
-- for anything else, which Check refuses.
-- +goose StatementBegin
CREATE FUNCTION hagane_gitdb_ssh_key(cred bigint, gp bigint, grid bigint,
  OUT kind text, OUT write boolean, OUT repo_ok boolean, OUT default_branch text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  kind := ''; write := false; repo_ok := false; default_branch := '';
  IF EXISTS (SELECT 1 FROM user_ssh_keys k JOIN principals p ON p.id = k.principal_id
             WHERE k.gitdb_id = cred AND k.deleted_at IS NULL AND p.gitdb_id = gp AND p.deleted_at IS NULL) THEN
    kind := 'user';
    RETURN;
  END IF;
  SELECT 'deploy', d.write, r.gitdb_id IS NOT DISTINCT FROM grid, r.default_branch
    INTO kind, write, repo_ok, default_branch
  FROM deploy_keys d JOIN repos r ON r.id = d.repo_id AND r.deleted_at IS NULL
  WHERE d.gitdb_id = cred AND d.deleted_at IS NULL;
  IF NOT FOUND THEN
    kind := ''; write := false; repo_ok := false; default_branch := '';
  END IF;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_gitdb_ssh_key(bigint, bigint, bigint), hagane_ssh_key_taken(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_gitdb_ssh_key(bigint, bigint, bigint), hagane_ssh_key_taken(text) TO hagane_app;

-- Removing a key drops gitdb's cached answers for it at once: for a
-- user's, that user's; for a deploy key, its repo's.
-- +goose StatementBegin
CREATE FUNCTION hagane_ssh_key_authz() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE gid bigint;
BEGIN
  IF TG_TABLE_NAME = 'user_ssh_keys' THEN
    SELECT p.gitdb_id INTO gid FROM principals p WHERE p.id = NEW.principal_id;
    IF gid IS NOT NULL THEN
      PERFORM pg_notify('hagane_authz', json_build_object('principals', ARRAY[gid], 'repos', '{}'::bigint[])::text);
    END IF;
  ELSE
    SELECT r.gitdb_id INTO gid FROM repos r WHERE r.id = NEW.repo_id;
    IF gid IS NOT NULL THEN
      PERFORM pg_notify('hagane_authz', json_build_object('principals', '{}'::bigint[], 'repos', ARRAY[gid])::text);
    END IF;
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER user_ssh_keys_authz AFTER UPDATE OF deleted_at ON user_ssh_keys
  FOR EACH ROW WHEN (NEW.deleted_at IS NOT NULL) EXECUTE FUNCTION hagane_ssh_key_authz();
CREATE TRIGGER deploy_keys_authz AFTER UPDATE OF deleted_at ON deploy_keys
  FOR EACH ROW WHEN (NEW.deleted_at IS NOT NULL) EXECUTE FUNCTION hagane_ssh_key_authz();

-- The gitdb user that holds deploy keys is no one's to take.
INSERT INTO namespaces (name, kind, owner_id)
VALUES ('hagane-deploy-keys', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE name = 'hagane-deploy-keys' AND kind = 'reserved';
DROP TRIGGER deploy_keys_authz ON deploy_keys;
DROP TRIGGER user_ssh_keys_authz ON user_ssh_keys;
DROP FUNCTION hagane_ssh_key_authz();
DROP FUNCTION hagane_gitdb_ssh_key(bigint, bigint, bigint);
DROP TABLE deploy_keys;
DROP TABLE user_ssh_keys;
DROP FUNCTION hagane_ssh_key_taken(text);
