-- +goose Up
-- A person's gitdb account is made when they sign in, and when they first
-- ask for a git token, not only by SCIM and hagane sync-gitdb-users: someone
-- an identity provider signed in can use git straight away.

-- The person's gitdb account as Hagane knows it: 0 and '' where gitdb has
-- none yet, or it isn't linked. People only, and not deleted ones.
CREATE FUNCTION hagane_user_gitdb(p uuid) RETURNS TABLE (login text, gitdb_id bigint, gitdb_issuer text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT login, coalesce(gitdb_id, 0), coalesce(gitdb_issuer, '') FROM principals
  WHERE id = p AND kind = 'user' AND deleted_at IS NULL
$$;

-- Records the person's gitdb user (gid, once) or its link under issuer,
-- and audits what changed: nothing is recorded or audited twice, so two
-- sign-ins at once audit it once. via is what made it (login,
-- CreateGitToken).
-- +goose StatementBegin
CREATE FUNCTION hagane_user_set_gitdb(p uuid, gid bigint, issuer text, via text, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me principals;
BEGIN
  IF gid <> 0 THEN
    UPDATE principals SET gitdb_id = gid
    WHERE id = p AND kind = 'user' AND deleted_at IS NULL AND gitdb_id IS NULL
    RETURNING * INTO me;
    IF NOT FOUND THEN RETURN false; END IF;
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
    VALUES (me.enterprise_id, at, 'gitdb.user_created', via, me.id, me.login, 'user', 'principal:' || me.id,
            jsonb_build_object('login', me.login, 'gitdb_id', gid));
    RETURN true;
  END IF;
  IF coalesce(issuer, '') = '' THEN RETURN false; END IF;
  UPDATE principals SET gitdb_issuer = issuer
  WHERE id = p AND kind = 'user' AND deleted_at IS NULL AND gitdb_id IS NOT NULL
    AND gitdb_issuer IS DISTINCT FROM issuer
  RETURNING * INTO me;
  IF NOT FOUND THEN RETURN false; END IF;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail)
  VALUES (me.enterprise_id, at, 'gitdb.user_linked', via, me.id, me.login, 'user', 'principal:' || me.id,
          jsonb_build_object('login', me.login, 'gitdb_id', me.gitdb_id, 'issuer', issuer));
  RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_user_gitdb(uuid), hagane_user_set_gitdb(uuid, bigint, text, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_user_gitdb(uuid), hagane_user_set_gitdb(uuid, bigint, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_user_set_gitdb(uuid, bigint, text, text, timestamptz);
DROP FUNCTION hagane_user_gitdb(uuid);
