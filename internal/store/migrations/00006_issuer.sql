-- +goose Up
-- Hagane signs the tokens gitdb (and later Codeboard and the registry)
-- verify, with ES256 keys kept here. The newest live key signs; every key
-- not yet retired is published in the JWKS, so a rotation never breaks a
-- token in flight. Private keys move to KMS with the secret-store work.
CREATE TABLE signing_keys (
  kid         text PRIMARY KEY,
  private_key bytea NOT NULL, -- PKCS #8 DER
  created_at  timestamptz NOT NULL,
  retired_at  timestamptz
);
ALTER TABLE signing_keys ENABLE ROW LEVEL SECURITY;
CREATE POLICY signing_keys_server ON signing_keys FOR ALL TO hagane_app USING (true) WITH CHECK (true);
GRANT SELECT, INSERT, UPDATE ON signing_keys TO hagane_app;

-- The request principal's gitdb id, NULL until it is synced to gitdb.
CREATE FUNCTION hagane_current_gitdb_id() RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT gitdb_id FROM principals WHERE id = hagane_current_principal()
$$;
REVOKE ALL ON FUNCTION hagane_current_gitdb_id() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_current_gitdb_id() TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_current_gitdb_id();
DROP TABLE signing_keys;
