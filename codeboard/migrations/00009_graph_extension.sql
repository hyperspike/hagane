-- +goose Up
-- pgGraph (https://github.com/evokoa/pggraph) provides graph traversal over
-- ordinary tables for Codeboard's code graph. See
-- docs/decisions/codeboard-architecture.md.
--
-- The extension is untrusted (superuser = true in graph.control). Migrations
-- run as the database owner; if that role is not a superuser, a superuser must
-- run CREATE EXTENSION graph in this database first, after which IF NOT EXISTS
-- makes this statement a no-op.
CREATE EXTENSION IF NOT EXISTS graph;
