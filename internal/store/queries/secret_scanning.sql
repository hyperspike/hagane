-- name: LiveTokenCount :one
-- How many of these token hashes are live Hagane tokens.
SELECT hagane_live_token_count(sqlc.arg(hashes)::bytea[])::integer AS live;
