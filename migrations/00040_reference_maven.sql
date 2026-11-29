-- +goose Up
-- Maven artifacts are verified against the checksum file their repository
-- publishes beside them ("checksum"; docs/decisions/reference-graphs.md).
ALTER TABLE reference_fetches DROP CONSTRAINT reference_fetches_verified_check;
ALTER TABLE reference_fetches ADD CONSTRAINT reference_fetches_verified_check
    CHECK (verified IN ('sumdb', 'proxy', 'index', 'integrity', 'digest', 'checksum'));

