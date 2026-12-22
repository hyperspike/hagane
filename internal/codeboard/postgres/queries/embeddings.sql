-- name: GetEmbeddingModel :one
SELECT * FROM embedding_models WHERE name = $1;

-- name: ListEmbeddingModels :many
SELECT * FROM embedding_models ORDER BY created_at, name;

-- name: InsertEmbeddingModel :one
INSERT INTO embedding_models (name, dimensions, enabled)
VALUES (@name, @dimensions, @enabled)
RETURNING *;

-- name: SetEmbeddingModelEnabled :execrows
UPDATE embedding_models SET enabled = @enabled WHERE name = @name;
