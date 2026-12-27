-- Upgrades, U1 (docs/design/maintenance-and-upgrades.md, part 2): what a
-- binary needs of the schema, and which processes are running.
--
-- A migration that breaks the release before it, which still serves while
-- the new one rolls out, is marked `-- hagane:contract` in its header.
-- `hagane migrate` then sets schema_compat.min_binary to the newest
-- contract migration applied, and a binary built with fewer migrations
-- refuses to serve. A binary behind by expand migrations only still serves:
-- those are the old replicas during a roll.
--
-- Every process says what it is every 30 seconds (hagane_process_seen), so
-- the pre-flight check sees the fleet without asking Kubernetes. A process
-- not seen for 5 minutes is dropped by the next one that is.

-- +goose Up
CREATE TABLE schema_compat (
  singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  min_binary bigint NOT NULL DEFAULT 0,
  updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO schema_compat DEFAULT VALUES;
ALTER TABLE schema_compat ENABLE ROW LEVEL SECURITY; -- no policies: the functions are the way in

CREATE TABLE processes (
  id         uuid PRIMARY KEY,
  kind       text NOT NULL CHECK (kind IN ('serve', 'registry')),
  host       text NOT NULL CHECK (length(host) <= 255),
  release    text NOT NULL CHECK (length(release) <= 64),
  revision   text NOT NULL CHECK (length(revision) <= 64),
  schema     bigint NOT NULL, -- the newest migration the binary embeds
  started_at timestamptz NOT NULL,
  seen_at    timestamptz NOT NULL
);
CREATE INDEX processes_seen_at ON processes (seen_at);
ALTER TABLE processes ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- The schema a process serves against: the newest migration applied, and
-- the oldest binary (by its newest migration) that may serve it.
CREATE FUNCTION hagane_schema() RETURNS TABLE (version bigint, min_binary bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT (SELECT coalesce(max(version_id), 0) FROM goose_db_version WHERE is_applied),
         (SELECT min_binary FROM schema_compat)
$$;

-- A process is alive, and says what it is; those not seen for 5 minutes go.
CREATE FUNCTION hagane_process_seen(id_ uuid, kind_ text, host_ text, release_ text, revision_ text, schema_ bigint,
  started_at_ timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO processes (id, kind, host, release, revision, schema, started_at, seen_at)
  VALUES (id_, kind_, left(host_, 255), left(release_, 64), left(revision_, 64), schema_, started_at_, clock_timestamp())
  ON CONFLICT (id) DO UPDATE SET seen_at = EXCLUDED.seen_at;
  DELETE FROM processes WHERE seen_at < clock_timestamp() - interval '5 minutes';
END $$;

-- A process stopping.
CREATE FUNCTION hagane_process_gone(id_ uuid) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_worker_only();
  DELETE FROM processes WHERE id = id_;
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_schema(), hagane_process_seen(uuid, text, text, text, text, bigint, timestamptz),
  hagane_process_gone(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_schema(), hagane_process_seen(uuid, text, text, text, text, bigint, timestamptz),
  hagane_process_gone(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_process_gone(uuid);
DROP FUNCTION hagane_process_seen(uuid, text, text, text, text, bigint, timestamptz);
DROP FUNCTION hagane_schema();
DROP TABLE processes;
DROP TABLE schema_compat;
