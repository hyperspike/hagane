-- +goose Up
-- A failing audit stream's retry backoff, kept in its row so that every
-- replica waits it out (docs/design/caching.md §3). It was kept in the
-- memory of the worker that last failed the stream, and the advisory lock
-- let the next replica take the stream and retry at once, so a broken
-- endpoint was retried at about the poll rate.
--
-- A trigger keeps it from what the result functions already write: each
-- attempt that records an error doubles retry_wait, from 10 seconds up to
-- 15 minutes, and sets retry_after; an attempt without one clears both,
-- and so does an owner changing the stream, which is then tried at once.

ALTER TABLE audit_streams
  ADD COLUMN retry_wait interval,
  ADD COLUMN retry_after timestamptz;

-- +goose StatementBegin
CREATE FUNCTION hagane_audit_stream_retry() RETURNS trigger
LANGUAGE plpgsql SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.last_attempt_at IS DISTINCT FROM OLD.last_attempt_at THEN
    IF NEW.last_error <> '' THEN
      NEW.retry_wait := least(greatest(2 * coalesce(OLD.retry_wait, interval '0'), interval '10 seconds'), interval '15 minutes');
      NEW.retry_after := NEW.last_attempt_at + NEW.retry_wait;
    ELSE
      NEW.retry_wait := NULL;
      NEW.retry_after := NULL;
    END IF;
  ELSIF (NEW.url, NEW.secret, NEW.enabled, NEW.kind, NEW.classes) IS DISTINCT FROM
        (OLD.url, OLD.secret, OLD.enabled, OLD.kind, OLD.classes) THEN
    NEW.retry_wait := NULL;
    NEW.retry_after := NULL;
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER audit_streams_retry BEFORE UPDATE ON audit_streams
  FOR EACH ROW EXECUTE FUNCTION hagane_audit_stream_retry();

DROP FUNCTION hagane_audit_pending_streams();

-- +goose StatementBegin
-- The enabled streams with something to deliver: audit records past
-- delivered_seq, or signal classes to read; and when a failing one may be
-- tried again (NULL: now), which the worker compares with its own clock.
CREATE FUNCTION hagane_audit_pending_streams()
RETURNS TABLE (id uuid, enterprise_id uuid, slug text, kind text, url text, secret text, delivered_seq bigint,
  classes text[], signals_at timestamptz, signals_id bigint, retry_after timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.enterprise_id, e.slug, s.kind, s.url, s.secret, s.delivered_seq, s.classes, coalesce(s.signals_at, now()),
    s.signals_id, s.retry_after
  FROM audit_streams s JOIN enterprises e ON e.id = s.enterprise_id
  WHERE hagane_current_principal() IS NULL AND s.enabled AND s.deleted_at IS NULL
    AND (EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = s.enterprise_id AND a.seq > s.delivered_seq)
      OR s.classes <> '{audit}')
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_audit_pending_streams(), hagane_audit_stream_retry() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_pending_streams() TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_audit_pending_streams();
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_pending_streams()
RETURNS TABLE (id uuid, enterprise_id uuid, slug text, kind text, url text, secret text, delivered_seq bigint,
  classes text[], signals_at timestamptz, signals_id bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.enterprise_id, e.slug, s.kind, s.url, s.secret, s.delivered_seq, s.classes, coalesce(s.signals_at, now()),
    s.signals_id
  FROM audit_streams s JOIN enterprises e ON e.id = s.enterprise_id
  WHERE hagane_current_principal() IS NULL AND s.enabled AND s.deleted_at IS NULL
    AND (EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = s.enterprise_id AND a.seq > s.delivered_seq)
      OR s.classes <> '{audit}')
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_audit_pending_streams() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_pending_streams() TO hagane_app;
DROP TRIGGER audit_streams_retry ON audit_streams;
DROP FUNCTION hagane_audit_stream_retry();
ALTER TABLE audit_streams DROP COLUMN retry_after, DROP COLUMN retry_wait;
