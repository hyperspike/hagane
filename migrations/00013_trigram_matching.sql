-- +goose Up
-- pg_trgm for fuzzy symbol search (docs/decisions/fuzzy-matching.md).
--
-- pg_trgm is a trusted extension, so the migration role can create it
-- without superuser rights. No trigram indexes are built: under forced RLS
-- the app role cannot use them, because pg_trgm's operators are not
-- leakproof. Searches are bounded by the existing graph_id btree instead.
CREATE EXTENSION IF NOT EXISTS pg_trgm;
