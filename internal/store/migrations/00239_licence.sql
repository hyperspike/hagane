-- The licence (docs/design/shipping.md, §3): the file installed, verified
-- by Hagane before it is written and again by every process; the cell's
-- trial and the latest time it has seen; and the seat limit, enforced on
-- every path that makes a person active.

-- +goose Up
CREATE TABLE licence (
  one          boolean PRIMARY KEY DEFAULT true CHECK (one),
  raw          text NOT NULL CHECK (length(raw) <= 8192),
  id           uuid NOT NULL,
  customer     text NOT NULL,
  issued       timestamptz NOT NULL,
  starts       timestamptz NOT NULL,
  expires      timestamptz NOT NULL,
  seats        int NOT NULL CHECK (seats > 0),
  installed_at timestamptz NOT NULL,
  installed_by text NOT NULL
);
ALTER TABLE licence ENABLE ROW LEVEL SECURITY; -- no policies: the functions are the way in

-- The trial starts when this migration runs: a new cell's first migration,
-- or the moment an existing cell gets licences.
CREATE TABLE licence_state (
  one           boolean PRIMARY KEY DEFAULT true CHECK (one),
  trial_started timestamptz NOT NULL DEFAULT now(),
  seen_until    timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE licence_state ENABLE ROW LEVEL SECURITY;
INSERT INTO licence_state DEFAULT VALUES;

-- +goose StatementBegin
CREATE FUNCTION hagane_licence()
RETURNS TABLE (raw text, seats int, installed_at timestamptz, installed_by text, trial_started timestamptz, seen_until timestamptz, seats_used int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT l.raw, l.seats, l.installed_at, l.installed_by, s.trial_started, s.seen_until,
         (SELECT count(*)::int FROM principals WHERE kind = 'user' AND deleted_at IS NULL)
  FROM licence_state s LEFT JOIN licence l ON true
$$;
-- +goose StatementEnd

-- Installing: Hagane has verified raw, and the fields are its payload's.
-- An older licence (by issued) than the one installed is refused unless
-- force; the same one again changes nothing.
-- +goose StatementBegin
CREATE FUNCTION hagane_licence_install(raw_ text, id_ uuid, customer_ text, issued_ timestamptz, starts_ timestamptz,
  expires_ timestamptz, seats_ int, by_ text, now_at timestamptz, force boolean) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cur licence;
  e record;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO cur FROM licence FOR UPDATE;
  IF cur.id = id_ AND cur.raw = raw_ THEN
    RETURN 'same';
  END IF;
  IF cur.id IS NOT NULL AND issued_ < cur.issued AND NOT force THEN
    RETURN 'older';
  END IF;
  INSERT INTO licence (raw, id, customer, issued, starts, expires, seats, installed_at, installed_by)
  VALUES (raw_, id_, customer_, issued_, starts_, expires_, seats_, now_at, by_)
  ON CONFLICT (one) DO UPDATE SET raw = EXCLUDED.raw, id = EXCLUDED.id, customer = EXCLUDED.customer,
    issued = EXCLUDED.issued, starts = EXCLUDED.starts, expires = EXCLUDED.expires, seats = EXCLUDED.seats,
    installed_at = EXCLUDED.installed_at, installed_by = EXCLUDED.installed_by;
  FOR e IN SELECT id FROM enterprises LOOP
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
    VALUES (e.id, now_at, 'licence.installed', 'licence', 'hagane', 'system', 'licence:' || id_,
      jsonb_build_object('customer', customer_, 'seats', seats_, 'starts', starts_, 'expires', expires_,
        'by', by_, 'replaced', cur.id));
  END LOOP;
  PERFORM pg_notify('hagane_licence', id_::text);
  RETURN 'installed';
END $$;
-- +goose StatementEnd

-- The latest time the cell has seen, so a clock turned back undoes no
-- expiry.
-- +goose StatementBegin
CREATE FUNCTION hagane_licence_seen(now_at timestamptz) RETURNS timestamptz
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r timestamptz;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE licence_state SET seen_until = greatest(seen_until, now_at) RETURNING seen_until INTO r;
  RETURN r;
END $$;
-- +goose StatementEnd

-- A person refused a seat, audited by Hagane after the refusal rolled back
-- the transaction that tried.
-- +goose StatementBegin
CREATE FUNCTION hagane_licence_seat_refused(ent uuid, login_ text, via text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  SELECT ent, now_at, 'licence.seat.refused', via, 'hagane', 'system', 'licence',
    jsonb_build_object('login', login_, 'seats', (SELECT seats FROM licence),
      'used', (SELECT count(*) FROM principals WHERE kind = 'user' AND deleted_at IS NULL))
  WHERE EXISTS (SELECT 1 FROM enterprises WHERE id = ent);
END $$;
-- +goose StatementEnd

-- Seats: a person becoming active (a new user, or one undeleted) is
-- refused at the licence's count, on every path: SCIM, first sign-in, the
-- CLI, restore. With no licence there's no limit (the trial). The lock
-- makes two provisionings at once take turns.
-- +goose StatementBegin
CREATE FUNCTION hagane_licence_seat_check() RETURNS trigger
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
CREATE TRIGGER principals_licence_seats BEFORE INSERT OR UPDATE OF deleted_at ON principals
  FOR EACH ROW EXECUTE FUNCTION hagane_licence_seat_check();

REVOKE ALL ON FUNCTION hagane_licence(), hagane_licence_install(text, uuid, text, timestamptz, timestamptz, timestamptz, int, text, timestamptz, boolean),
  hagane_licence_seen(timestamptz), hagane_licence_seat_refused(uuid, text, text, timestamptz), hagane_licence_seat_check() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_licence(), hagane_licence_install(text, uuid, text, timestamptz, timestamptz, timestamptz, int, text, timestamptz, boolean),
  hagane_licence_seen(timestamptz), hagane_licence_seat_refused(uuid, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP TRIGGER principals_licence_seats ON principals;
DROP FUNCTION hagane_licence_seat_check();
DROP FUNCTION hagane_licence_seat_refused(uuid, text, text, timestamptz);
DROP FUNCTION hagane_licence_seen(timestamptz);
DROP FUNCTION hagane_licence_install(text, uuid, text, timestamptz, timestamptz, timestamptz, int, text, timestamptz, boolean);
DROP FUNCTION hagane_licence();
DROP TABLE licence_state;
DROP TABLE licence;
