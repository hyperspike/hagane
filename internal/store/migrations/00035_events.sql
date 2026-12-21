-- +goose Up
-- The event outbox (architecture §4.5): what happened in Hagane (an issue
-- opened, a label added; later PRs, reviews and pushes), written in the
-- same transaction as the change, so an event is never lost and never
-- tells of a change that rolled back. Consumers (webhooks, and later
-- Hagane's own workers, Codeboard, forge-operator) keep a cursor and
-- resume: delivery is at least once.
--
-- seq is per enterprise and gapless in commit order: an insert takes the
-- enterprise's lock until its transaction ends, as audit_log does, so a
-- consumer reading after seq N never skips one that commits later. A
-- writer that also audits takes the audit lock first.
--
-- An event names the permission it takes to read it (perm), so a reader
-- sees only what they may: an issue's events need repo.issues.read.
CREATE TABLE events (
  enterprise_id   uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  seq             bigint NOT NULL,
  id              uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE, -- the delivery id consumers dedupe on
  type            text NOT NULL CHECK (type ~ '^[a-z][a-z_]*(\.[a-z_]+)+$'),
  org_id          uuid REFERENCES orgs(id) ON DELETE CASCADE,
  repo_id         uuid REFERENCES repos(id) ON DELETE CASCADE,
  perm            text NOT NULL,
  actor_id        uuid,
  actor_login     text NOT NULL DEFAULT '',
  actor_kind      text NOT NULL DEFAULT '',
  on_behalf_of    uuid,
  on_behalf_login text NOT NULL DEFAULT '',
  payload         jsonb NOT NULL,
  at              timestamptz NOT NULL,
  PRIMARY KEY (enterprise_id, seq)
);
CREATE INDEX events_repo ON events (repo_id, enterprise_id, seq) WHERE repo_id IS NOT NULL;
CREATE INDEX events_at ON events (at);

-- +goose StatementBegin
CREATE FUNCTION hagane_events_seq() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  -- One insert per enterprise at a time, until the transaction ends.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_events:' || NEW.enterprise_id::text, 0));
  NEW.seq := coalesce((SELECT max(seq) FROM events WHERE enterprise_id = NEW.enterprise_id), 0) + 1;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER events_seq BEFORE INSERT ON events FOR EACH ROW EXECUTE FUNCTION hagane_events_seq();

ALTER TABLE events ENABLE ROW LEVEL SECURITY;
-- A repo's events, to those who hold the event's permission on the repo.
CREATE POLICY events_read ON events FOR SELECT TO hagane_app
  USING (repo_id IS NOT NULL AND perm = ANY(hagane_request_repo_perms(repo_id)));
-- Written by the request that made the change: a repo's event in the
-- repo's enterprise (a public repo's issue may be opened from another),
-- any other in the caller's.
CREATE POLICY events_append ON events FOR INSERT TO hagane_app
  WITH CHECK (CASE WHEN repo_id IS NULL THEN enterprise_id = hagane_current_enterprise()
    ELSE enterprise_id = (SELECT r.enterprise_id FROM repos r WHERE r.id = repo_id)
      AND cardinality(hagane_request_repo_perms(repo_id)) > 0 END);
GRANT SELECT, INSERT ON events TO hagane_app;

-- +goose Down
DROP TABLE events;
DROP FUNCTION hagane_events_seq();
