-- +goose Up
-- SETs signed ES384 too (step-up-ssf-dbsc.md §2, Transmitting, Keys), for
-- receivers that are leaving P-256: a key of its own (signing_keys purpose
-- 'ssf-es384', or OpenBao Transit's ecdsa-p384 hagane-ssf-es384), in
-- /ssf/jwks.json beside the ES256 one. The enterprise's owner chooses a
-- receiver's algorithm, ES256 unless they say; every stream of the
-- receiver's is signed with it.

ALTER TABLE signing_keys DROP CONSTRAINT signing_keys_purpose_check;
ALTER TABLE signing_keys ADD CONSTRAINT signing_keys_purpose_check CHECK (purpose IN ('hagane', 'actions', 'registry', 'ssf', 'ssf-es384'));

ALTER TABLE ssf_tx_receivers ADD COLUMN signing_alg text NOT NULL DEFAULT 'ES256' CHECK (signing_alg IN ('ES256', 'ES384'));

-- +goose Down
ALTER TABLE ssf_tx_receivers DROP COLUMN signing_alg;
DELETE FROM signing_keys WHERE purpose = 'ssf-es384';
DELETE FROM signing_key_floors WHERE purpose = 'ssf-es384';
ALTER TABLE signing_keys DROP CONSTRAINT signing_keys_purpose_check;
ALTER TABLE signing_keys ADD CONSTRAINT signing_keys_purpose_check CHECK (purpose IN ('hagane', 'actions', 'registry', 'ssf'));
