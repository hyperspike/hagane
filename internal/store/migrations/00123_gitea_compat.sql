-- The part of Gitea's API that tools use (docs/design/tool-compat.md):
-- Gitea's ids are numbers, so a comment, a release or its file is found by
-- the number its UUID gives. internal/webhook's numID is the same.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION hagane_num_id(id uuid) RETURNS bigint LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT ('x' || left(encode(sha256(id::text::bytea), 'hex'), 13))::bit(52)::bigint | 1
$$;
-- +goose StatementEnd
CREATE INDEX issue_comments_num_id ON issue_comments (hagane_num_id(id));
CREATE INDEX releases_num_id ON releases (hagane_num_id(id));

INSERT INTO namespaces (name, kind, owner_id) VALUES ('compat', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE kind = 'reserved' AND name = 'compat';
DROP INDEX releases_num_id;
DROP INDEX issue_comments_num_id;
DROP FUNCTION hagane_num_id(uuid);
