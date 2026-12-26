-- +goose Up
-- Backup and restore, slice 1 (docs/design/backup-restore.md §1, §2): a
-- named restore point in this database, which Hagane's cut worker makes
-- every hour (HAGANE_BACKUP_CUT_INTERVAL) in each of its databases and
-- gitdb's, so all four can be recovered to one moment
-- (recovery_target_name), and how far WAL archiving has got, which says
-- when a cut can be restored.

-- pg_create_restore_point is a superuser's unless EXECUTE is granted. The
-- migrator grants it to itself, the definer of signals_restore_point; a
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
CREATE FUNCTION signals_wal_archive(OUT archiving boolean, OUT last_archived_wal text,
  OUT last_archived_at timestamptz, OUT archive_failed bigint, OUT current_wal_file text, OUT now_ timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  archiving := current_setting('archive_mode') <> 'off';
  SELECT a.last_archived_wal, a.last_archived_time, a.failed_count
    INTO last_archived_wal, last_archived_at, archive_failed FROM pg_stat_archiver a;
  current_wal_file := CASE WHEN pg_is_in_recovery() THEN NULL ELSE pg_walfile_name(pg_current_wal_lsn()) END;
  now_ := clock_timestamp();
END $$;
-- +goose StatementEnd

-- Names the current WAL location, for recovery_target_name.
-- +goose StatementBegin
CREATE FUNCTION signals_restore_point(name_ text, OUT lsn text, OUT timeline int, OUT wal_file text,
  OUT created_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  v pg_lsn;
BEGIN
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

REVOKE ALL ON FUNCTION signals_wal_archive(), signals_restore_point(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION signals_wal_archive(), signals_restore_point(text) TO hagane_app;

-- +goose Down
DROP FUNCTION signals_restore_point(text);
DROP FUNCTION signals_wal_archive();
