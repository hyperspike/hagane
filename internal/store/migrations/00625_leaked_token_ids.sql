-- +goose Up
-- Which live Hagane tokens a refused push carried (security-signals.md
-- §4.3, leaked-token-push): the API, bot and agent tokens among these
-- hashes, by id, so the rule can freeze each. SCIM, job and registration
-- tokens are refused the same, but aren't credentials that freeze.
-- +goose StatementBegin
CREATE FUNCTION hagane_live_token_ids(hashes bytea[]) RETURNS TABLE (id uuid, secret_hash bytea)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.secret_hash FROM credentials c
  WHERE c.secret_hash = ANY (hashes) AND c.kind = 'token' AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > now())
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_live_token_ids(bytea[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_live_token_ids(bytea[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_live_token_ids(bytea[]);
