-- +goose Up
ALTER TABLE users ADD COLUMN bio text;
ALTER TABLE posts ADD CONSTRAINT posts_editor_fk FOREIGN KEY (editor_id) REFERENCES users (id);

-- A table named like the CTE in 001.
CREATE TABLE recent (id int);

CREATE SCHEMA archive;
CREATE TABLE archive.users (id uuid);

-- Recreated: references resolve here, the last definition.
CREATE OR REPLACE FUNCTION touch() RETURNS trigger LANGUAGE sql AS 'SELECT NULL';
