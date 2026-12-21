-- +goose Up
-- A repo's topics (getTopics, replaceTopics): up to 25, each lowercase
-- letters, digits, dots and dashes, at most 35 long, as the spec's Topics.
ALTER TABLE repos ADD COLUMN topics text[] NOT NULL DEFAULT '{}'
  CHECK (cardinality(topics) <= 25
    AND (cardinality(topics) = 0
      OR array_to_string(topics, ' ') ~ '^[a-z0-9][-.a-z0-9]{0,34}( [a-z0-9][-.a-z0-9]{0,34})*$'));

-- +goose Down
ALTER TABLE repos DROP COLUMN topics;
