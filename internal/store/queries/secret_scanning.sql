-- name: LiveTokenCount :one
-- How many of these token hashes are live Hagane tokens.
SELECT hagane_live_token_count(sqlc.arg(hashes)::bytea[])::integer AS live;

-- name: LiveTokenIDs :many
-- The live API, bot and agent tokens among these hashes, by id.
SELECT t.id::uuid AS id, t.secret_hash::bytea AS secret_hash FROM hagane_live_token_ids(sqlc.arg(hashes)::bytea[]) AS t;
