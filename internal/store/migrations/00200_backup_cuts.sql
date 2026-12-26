-- +goose Up
-- Backup and restore, slice 1 (docs/design/backup-restore.md §1, §2, §4).
--
-- Every hour by default (HAGANE_BACKUP_CUT_INTERVAL), one server's worker
-- makes a cut: a restore point of the same name in Hagane's database, the
-- signals database, the code graph's and gitdb's, so that all four can be
-- recovered to one moment. backup_cuts keeps each cut's points and, once
-- every database's WAL archive has the point, when it became restorable.
-- The slot (the cut's time, truncated to the interval) is the claim: the
-- server whose insert lands makes the cut. A manifest of it also goes to
-- the anchor bucket, under object lock, since this table goes back in time
-- with the rest of the database.
--
-- Blobs: a database restored to T still names the blobs deleted after T,
-- so hagane_blob_garbage now lists only garbage older than its caller's
-- restore window (HAGANE_BACKUP_WINDOW, 14 days), apart from the Actions
-- cache's, which is rebuilt rather than restored.

CREATE TABLE backup_cuts (
  slot          timestamptz PRIMARY KEY,
  name          text NOT NULL UNIQUE,
  created_at    timestamptz NOT NULL DEFAULT now(),
  -- One entry per database, by name (hagane, signals, graph, gitdb):
  -- {lsn, timeline, wal_file, created_at}, or {error}.
  points        jsonb NOT NULL DEFAULT '{}',
  complete      boolean NOT NULL DEFAULT false,
  restorable_at timestamptz,
  manifest      text NOT NULL DEFAULT ''
);
ALTER TABLE backup_cuts ENABLE ROW LEVEL SECURITY; -- no policies: only definers reach it

-- Claims a slot; true for the one caller that made the row. Cuts older
-- than keep go.
-- +goose StatementBegin
CREATE FUNCTION hagane_backup_claim(slot_ timestamptz, name_ text, keep interval) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM backup_cuts WHERE slot < slot_ - keep;
  INSERT INTO backup_cuts (slot, name) VALUES (slot_, name_) ON CONFLICT DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n = 1;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_backup_record(slot_ timestamptz, points_ jsonb, complete_ boolean, manifest_ text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE backup_cuts SET points = points_, complete = complete_, manifest = manifest_ WHERE slot = slot_;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_backup_restorable(slot_ timestamptz, at_ timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE backup_cuts SET restorable_at = at_ WHERE slot = slot_ AND restorable_at IS NULL;
END $$;
-- +goose StatementEnd

-- The cuts since since_, newest first.
-- +goose StatementBegin
CREATE FUNCTION hagane_backup_cuts(since_ timestamptz) RETURNS TABLE (slot timestamptz, name text, created_at timestamptz,
  points jsonb, complete boolean, restorable_at timestamptz, manifest text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT c.slot, c.name, c.created_at, c.points, c.complete, c.restorable_at, c.manifest
    FROM backup_cuts c WHERE c.slot >= since_ ORDER BY c.slot DESC;
END $$;
-- +goose StatementEnd

-- pg_create_restore_point is a superuser's unless EXECUTE is granted. The
-- migrator grants it to itself, the definer of hagane_restore_point; a
-- migrator that can't (not a superuser) leaves a notice, and cuts fail
-- until an operator runs the GRANT as a superuser.
-- +goose StatementBegin
DO $$
BEGIN
  EXECUTE format('GRANT EXECUTE ON FUNCTION pg_catalog.pg_create_restore_point(text) TO %I', current_user);
EXCEPTION WHEN insufficient_privilege THEN
  RAISE NOTICE 'as a superuser: GRANT EXECUTE ON FUNCTION pg_catalog.pg_create_restore_point(text) TO %', current_user;
END
$$;
-- +goose StatementEnd

-- How far WAL archiving has got. pg_walfile_name of a location on a
-- segment's boundary names the segment before it, so current_wal_file =
-- last_archived_wal also when nothing was written since the last switch.
-- +goose StatementBegin
CREATE FUNCTION hagane_wal_archive(OUT archiving boolean, OUT last_archived_wal text,
  OUT last_archived_at timestamptz, OUT archive_failed bigint, OUT current_wal_file text, OUT now_ timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  archiving := current_setting('archive_mode') <> 'off';
  SELECT a.last_archived_wal, a.last_archived_time, a.failed_count
    INTO last_archived_wal, last_archived_at, archive_failed FROM pg_stat_archiver a;
  current_wal_file := CASE WHEN pg_is_in_recovery() THEN NULL ELSE pg_walfile_name(pg_current_wal_lsn()) END;
  now_ := clock_timestamp();
END $$;
-- +goose StatementEnd

-- Names the current WAL location, for recovery_target_name.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_point(name_ text, OUT lsn text, OUT timeline int, OUT wal_file text,
  OUT created_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  v pg_lsn;
BEGIN
  PERFORM hagane_worker_only();
  IF name_ IS NULL OR name_ !~ '^[A-Za-z0-9._:-]{1,63}$' THEN
    RAISE EXCEPTION 'a restore point''s name is 1 to 63 of [A-Za-z0-9._:-]' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  v := pg_create_restore_point(name_);
  lsn := v::text;
  wal_file := pg_walfile_name(v);
  timeline := ('x' || substr(wal_file, 1, 8))::bit(32)::int;
  created_at := clock_timestamp();
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_wal_archive(), hagane_restore_point(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_wal_archive(), hagane_restore_point(text) TO hagane_app;

DROP FUNCTION hagane_blob_garbage(int);
-- +goose StatementBegin
CREATE FUNCTION hagane_blob_garbage(lim int, before timestamptz) RETURNS TABLE (key text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT g.key FROM blob_garbage g
    WHERE g.at < before OR g.key LIKE 'caches/%'
    ORDER BY g.at, g.key LIMIT lim;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_backup_claim(timestamptz, text, interval), hagane_backup_record(timestamptz, jsonb, boolean, text),
  hagane_backup_restorable(timestamptz, timestamptz), hagane_backup_cuts(timestamptz), hagane_blob_garbage(int, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_backup_claim(timestamptz, text, interval), hagane_backup_record(timestamptz, jsonb, boolean, text),
  hagane_backup_restorable(timestamptz, timestamptz), hagane_backup_cuts(timestamptz), hagane_blob_garbage(int, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_blob_garbage(int, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_blob_garbage(lim int) RETURNS TABLE (key text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT g.key FROM blob_garbage g ORDER BY g.at, g.key LIMIT lim;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_blob_garbage(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_blob_garbage(int) TO hagane_app;
DROP FUNCTION hagane_restore_point(text);
DROP FUNCTION hagane_wal_archive();
DROP FUNCTION hagane_backup_cuts(timestamptz);
DROP FUNCTION hagane_backup_restorable(timestamptz, timestamptz);
DROP FUNCTION hagane_backup_record(timestamptz, jsonb, boolean, text);
DROP FUNCTION hagane_backup_claim(timestamptz, text, interval);
DROP TABLE backup_cuts;
