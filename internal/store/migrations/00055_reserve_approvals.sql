-- +goose Up
-- The SPA's approvals inbox (/approvals, /approvals/:id) is a top-level
-- path, so it can't be an org's or a user's name (00022). A name already
-- taken keeps working.
INSERT INTO namespaces (name, kind, owner_id)
VALUES ('approvals', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE name = 'approvals' AND kind = 'reserved';
