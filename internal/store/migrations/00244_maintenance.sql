-- Maintenance mode, M1 (docs/design/maintenance-and-upgrades.md, part 1):
-- one row for the cell. The operator sets it (`hagane maintenance`, as the
-- schema owner); every process reads it through hagane_maintenance(), on
-- NOTIFY hagane_maintenance and every 5 seconds.
--
-- draining: people's and agents' writes are refused and no new work
-- starts, while work already started finishes, until drain_until.
-- read_only: nothing writes. A draining row past its drain_until is
-- read_only, which every process works out for itself.
--
-- Changing it also sends NOTIFY hagane_authz {"all":true}, so gitdb drops
-- the answers it keeps for a minute: pushes are refused, and allowed again,
-- at once.

-- +goose Up
CREATE TABLE maintenance (
  singleton   boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  mode        text NOT NULL DEFAULT 'off' CHECK (mode IN ('off', 'draining', 'read_only')),
  reason      text NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
  started_by  text NOT NULL DEFAULT '' CHECK (length(started_by) <= 255),
  started_at  timestamptz,
  drain_until timestamptz,
  until       timestamptz, -- shown to people, and Retry-After; it ends nothing
  updated_at  timestamptz NOT NULL DEFAULT now(),
  CHECK (mode = 'off' OR (started_at IS NOT NULL AND reason <> '')),
  CHECK (mode <> 'draining' OR drain_until IS NOT NULL)
);
INSERT INTO maintenance DEFAULT VALUES;
ALTER TABLE maintenance ENABLE ROW LEVEL SECURITY; -- no policies: the function is the way in

-- +goose StatementBegin
CREATE FUNCTION hagane_maintenance() RETURNS TABLE (mode text, reason text, started_at timestamptz,
  drain_until timestamptz, until timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT m.mode, m.reason, m.started_at, m.drain_until, m.until FROM maintenance m
$$;

CREATE FUNCTION hagane_maintenance_notify() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('hagane_maintenance', NEW.mode);
  PERFORM pg_notify('hagane_authz', '{"all":true}');
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER maintenance_notify AFTER UPDATE ON maintenance
  FOR EACH ROW EXECUTE FUNCTION hagane_maintenance_notify();

REVOKE ALL ON FUNCTION hagane_maintenance() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_maintenance() TO hagane_app;

-- +goose Down
DROP TRIGGER maintenance_notify ON maintenance;
DROP FUNCTION hagane_maintenance_notify();
DROP FUNCTION hagane_maintenance();
DROP TABLE maintenance;
