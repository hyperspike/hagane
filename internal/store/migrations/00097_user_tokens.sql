-- +goose Up
-- Users' own API tokens: credentials of kind token, as bots and agents
-- have (00019), that a person mints for themself. Every one expires.

-- +goose StatementBegin
-- Mints a token for the caller, stored as its secret's hash. Only a
-- signed-in session may: a token can't mint others, so one that leaks
-- dies when it's revoked or expires. NULL: refused.
CREATE FUNCTION hagane_mint_user_token(secret bytea, name_ text, perms text[], repos uuid[],
  expires timestamptz, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  cid uuid;
BEGIN
  IF me IS NULL OR expires IS NULL OR expires <= at
     OR NOT EXISTS (SELECT 1 FROM principals WHERE id = me AND kind = 'user' AND deleted_at IS NULL)
     OR NOT EXISTS (SELECT 1 FROM credentials WHERE id = hagane_current_credential() AND principal_id = me AND kind = 'session') THEN
    RETURN NULL;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, created_at, expires_at, name, created_by)
  VALUES (me, 'token', secret, perms, repos, at, expires, name_, me)
  RETURNING id INTO cid;
  RETURN cid;
END $$;

-- Revokes the caller's own token cid; never a session.
CREATE FUNCTION hagane_revoke_user_token(cid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE credentials c SET revoked_at = at FROM principals p
  WHERE c.id = cid AND c.kind = 'token' AND c.revoked_at IS NULL
    AND p.id = c.principal_id AND p.id = hagane_current_principal() AND p.kind = 'user';
  RETURN FOUND;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_mint_user_token(bytea, text, text[], uuid[], timestamptz, timestamptz),
  hagane_revoke_user_token(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_mint_user_token(bytea, text, text[], uuid[], timestamptz, timestamptz),
  hagane_revoke_user_token(uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_revoke_user_token(uuid, timestamptz);
DROP FUNCTION hagane_mint_user_token(bytea, text, text[], uuid[], timestamptz, timestamptz);
