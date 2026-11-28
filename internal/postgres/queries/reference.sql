-- name: GetReferenceTier :one
SELECT t.org_id, t.principal_id, s.path, t.created_at
FROM reference_tier t JOIN scopes s ON s.id = t.org_id;

-- name: InsertReferenceTier :exec
INSERT INTO reference_tier (org_id, principal_id) VALUES (@org_id, @principal_id);
