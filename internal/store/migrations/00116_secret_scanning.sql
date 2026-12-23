-- +goose Up
-- Secret scanning (S1) is gitdb's (its design §11.9): it scans every push
-- with Gitleaks' rules and its own, refuses one that brings a credential
-- unless its pusher bypasses it, keeps the findings, and refuses its own
-- live tokens outright. Hagane adds its own tokens: the policy hook
-- refuses a push that brings a live one, with no bypass, as gitdb does
-- its own. This says how many of a push's Hagane tokens are live, by
-- their hashes (API, bot and agent tokens, Actions' job and registration
-- tokens, SCIM tokens); it learns nothing else about them.
-- +goose StatementBegin
CREATE FUNCTION hagane_live_token_count(hashes bytea[]) RETURNS integer
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT ((SELECT count(*) FROM credentials
            WHERE secret_hash = ANY (hashes) AND kind = 'token' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()))
        + (SELECT count(*) FROM scim_tokens WHERE secret_hash = ANY (hashes) AND (expires_at IS NULL OR expires_at > now()))
        + (SELECT count(*) FROM runner_tokens WHERE hash = ANY (hashes) AND expires_at > now()))::integer
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_live_token_count(bytea[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_live_token_count(bytea[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_live_token_count(bytea[]);
