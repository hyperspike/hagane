-- +goose Up
-- The issuer a principal's gitdb user is linked under (its subject is the
-- principal's id), so a sync links users made before Hagane issued
-- tokens, and links again when the issuer URL changes.
ALTER TABLE principals ADD COLUMN gitdb_issuer text;

-- +goose Down
ALTER TABLE principals DROP COLUMN gitdb_issuer;
