-- Looks a user up by id.
-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- name: ListPosts :many
SELECT p.id, p.title, post_count(p.author_id)
FROM posts p
JOIN users ON users.id = p.author_id
WHERE p.title <> 'x; -- not a comment';

-- name: CountUsers :one
SELECT count(*) FROM archive.users;

-- name: InsertPost :exec
INSERT INTO posts (author_id, title) VALUES (@author_id, @title);
