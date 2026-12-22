-- +goose Up
-- Top-level paths that are no org's or user's name (00022, 00050, 00055):
-- the Actions artifact service (/twirp/...), and the files the SPA serves
-- from its root. TestReservedNames checks that every top-level path the
-- SPA routes, the files it serves, and the server's mounts are here. A
-- name already taken keeps working.
INSERT INTO namespaces (name, kind, owner_id)
SELECT n, 'reserved', '00000000-0000-0000-0000-000000000000'
FROM unnest(ARRAY['twirp', 'favicon.svg', 'index.html']) AS n
ON CONFLICT (name) DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE kind = 'reserved' AND name IN ('twirp', 'favicon.svg', 'index.html');
