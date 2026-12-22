-- +goose Up
-- The initial schema.

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- People who can post.
CREATE TABLE users (
    id    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email text NOT NULL DEFAULT 'a;b' CHECK (email <> E'it\'s;'),
    state user_state NOT NULL DEFAULT 'active'
);
COMMENT ON COLUMN users.email IS 'Login address.';

CREATE TYPE user_state AS ENUM ('active', 'banned');

CREATE DOMAIN positive AS integer CHECK (VALUE > 0);

/* Posts, /* nested; */ still a comment; */
CREATE TABLE posts (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    author_id uuid NOT NULL REFERENCES users (id),
    editor_id uuid,
    owner_id  uuid REFERENCES users,
    title     text NOT NULL,
    score     positive
);
CREATE INDEX posts_author_idx ON posts (author_id, lower(title));

CREATE TABLE "Mixed Case" (
    "Key" text
);

-- +goose StatementBegin
-- Counts a user's posts.
CREATE FUNCTION post_count(p_user uuid) RETURNS integer
LANGUAGE plpgsql AS $body$
DECLARE
    users integer;  -- a variable named like a table
BEGIN
    SELECT count(*) INTO users FROM posts WHERE posts.author_id = p_user;
    RETURN users;
END;
$body$;
-- +goose StatementEnd

CREATE FUNCTION touch() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE users SET email = email WHERE id = NEW.author_id;
    RETURN NEW;
END;
$$;

CREATE TRIGGER posts_touch AFTER INSERT OR UPDATE ON posts
    FOR EACH ROW EXECUTE FUNCTION touch();

ALTER TABLE posts ENABLE ROW LEVEL SECURITY;
CREATE POLICY own_posts ON posts FOR SELECT USING (author_id = current_setting('app.user')::uuid);

CREATE VIEW recent_posts AS
    WITH recent AS (SELECT * FROM posts p WHERE p.id > 10)
    SELECT r.title, post_count(r.author_id) FROM recent r JOIN users u ON u.id = r.author_id;

-- +goose Down
DROP VIEW recent_posts;
CREATE TABLE only_in_down (id int);
