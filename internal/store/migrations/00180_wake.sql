-- +goose Up
-- Waking the pollers (docs/design/caching.md §3, C7).
--
-- The writes that make work for a poller send NOTIFY hagane_wake with the
-- poller's name, and each process's listener wakes it at once instead of
-- at its next tick. The pollers stay correct without the notices: they
-- still run on a tick, which grows to 30 seconds only while the listener
-- is connected, and they wake everything when it reconnects.
--
-- The notices are sent from triggers, so that no write path can forget
-- one. A notice is sent at commit, and a transaction's identical notices
-- are sent once, so a statement inserting many rows sends one. Names:
--   events      an event was recorded: notifications, agent tasks,
--               Actions triggers, webhooks and the graph queue read them
--   auto_merge  a pull request's auto-merge was enabled or nudged
--   restacks    a merged pull request has stacked pulls to restack
--   actions     a reusable workflow's call job is queued, or one of its
--               jobs finished
--   webhooks    a delivery was asked for again (the worker makes the
--               others itself, from events)

-- +goose StatementBegin
CREATE FUNCTION hagane_wake() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  PERFORM pg_notify('hagane_wake', TG_ARGV[0]);
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER events_wake AFTER INSERT ON events
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_wake('events');

-- Made due: a new row, or one moved earlier by a nudge
-- (hagane_auto_merge_nudge). A claim leases a row by moving it later, and
-- a retry, which may move it back from the lease, counts an attempt: they
-- are the worker's own, and wake nothing.
CREATE TRIGGER pull_auto_merges_wake AFTER INSERT ON pull_auto_merges
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_wake('auto_merge');
CREATE TRIGGER pull_auto_merges_nudge_wake AFTER UPDATE OF next_attempt_at ON pull_auto_merges
  FOR EACH ROW WHEN (NEW.next_attempt_at < OLD.next_attempt_at AND NEW.attempts = OLD.attempts) EXECUTE FUNCTION hagane_wake('auto_merge');
CREATE TRIGGER pull_restacks_wake AFTER INSERT ON pull_restacks
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_wake('restacks');
CREATE TRIGGER pull_restacks_nudge_wake AFTER UPDATE OF next_attempt_at ON pull_restacks
  FOR EACH ROW WHEN (NEW.next_attempt_at < OLD.next_attempt_at AND NEW.attempts = OLD.attempts) EXECUTE FUNCTION hagane_wake('restacks');

-- What hagane_actions_calls finds: a call job that is queued, or a job of
-- a call that is done (its parent may now finish).
CREATE TRIGGER workflow_jobs_wake AFTER INSERT OR UPDATE OF status ON workflow_jobs
  FOR EACH ROW WHEN ((NEW.uses <> '' AND NEW.status = 'queued')
    OR (NEW.parent_id IS NOT NULL AND NEW.status NOT IN ('waiting', 'blocked', 'queued', 'running')))
  EXECUTE FUNCTION hagane_wake('actions');

CREATE TRIGGER webhook_deliveries_wake AFTER UPDATE OF state ON webhook_deliveries
  FOR EACH ROW WHEN (NEW.state = 'pending' AND OLD.state <> 'pending') EXECUTE FUNCTION hagane_wake('webhooks');

REVOKE ALL ON FUNCTION hagane_wake() FROM PUBLIC;

-- +goose Down
DROP TRIGGER webhook_deliveries_wake ON webhook_deliveries;
DROP TRIGGER workflow_jobs_wake ON workflow_jobs;
DROP TRIGGER pull_restacks_nudge_wake ON pull_restacks;
DROP TRIGGER pull_restacks_wake ON pull_restacks;
DROP TRIGGER pull_auto_merges_nudge_wake ON pull_auto_merges;
DROP TRIGGER pull_auto_merges_wake ON pull_auto_merges;
DROP TRIGGER events_wake ON events;
DROP FUNCTION hagane_wake();
