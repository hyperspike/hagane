-- Licence enforcement, off by default (docs/design/shipping.md, §3):
-- Hagane is open source, so a cell with enforcement off has no trial, never
-- turns read-only for its licence and refuses no one a seat, licence or
-- not. Hagane sets enforced from HAGANE_LICENCE_ENFORCE. The trial starts
-- when enforcement is turned on, not at the cell's first migration.

-- +goose Up
ALTER TABLE licence_state ADD COLUMN enforced boolean NOT NULL DEFAULT false;

DROP FUNCTION hagane_licence();
-- +goose StatementBegin
CREATE FUNCTION hagane_licence()
RETURNS TABLE (raw text, seats int, installed_at timestamptz, installed_by text, trial_started timestamptz, seen_until timestamptz, seats_used int, enforced boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT l.raw, l.seats, l.installed_at, l.installed_by, s.trial_started, s.seen_until,
         (SELECT count(*)::int FROM principals WHERE kind = 'user' AND deleted_at IS NULL), s.enforced
  FROM licence_state s LEFT JOIN licence l ON true
$$;
-- +goose StatementEnd

-- Turning enforcement on starts the trial; off, or on again while on,
-- changes only the flag. It answers whether enforcement was on before.
-- +goose StatementBegin
CREATE FUNCTION hagane_licence_enforce(on_ boolean, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  was boolean;
BEGIN
  PERFORM hagane_worker_only();
  SELECT enforced INTO was FROM licence_state FOR UPDATE;
  IF was IS DISTINCT FROM on_ THEN
    UPDATE licence_state SET enforced = on_,
      trial_started = CASE WHEN on_ THEN greatest(now_at, seen_until) ELSE trial_started END;
  END IF;
  RETURN was;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_licence_seat_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  lim int;
  used int;
BEGIN
  IF NEW.kind <> 'user' OR NEW.deleted_at IS NOT NULL OR (TG_OP = 'UPDATE' AND OLD.deleted_at IS NULL) THEN
    RETURN NEW;
  END IF;
  IF NOT coalesce((SELECT enforced FROM licence_state), false) THEN
    RETURN NEW;
  END IF;
  SELECT seats INTO lim FROM licence;
  IF lim IS NULL THEN
    RETURN NEW;
  END IF;
  PERFORM pg_advisory_xact_lock(hashtext('hagane-licence-seats'));
  SELECT count(*) INTO used FROM principals WHERE kind = 'user' AND deleted_at IS NULL AND id <> NEW.id;
  IF used >= lim THEN
    RAISE EXCEPTION 'the licence''s % seats are taken', lim USING ERRCODE = 'HG402',
      HINT = 'Deactivate someone, or install a licence with more seats.';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_licence(), hagane_licence_enforce(boolean, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_licence(), hagane_licence_enforce(boolean, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_licence_enforce(boolean, timestamptz);
DROP FUNCTION hagane_licence();
-- +goose StatementBegin
CREATE FUNCTION hagane_licence()
RETURNS TABLE (raw text, seats int, installed_at timestamptz, installed_by text, trial_started timestamptz, seen_until timestamptz, seats_used int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT l.raw, l.seats, l.installed_at, l.installed_by, s.trial_started, s.seen_until,
         (SELECT count(*)::int FROM principals WHERE kind = 'user' AND deleted_at IS NULL)
  FROM licence_state s LEFT JOIN licence l ON true
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_licence() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_licence() TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_licence_seat_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  lim int;
  used int;
BEGIN
  IF NEW.kind <> 'user' OR NEW.deleted_at IS NOT NULL OR (TG_OP = 'UPDATE' AND OLD.deleted_at IS NULL) THEN
    RETURN NEW;
  END IF;
  SELECT seats INTO lim FROM licence;
  IF lim IS NULL THEN
    RETURN NEW;
  END IF;
  PERFORM pg_advisory_xact_lock(hashtext('hagane-licence-seats'));
  SELECT count(*) INTO used FROM principals WHERE kind = 'user' AND deleted_at IS NULL AND id <> NEW.id;
  IF used >= lim THEN
    RAISE EXCEPTION 'the licence''s % seats are taken', lim USING ERRCODE = 'HG402',
      HINT = 'Deactivate someone, or install a licence with more seats.';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
ALTER TABLE licence_state DROP COLUMN enforced;
