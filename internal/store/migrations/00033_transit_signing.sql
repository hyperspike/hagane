-- +goose Up
-- The issuer's keys move to OpenBao's Transit engine (an ecdsa-p256 key,
-- each version one signing key; the private key never leaves OpenBao).
-- signing_keys stays for development, where the keys are here, and for
-- the handover: when a server first signs with Transit, it drops each
-- key's private half, keeps its public key, and publishes it until tokens
-- it signed have expired (retired_at, in the future). 00032 is the avatar
-- work's.
ALTER TABLE signing_keys ALTER COLUMN private_key DROP NOT NULL;
ALTER TABLE signing_keys ADD COLUMN public_key bytea; -- SPKI DER, when private_key is gone
ALTER TABLE signing_keys ADD CONSTRAINT signing_keys_some_key CHECK (private_key IS NOT NULL OR public_key IS NOT NULL);

-- +goose Down
-- A key without its private half can't go back: it is removed.
DELETE FROM signing_keys WHERE private_key IS NULL;
ALTER TABLE signing_keys DROP CONSTRAINT signing_keys_some_key;
ALTER TABLE signing_keys DROP COLUMN public_key;
ALTER TABLE signing_keys ALTER COLUMN private_key SET NOT NULL;
