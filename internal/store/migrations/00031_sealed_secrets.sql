-- +goose Up
-- Secrets Hagane must use, not just check, are sealed outside Postgres
-- (internal/secrets: OpenBao Transit, or a key file in development) and
-- stored here only as "hgs1:..." ciphertext bound to their row:
-- identity_providers.client_secret and audit_streams.secret. A value
-- without the prefix is one stored before sealing, which hagane secrets
-- migrate seals. The columns stay text; nothing here can read a secret.
--
-- The enterprise's owners now set a provider's client secret through the
-- API: sealed by the server, stored by this function.

-- Sets provider slug's client secret to the sealed value v ('' removes
-- it), for a holder of enterprise.idps.write. A value that isn't sealed is
-- refused: the API never stores a secret in the clear.
-- +goose StatementBegin
CREATE FUNCTION hagane_set_idp_secret(eid uuid, slug_ text, v text) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF v <> '' AND NOT starts_with(v, 'hgs1:') THEN
    RAISE EXCEPTION 'a client secret is stored sealed' USING ERRCODE = 'check_violation';
  END IF;
  IF NOT hagane_idp_admin(eid, 'enterprise.idps.write') THEN
    RETURN false;
  END IF;
  UPDATE identity_providers SET client_secret = v WHERE enterprise_id = eid AND slug = slug_;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_set_idp_secret(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_set_idp_secret(uuid, text, text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_set_idp_secret(uuid, text, text);
