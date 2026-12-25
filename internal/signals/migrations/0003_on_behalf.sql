-- +goose Up
-- A person's security page (docs/design/security-signals.md §7.1) reads
-- their agents' signals too: those on their behalf.
CREATE INDEX signals_on_behalf ON signals (enterprise_id, on_behalf_of, at) WHERE on_behalf_of IS NOT NULL;

-- +goose Down
DROP INDEX signals_on_behalf;
