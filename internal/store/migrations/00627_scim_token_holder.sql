-- +goose Up
-- A SCIM token names who holds it: '' for the identity provider itself,
-- or another caller such as forge-operator, which provisions the people
-- its User resources declare through the same provider. Minting a token
-- retires only the same holder's earlier ones, so the operator's token
-- doesn't cut off the IdP's own SCIM feed, nor the IdP's the operator's.
ALTER TABLE scim_tokens ADD COLUMN holder text NOT NULL DEFAULT ''
  CHECK (holder ~ '^[a-z0-9-]{0,63}$');

-- +goose Down
ALTER TABLE scim_tokens DROP COLUMN holder;
